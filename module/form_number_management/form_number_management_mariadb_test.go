package form_number_management

// Runs against a real MariaDB, as tools/test-mariadb.sh starts one:
//
//	DXLIB_MODULE_TEST_MARIADB=127.0.0.1:<port> DXLIB_MODULE_TEST_MARIADB_ROOT_PASSWORD=... go test ./module/form_number_management
//
// Without the variables it is skipped.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/db"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
)

// mariaDBCounters makes the table of the counters as dxlib names it on MariaDB: one name with the dot in it, in the
// database that the script makes.
func mariaDBCounters(t *testing.T) (*DxmFormNumberManagement, *databases.DXDatabase) {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_MARIADB")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_MARIADB is not set; run tools/test-mariadb.sh")
	}
	nameId := fmt.Sprintf("form-number-mariadb-test-%d", time.Now().UnixNano())
	d := databases.Manager.NewDatabase(nameId, false, false)
	d.DatabaseType = base.DXDatabaseTypeMariaDB
	d.Address = addr
	d.UserName = "root"
	d.UserPassword = os.Getenv("DXLIB_MODULE_TEST_MARIADB_ROOT_PASSWORD")
	d.DatabaseName = "dxlib_module_test"
	d.IsConfigured = true
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString = cs
	d.NonSensitiveConnectionString = "test"
	if err := d.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Connection.Exec("DROP TABLE IF EXISTS `form_number_management.form_number_counters`")
		_ = d.Disconnect()
	})
	for _, q := range []string{
		"DROP TABLE IF EXISTS `form_number_management.form_number_counters`",
		"CREATE TABLE `form_number_management.form_number_counters`" + ` (
			id bigint AUTO_INCREMENT PRIMARY KEY,
			nameid varchar(100) NOT NULL UNIQUE,
			type varchar(20) NOT NULL DEFAULT 'CONTINUOUS',
			template varchar(100) NOT NULL DEFAULT '%s-%06d',
			prefix varchar(20) NOT NULL DEFAULT 'F',
			last_year bigint NOT NULL,
			last_month bigint NOT NULL,
			last_sequence bigint NOT NULL,
			updated_at datetime)`,
	} {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	fnm := &DxmFormNumberManagement{}
	fnm.Init(nameId)
	return fnm, d
}

// A RESET_PER_MONTH counter last used in an earlier month starts again at 1. On MariaDB the counter kept
// counting (BUG-029): ON DUPLICATE KEY UPDATE assigns left to right, so last_year and last_month were already
// the new month when the CASE compared them.
func TestMariaDBResetPerMonthStartsAgainInANewMonth(t *testing.T) {
	fnm, d := mariaDBCounters(t)
	if _, err := d.Connection.Exec("INSERT INTO `form_number_management.form_number_counters`" + `
		(nameid, type, template, prefix, last_year, last_month, last_sequence)
		VALUES ('monthly', 'RESET_PER_MONTH', '%s-%s-%04d', 'M', 2000, 1, 41)`); err != nil {
		t.Fatal(err)
	}
	// Generate reads the clock itself, so the month is read from each number: a run that crosses a month end
	// between the calls gets 0001 twice, each in its own month.
	prevMonth := ""
	for call := 1; call <= 2; call++ {
		before := time.Now().UTC().Format("0601")
		got, err := fnm.Generate(context.Background(), "monthly", "UTC")
		if err != nil {
			t.Fatalf("call %d: %v", call, err)
		}
		after := time.Now().UTC().Format("0601")
		parts := strings.Split(got, "-")
		if len(parts) != 3 || parts[0] != "M" || (parts[1] != before && parts[1] != after) {
			t.Fatalf("call %d: %q, want M-%s-nnnn", call, got, after)
		}
		want := "0001"
		if parts[1] == prevMonth {
			want = "0002"
		}
		if parts[2] != want {
			t.Fatalf("call %d: %q, want sequence %s in month %s", call, got, want, parts[1])
		}
		prevMonth = parts[1]
	}
}

func TestMariaDBContinuousKeepsCounting(t *testing.T) {
	fnm, d := mariaDBCounters(t)
	if _, err := d.Connection.Exec("INSERT INTO `form_number_management.form_number_counters`" + `
		(nameid, type, template, prefix, last_year, last_month, last_sequence)
		VALUES ('running', 'CONTINUOUS', '%s-%06d', 'C', 2000, 1, 41)`); err != nil {
		t.Fatal(err)
	}
	got, err := fnm.Generate(context.Background(), "running", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if got != "C-000042" {
		t.Fatalf("%q, want C-000042", got)
	}
	// dxlib reads the same table (BUG-086).
	_, row, err := fnm.FormNumberCounter.SelectOne(context.Background(), &log.Log, []string{"last_sequence"}, utils.JSON{"nameid": "running"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if row["last_sequence"] != int64(42) {
		t.Fatalf("FormNumberCounter reads %v, want last_sequence 42", row)
	}
}

// BUG-086: the query names the table as dxlib does. This needs no MariaDB.
func TestMariaDBQueryNamesTheTableAsDxlibDoes(t *testing.T) {
	want := "INSERT INTO " + db.QualifyTableNameForExec(base.DXDatabaseTypeMariaDB, "form_number_management.form_number_counters") + " ("
	if q := (&DxmFormNumberManagement{}).getMariaDBQuery(); !strings.Contains(q, want) {
		t.Errorf("the query has no %q:\n%s", want, q)
	}
}
