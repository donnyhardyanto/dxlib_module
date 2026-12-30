package resetdatabases

// These tests run the framework against a real PostgreSQL, as tools/test-postgres.sh starts one:
//
//	DXLIB_MODULE_TEST_POSTGRES=127.0.0.1:<port> DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD=... go test ./tools/reset-databases
//
// Each test makes its own database. Without the variables they are skipped.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/marker"
)

var ctxBG = context.Background()

// newDatabase makes an empty database and returns a pool on it.
func newDatabase(t *testing.T) *sql.DB {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	pw := os.Getenv("DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD")
	admin, err := openPostgres(host, port, "postgres", pw, "postgres", "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := "rt_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	if _, err := admin.ExecContext(ctxBG, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	db, err := openPostgres(host, port, "postgres", pw, name, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		_, _ = admin.ExecContext(ctxBG, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	return db
}

type run struct {
	cfg *Config
	rec *recorder
	out *bytes.Buffer
	db  *sql.DB
	mem *files.Memory
}

func newRun(t *testing.T, db *sql.DB, env string, migrations fstest.MapFS) *run {
	r := &run{rec: &recorder{}, out: &bytes.Buffer{}, db: db, mem: &files.Memory{Name: "memory-bucket"}}
	r.cfg = testConfig(env, r.rec)
	r.cfg.Databases[0].Migrations = migrations
	r.cfg.Framework.ReportFolder = t.TempDir()
	return r
}

// exec runs the framework with the arguments and the typed answers.
func (r *run) exec(t *testing.T, input string, args ...string) error {
	t.Helper()
	p, err := prepare(r.cfg, args, noEnv, r.out)
	if err != nil {
		return err
	}
	e := newEngine(r.cfg, p, strings.NewReader(input), r.out)
	e.targets = []*target{{cfg: r.cfg.Databases[0], db: r.db, name: "app (test)", carried: p.carried["app"]}}
	if r.cfg.Framework.Files != nil {
		e.store = r.mem
		if r.cfg.Framework.Files.External != nil {
			e.external, _ = r.cfg.Framework.Files.External(ctxBG)
		}
	}
	return e.runOnce(ctxBG)
}

func count(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(ctxBG, query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func markerOf(t *testing.T, db *sql.DB) string {
	t.Helper()
	m, err := marker.ReadPostgres(ctxBG, db)
	if err != nil {
		t.Fatal(err)
	}
	if m == nil {
		return ""
	}
	return m.Environment
}

func TestResetFromEmptyThenAgain(t *testing.T) {
	db := newDatabase(t)
	r := newRun(t, db, "testing", chainFS(2, false))
	doc := []byte("hello")
	r.cfg.Framework.Seed = fstest.MapFS{"docs/doc.txt": {Data: doc}}
	r.cfg.Framework.Files = &Files{Store: memStore(r.mem), Prefix: "seed/"}
	seeded := 0
	r.cfg.Framework.SeedSets = []SeedSet{{
		Name: "base", Environments: []string{"testing", "development"},
		Manifest: mustJSON(t, files.Manifest{Files: []files.Entry{entryOf("docs/doc.txt", doc, false)}}),
		Seed: func(ctx context.Context, s *SeedContext) error {
			seeded++
			_, err := s.Databases["app"].ExecContext(ctx, "INSERT INTO t1 (id, v) VALUES (1, $1)", s.Key("docs/doc.txt"))
			return err
		},
	}}

	if err := r.exec(t, "", "--skip-confirmation"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if markerOf(t, db) != "testing" || count(t, db, "SELECT count(*) FROM t1") != 1 || count(t, db, "SELECT count(*) FROM dxlib_reset.migration_chain") != 2 {
		t.Fatalf("after the first reset: marker %q\n%s", markerOf(t, db), r.out)
	}
	if _, ok := r.mem.Get(files.Key("seed/", entryOf("", doc, false).SHA256)); !ok {
		t.Fatalf("the seed file was not uploaded: %q", r.mem.Ops)
	}
	if _, ok := r.mem.Get(files.MarkerKey); !ok {
		t.Fatal("the object store got no marker")
	}
	if _, err := db.ExecContext(ctxBG, "INSERT INTO t1 VALUES (2, 'extra'); CREATE TABLE stray (x int)"); err != nil {
		t.Fatal(err)
	}
	r.out.Reset()
	if err := r.exec(t, "", "--skip-confirmation"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if !strings.Contains(r.out.String(), "IRREVERSIBLE") || !strings.Contains(r.out.String(), "public.t1: 2 rows lost") {
		t.Errorf("the second plan does not name the rows lost:\n%s", r.out)
	}
	if count(t, db, "SELECT count(*) FROM t1") != 1 || count(t, db, "SELECT count(*) FROM pg_tables WHERE tablename = 'stray'") != 0 || seeded != 2 {
		t.Fatalf("the second reset left data behind:\n%s", r.out)
	}
	if k := r.rec.auditKinds(); strings.Join(k, ",") != "plan,skip,done,plan,skip,done" {
		t.Errorf("audit %q", k)
	}
}

func TestPlanOnlyWritesNothing(t *testing.T) {
	db := newDatabase(t)
	r := newRun(t, db, "testing", chainFS(1, false))
	if err := r.exec(t, "", "--plan"); !errors.Is(err, errPlanOnly) {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if markerOf(t, db) != "" || count(t, db, "SELECT count(*) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog','information_schema')") != 0 {
		t.Fatal("--plan wrote to the database")
	}
	if !strings.Contains(r.out.String(), "write the environment marker testing") || !strings.Contains(r.out.String(), "apply 1 migrations, 0001_t to 0001_t") {
		t.Errorf("plan:\n%s", r.out)
	}
}

func TestStopAndGoAheadWithTheKeys(t *testing.T) {
	db := newDatabase(t)
	r := newRun(t, db, "production", chainFS(1, false))
	if err := r.exec(t, "s\n"); !errors.Is(err, errStopped) || markerOf(t, db) != "" {
		t.Fatalf("stop: %v, marker %q", err, markerOf(t, db))
	}
	if err := r.exec(t, "g\nk1\nwrong\n"); err == nil || markerOf(t, db) != "" {
		t.Fatalf("wrong key: %v, marker %q", err, markerOf(t, db))
	}
	// Change the files option (no store here: nothing changes), then go ahead.
	if err := r.exec(t, "c\n1\nc\n1\ng\nk1\nk2\n"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if markerOf(t, db) != "production" || count(t, db, "SELECT count(*) FROM t1") != 0 {
		t.Fatal("the install into an empty production database did not happen")
	}
}

func TestMarkerMismatchStopsEverything(t *testing.T) {
	db := newDatabase(t)
	if err := (&marker.Postgres{DB: db, Name: "x"}).Create(ctxBG, marker.Marker{Environment: "production"}); err != nil {
		t.Fatal(err)
	}
	r := newRun(t, db, "testing", chainFS(1, false))
	err := r.exec(t, "", "--skip-confirmation")
	var rf *refusal
	if !errors.As(err, &rf) || rf.kind != WarnMarkerMismatch || strings.Join(r.rec.kinds(), ",") != WarnMarkerMismatch {
		t.Fatalf("%v, alarms %q", err, r.rec.kinds())
	}
	if count(t, db, "SELECT count(*) FROM pg_tables WHERE schemaname = 'public'") != 0 {
		t.Fatal("something was written")
	}
}

func TestMissingMarkerOnADatabaseWithDataStops(t *testing.T) {
	db := newDatabase(t)
	if _, err := db.ExecContext(ctxBG, "CREATE TABLE old (x int); INSERT INTO old VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	r := newRun(t, db, "development", chainFS(1, false))
	err := r.exec(t, "", "--skip-confirmation")
	var rf *refusal
	if !errors.As(err, &rf) || rf.kind != WarnMarkerMismatch || !strings.Contains(rf.detail, "--set-marker development") {
		t.Fatalf("got %v", err)
	}
	// The owner marks it on purpose; then a reset of the database made before the framework goes ahead.
	if err := r.exec(t, "k1\nk2\n", "--set-marker", "development"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if k := r.rec.kinds(); k[len(k)-1] != WarnMarkerChanged {
		t.Fatalf("alarms %q", k)
	}
	if err := r.exec(t, "", "--skip-confirmation"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if count(t, db, "SELECT count(*) FROM pg_tables WHERE tablename = 'old'") != 0 || count(t, db, "SELECT count(*) FROM t1") != 0 {
		t.Fatal("the reset did not clear the old database")
	}
}

func TestWipeRefusedInStagingAndMigrateAllowed(t *testing.T) {
	db := newDatabase(t)
	r := newRun(t, db, "staging", chainFS(1, false))
	if err := r.exec(t, "g\nk1\nk2\n"); err != nil {
		t.Fatalf("install: %v\n%s", err, r.out)
	}
	if _, err := db.ExecContext(ctxBG, "INSERT INTO t1 VALUES (1, 'kept')"); err != nil {
		t.Fatal(err)
	}
	err := r.exec(t, "g\nk1\nk2\n")
	var rf *refusal
	if !errors.As(err, &rf) || rf.kind != WarnRuleRefused || !strings.Contains(rf.detail, "--migrate") {
		t.Fatalf("got %v", err)
	}
	r.cfg.Databases[0].Migrations = chainFS(2, false)
	if err := r.exec(t, "g\nk1\nk2\n", "--migrate"); err != nil {
		t.Fatalf("migrate up: %v\n%s", err, r.out)
	}
	if count(t, db, "SELECT count(*) FROM t1") != 1 || count(t, db, "SELECT count(*) FROM t2") != 0 {
		t.Fatal("--migrate lost the data or did not go up")
	}
}

func TestMigrateDownShowsWhatIsLost(t *testing.T) {
	db := newDatabase(t)
	r := newRun(t, db, "testing", chainFS(2, true))
	if err := r.exec(t, "", "--skip-confirmation"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	r.cfg.Databases[0].Migrations = chainFS(1, false)
	r.out.Reset()
	if err := r.exec(t, "", "--migrate", "--skip-confirmation"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if !strings.Contains(r.out.String(), "down 0002_t (LOSES DATA: every row of t2)") || !strings.Contains(r.out.String(), "IRREVERSIBLE") {
		t.Errorf("plan:\n%s", r.out)
	}
	if count(t, db, "SELECT count(*) FROM pg_tables WHERE tablename = 't2'") != 0 || count(t, db, "SELECT count(*) FROM dxlib_reset.migration_chain") != 1 {
		t.Fatal("the down did not happen")
	}
}

func TestSplitChainStopsWithAReport(t *testing.T) {
	db := newDatabase(t)
	r := newRun(t, db, "testing", chainFS(2, false))
	if err := r.exec(t, "", "--skip-confirmation"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	changed := chainFS(2, false)
	changed["0002_t.up.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE t2 (id bigint PRIMARY KEY);")}
	r.cfg.Databases[0].Migrations = changed
	for _, args := range [][]string{{"--migrate", "--skip-confirmation"}, {"--skip-confirmation"}} {
		err := r.exec(t, "", args...)
		var rf *refusal
		if !errors.As(err, &rf) || rf.kind != WarnSplitChain || rf.report == "" {
			t.Fatalf("%q: got %v", args, err)
		}
		st, err := os.Stat(rf.report)
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("report %s: %v %v", rf.report, err, st)
		}
		text, _ := os.ReadFile(rf.report)
		if !strings.Contains(string(text), "0002_t") || filepath.Dir(rf.report) != r.cfg.Framework.ReportFolder {
			t.Fatalf("report:\n%s", text)
		}
	}
	if count(t, db, "SELECT count(*) FROM dxlib_reset.migration_chain") != 2 {
		t.Fatal("the split changed the chain")
	}
}

func TestExternalFileWithTheWrongContentIsRefused(t *testing.T) {
	db := newDatabase(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRun(t, db, "testing", chainFS(1, false))
	r.cfg.Framework.Files = &Files{Store: memStore(r.mem), External: func(context.Context) (files.Source, error) { return files.Folder{Path: dir}, nil }}
	r.cfg.Framework.SeedSets = []SeedSet{{Name: "big", Environments: []string{"testing"}, Manifest: mustJSON(t, files.Manifest{Files: []files.Entry{entryOf("big.bin", []byte("original"), true)}})}}
	err := r.exec(t, "", "--skip-confirmation")
	var rf *refusal
	if !errors.As(err, &rf) || rf.kind != WarnSHA256Mismatch {
		t.Fatalf("got %v", err)
	}
	if markerOf(t, db) != "" || len(r.mem.Ops) != 0 {
		t.Fatal("something was written")
	}
}

func TestPruneFallsBackToRelinkWhereNotAllowed(t *testing.T) {
	db := newDatabase(t)
	rules := []byte(`{"production":{},"lab":{"automatic_reset":true,"skip_confirmation":true,"wipe":true}}`)
	r := newRun(t, db, "lab", chainFS(1, false))
	r.cfg.Framework.Rules = rules
	r.cfg.Framework.Files = &Files{Store: memStore(r.mem), Prefix: "s/"}
	r.mem.Set("s/"+entryOf("", []byte("orphan"), false).SHA256, []byte("orphan"))
	r.mem.Set(files.MarkerKey, []byte(`{"environment":"lab"}`))
	if err := r.exec(t, "", "--skip-confirmation", "--files", "prune"); err == nil {
		t.Fatal("an explicit prune was allowed")
	}
	if err := r.exec(t, "", "--skip-confirmation"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if !strings.Contains(r.out.String(), "relink, not the default prune") || len(r.mem.Ops) != 0 {
		t.Fatalf("ops %q\n%s", r.mem.Ops, r.out)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
