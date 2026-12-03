package resetdatabases

// PostgreSQL tests of what happens between the plan and the reset: a target that changes after the plan, a commit
// made while the reset waits for the table locks, extensions the reset drops, and the markers of a refused reset.
// They run as engine_pg_test.go's do, under tools/test-postgres.sh.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
)

// installed is a database reset once in testing: it carries its marker and a chain of one migration, t1 empty.
func installed(t *testing.T) *run {
	t.Helper()
	r := newRun(t, newDatabase(t), "testing", chainFS(1, false))
	if err := r.exec(t, "", "--skip-confirmation"); err != nil {
		t.Fatalf("install: %v\n%s", err, r.out)
	}
	r.out.Reset()
	r.rec.events, r.rec.warnings = nil, nil
	return r
}

func (r *run) mustExec(t *testing.T, query string) {
	t.Helper()
	if _, err := r.db.ExecContext(ctxBG, query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// onceAt runs f at the first audit event of the kind whose detail holds detail.
func (r *run) onceAt(kind, detail string, f func()) {
	done := false
	r.rec.onAudit = func(ev AuditEvent) {
		if !done && ev.Kind == kind && strings.Contains(ev.Detail, detail) {
			done = true
			f()
		}
	}
}

func TestTargetChangedBeforeTheGoAheadShowsThePlanAgain(t *testing.T) {
	r := installed(t)
	r.onceAt("plan", "", func() { r.mustExec(t, "INSERT INTO t1 VALUES (1, 'written while the plan was read')") })
	// The keys are given for the first plan; the target changed meanwhile, so the plan comes again and asks again.
	if err := r.exec(t, "g\nk1\nk2\ns\n"); !errors.Is(err, errStopped) {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if n := strings.Count(r.out.String(), "==== Plan:"); n != 2 || !strings.Contains(r.out.String(), "The target changed between the plan and the go-ahead") {
		t.Fatalf("the plan was shown %d times:\n%s", n, r.out)
	}
	if k := strings.Join(r.rec.auditKinds(), ","); k != "plan,answer,plan,answer" || !strings.Contains(r.rec.events[1].Detail, "target changed") {
		t.Fatalf("audit %q", k)
	}
	if count(t, r.db, "SELECT count(*) FROM t1") != 1 {
		t.Fatal("the row written after the plan is gone without a second go-ahead")
	}

	// A second go-ahead, with the keys again, carries out the plan shown the second time.
	r.rec.events = nil
	r.out.Reset()
	r.onceAt("plan", "", func() { r.mustExec(t, "INSERT INTO t1 VALUES (2, 'written while the plan was read')") })
	if err := r.exec(t, "g\nk1\nk2\ng\nk1\nk2\n"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if k := strings.Join(r.rec.auditKinds(), ","); k != "plan,answer,plan,answer,done" {
		t.Fatalf("audit %q", k)
	}
	if !strings.Contains(r.out.String(), "public.t1: 2 rows lost") || count(t, r.db, "SELECT count(*) FROM t1") != 0 {
		t.Fatalf("the second plan does not show both rows, or the reset did not happen:\n%s", r.out)
	}
}

func TestTargetChangedWithSkipConfirmationStops(t *testing.T) {
	r := installed(t)
	r.onceAt("skip", "", func() { r.mustExec(t, "INSERT INTO t1 VALUES (1, 'written after the plan')") })
	err := r.exec(t, "", "--skip-confirmation")
	if err == nil || !strings.Contains(err.Error(), "the target changed while the plan was made again; nothing was written") {
		t.Fatalf("got %v\n%s", err, r.out)
	}
	if k := strings.Join(r.rec.auditKinds(), ","); k != "plan,skip,answer" {
		t.Fatalf("audit %q", k)
	}
	if count(t, r.db, "SELECT count(*) FROM t1") != 1 || markerOf(t, r.db) != "testing" {
		t.Fatal("something was written")
	}
}

func TestRecheckSeesACommitMadeWhileTheResetWaitsForTheLocks(t *testing.T) {
	r := installed(t)
	tx, err := r.db.BeginTx(ctxBG, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctxBG, "INSERT INTO t1 VALUES (7, 'committed during the lock wait')"); err != nil {
		t.Fatal(err)
	}
	// The other session commits once the reset waits for t1's lock, well before the 30 s lock_timeout.
	committed := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			var waiting int
			err := r.db.QueryRowContext(ctxBG, `SELECT count(*) FROM pg_catalog.pg_locks
				WHERE NOT granted AND database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database())
				  AND relation = 'public.t1'::regclass`).Scan(&waiting)
			if err != nil {
				_ = tx.Rollback()
				committed <- err
				return
			}
			if waiting > 0 {
				committed <- tx.Commit()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		_ = tx.Rollback()
		committed <- errors.New("no session waited for t1's lock within 15 s")
	}()
	err = r.exec(t, "", "--skip-confirmation")
	if cerr := <-committed; cerr != nil {
		t.Fatalf("the other session: %v; the run: %v\n%s", cerr, err, r.out)
	}
	if err == nil || !strings.Contains(err.Error(), "it was written to after the plan") {
		t.Fatalf("got %v\n%s", err, r.out)
	}
	if count(t, r.db, "SELECT count(*) FROM t1") != 1 {
		t.Fatal("the row committed during the lock wait was cleared")
	}
}

func TestExtensionsTheResetDropsAreInThePlan(t *testing.T) {
	r := installed(t)
	r.mustExec(t, "CREATE EXTENSION citext")
	if err := r.exec(t, "", "--plan"); !errors.Is(err, errPlanOnly) {
		t.Fatalf("%v\n%s", err, r.out)
	}
	out := r.out.String()
	if !strings.Contains(out, "drop the extensions citext (in public)") || !strings.Contains(out, "IRREVERSIBLE") || !strings.Contains(out, "the extensions citext are dropped") {
		t.Fatalf("the plan does not name the extension:\n%s", out)
	}
	if err := r.exec(t, "", "--skip-confirmation"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if count(t, r.db, "SELECT count(*) FROM pg_extension WHERE extname = 'citext'") != 0 {
		t.Fatal("the plan said the extension is dropped, and it is still there")
	}
}

func TestARefusedResetWritesNoMarker(t *testing.T) {
	r := newRun(t, newDatabase(t), "testing", chainFS(1, false))
	r.cfg.Framework.Files = &Files{Store: memStore(r.mem), Prefix: "seed/"}
	// After the go-ahead and the plan made again, right before the reset: the recheck refuses it.
	r.onceAt("answer", "go ahead", func() { r.mustExec(t, "CREATE TABLE written_after_the_plan (x int)") })
	err := r.exec(t, "g\nk1\nk2\n")
	if err == nil || !strings.Contains(err.Error(), "it was written to after the plan") {
		t.Fatalf("got %v\n%s", err, r.out)
	}
	if markerOf(t, r.db) != "" {
		t.Error("the refused reset left a marker in the database")
	}
	if _, ok := r.mem.Get(files.MarkerKey); ok {
		t.Error("the refused reset left a marker in the object store")
	}
	if count(t, r.db, "SELECT count(*) FROM pg_tables WHERE tablename = 'written_after_the_plan'") != 1 {
		t.Error("the table made after the plan is gone")
	}
}
