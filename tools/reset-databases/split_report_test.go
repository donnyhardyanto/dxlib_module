package resetdatabases

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/migrate"
)

// A split report that cannot be written goes to the run's output only: the alarm and the audit get the reason and
// the path, never the migrations' SQL.
func TestSplitReportThatCannotBeWrittenStaysOutOfAlarmAndAudit(t *testing.T) {
	rec := &recorder{}
	cfg := testConfig("testing", rec)
	missing := filepath.Join(t.TempDir(), "no-such-folder")
	cfg.Framework.ReportFolder = missing
	out := &bytes.Buffer{}
	p, err := prepare(cfg, nil, noEnv, out)
	if err != nil {
		t.Fatal(err)
	}
	e := newEngine(cfg, p, strings.NewReader(""), out)
	const sql = "CREATE TABLE secret_shape (id int);"
	mig := func(id string) migrate.Migration {
		down := "-- loses-data: no\nSELECT 1;"
		return migrate.Migration{ID: id, Up: sql, Down: down, Checksum: migrate.Checksum(sql, down)}
	}
	applied, carried := []migrate.Migration{mig("0001_db")}, []migrate.Migration{mig("0001_tool")}
	dp := dbPlan{t: &target{cfg: cfg.Databases[0], name: "app (test)", carried: carried}, applied: applied, cmp: migrate.Compare(applied, carried)}

	err = e.refuseSplit(ctxBG, dp)
	var r *refusal
	if !errors.As(err, &r) || r.kind != WarnSplitChain || r.report != "" {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(out.String(), sql) || !strings.Contains(out.String(), "Split report (not written to "+missing) {
		t.Fatalf("the report is not in the output:\n%s", out)
	}
	if strings.Contains(err.Error(), sql) {
		t.Errorf("the refusal carries the SQL: %v", err)
	}
	if len(rec.warnings) != 1 || len(rec.events) != 1 {
		t.Fatalf("warnings %d, audit events %d", len(rec.warnings), len(rec.events))
	}
	for _, s := range []string{rec.warnings[0].Detail, rec.warnings[0].Report, rec.events[0].Detail} {
		if strings.Contains(s, sql) || strings.Contains(s, "secret_shape") {
			t.Errorf("the alarm or the audit carries the SQL: %q", s)
		}
	}
	if !strings.Contains(rec.warnings[0].Detail, missing) || !strings.Contains(rec.warnings[0].Detail, "no such file or directory") || !strings.Contains(rec.events[0].Detail, missing) {
		t.Errorf("the reason or the path is missing: %q / %q", rec.warnings[0].Detail, rec.events[0].Detail)
	}
}
