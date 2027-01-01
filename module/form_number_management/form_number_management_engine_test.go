package form_number_management

// These tests run on every database engine that tools/test-activity-record.sh starts, and are skipped without one.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql/enginetest"
)

// textWithDefault is a text column with the same default on every engine.
func textWithDefault(t types.DataType, value string) types.DataType {
	t.DefaultValueByDatabaseType = map[base.DXDatabaseType]string{}
	for _, e := range enginetest.Engines {
		t.DefaultValueByDatabaseType[e.Type] = "'" + value + "'"
	}
	return t
}

// makeCounters makes the table of the counters with the column types of dxlib.
func makeCounters(t *testing.T, d *databases.DXDatabase) *DxmFormNumberManagement {
	t.Helper()
	table := enginetest.Table("form_number_management.form_number_counters", []enginetest.Column{
		{Name: "id", Type: types.DataTypeBigSerial, Flags: "pk"},
		{Name: "uid", Type: enginetest.UID, Flags: "nn u d"},
		{Name: "nameid", Type: types.DataTypeString255, Flags: "nn u"},
		{Name: "type", Type: textWithDefault(types.DataTypeString30, "CONTINUOUS"), Flags: "nn d"},
		{Name: "template", Type: textWithDefault(types.DataTypeString100, "%s-%06d"), Flags: "nn d"},
		{Name: "prefix", Type: textWithDefault(types.DataTypeString30, "F"), Flags: "nn d"},
		{Name: "last_year", Type: types.DataTypeInt64, Flags: "nn"},
		{Name: "last_month", Type: types.DataTypeInt64, Flags: "nn"},
		{Name: "last_sequence", Type: types.DataTypeInt64, Flags: "nn"},
		{Name: "updated_at", Type: types.DataTypeISO8601},
	})
	text, err := table.CreateDDL(d.DatabaseType)
	if err != nil {
		t.Fatal(err)
	}
	enginetest.Run(t, d, enginetest.SchemaStatement(d.DatabaseType, "form_number_management")...)
	enginetest.Run(t, d, enginesql.Statements(text)...)
	fnm := &DxmFormNumberManagement{}
	fnm.Init(d.NameId)
	return fnm
}

func TestEngineFormNumberCounter(t *testing.T) {
	ctx := context.Background()
	enginetest.Each(t, []string{"FORM_NUMBER_MANAGEMENT"}, func(t *testing.T, d *databases.DXDatabase) {
		fnm := makeCounters(t, d)
		q := enginesql.OnDatabase(d)
		// addCounter makes a counter whose last number is 41, of January 2000.
		addCounter := func(t *testing.T, nameid, counterType, template, prefix string) {
			t.Helper()
			enginetest.Exec(t, d, 1, "INSERT INTO "+q.Table("form_number_management.form_number_counters")+
				" (nameid, type, template, prefix, last_year, last_month, last_sequence) VALUES (:nameid, :type, :template, :prefix, 2000, 1, 41)",
				utils.JSON{"nameid": nameid, "type": counterType, "template": template, "prefix": prefix})
		}
		generate := func(t *testing.T, nameid string) string {
			t.Helper()
			number, err := fnm.Generate(ctx, nameid, "UTC")
			if err != nil {
				t.Fatal(err)
			}
			return number
		}

		t.Run("continuous", func(t *testing.T) {
			addCounter(t, "running", "CONTINUOUS", "%s-%06d", "C")
			addCounter(t, "other", "CONTINUOUS", "%s-%06d", "O")
			for _, want := range []string{"C-000042", "C-000043"} {
				if got := generate(t, "running"); got != want {
					t.Errorf("got %q, want %q", got, want)
				}
			}
			// A number of one counter leaves the other counters as they are.
			if got := generate(t, "other"); got != "O-000042" {
				t.Errorf("got %q, want O-000042", got)
			}
			rows, err := q.Rows(ctx, "SELECT last_year, last_month, updated_at FROM "+q.Table("form_number_management.form_number_counters")+" WHERE nameid = :nameid", utils.JSON{"nameid": "running"})
			if err != nil || len(rows) != 1 {
				t.Fatalf("got the rows %v, %v", rows, err)
			}
			if rows[0]["last_year"] == int64(2000) || rows[0]["updated_at"] == nil {
				t.Errorf("the counter still has the old month or no time: %v", rows[0])
			}
		})

		t.Run("reset per month", func(t *testing.T) {
			addCounter(t, "monthly", "RESET_PER_MONTH", "%s-%s-%04d", "M")
			// Generate reads the clock itself, so a run over the end of a month gets 0001 two times, each in its month.
			previousMonth := ""
			for call := 1; call <= 2; call++ {
				before := time.Now().UTC().Format("0601")
				got := generate(t, "monthly")
				after := time.Now().UTC().Format("0601")
				parts := strings.Split(got, "-")
				if len(parts) != 3 || parts[0] != "M" || (parts[1] != before && parts[1] != after) {
					t.Fatalf("call %d: got %q, want M-%s-nnnn", call, got, after)
				}
				want := "0001"
				if parts[1] == previousMonth {
					want = "0002"
				}
				if parts[2] != want {
					t.Errorf("call %d: got %q, want the sequence %s", call, got, want)
				}
				previousMonth = parts[1]
			}
		})

		t.Run("first number of a new counter", func(t *testing.T) {
			for _, want := range []string{"F-000001", "F-000002"} {
				if got := generate(t, "new"); got != want {
					t.Errorf("got %q, want %q", got, want)
				}
			}
		})

		// Callers at the same time get each number once, also when the counter is not there yet.
		t.Run("callers at the same time", func(t *testing.T) {
			const callers, rounds = 8, 5
			for round := range rounds {
				nameid := fmt.Sprintf("shared %d", round)
				numbers, errs := make([]string, callers), make([]error, callers)
				start := make(chan struct{})
				var wg sync.WaitGroup
				for i := range callers {
					wg.Go(func() {
						<-start
						numbers[i], errs[i] = fnm.Generate(ctx, nameid, "UTC")
					})
				}
				close(start)
				wg.Wait()
				for _, err := range errs {
					if err != nil {
						t.Errorf("%s: %v", nameid, err)
					}
				}
				var want []string
				for i := range callers {
					want = append(want, fmt.Sprintf("F-%06d", i+1))
				}
				slices.Sort(numbers)
				if !slices.Equal(numbers, want) {
					t.Errorf("%s: got %q, want %q", nameid, numbers, want)
				}
			}
		})
	})
}
