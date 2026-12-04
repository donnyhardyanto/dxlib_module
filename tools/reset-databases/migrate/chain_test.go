package migrate

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func chainFS() fstest.MapFS {
	return fstest.MapFS{
		"0001_users.up.sql":     file("CREATE TABLE users (id int);"),
		"0001_users.down.sql":   file("-- loses-data: every user\nDROP TABLE users;"),
		"0010_index.up.sql":     file("CREATE INDEX users_id ON users (id);"),
		"0010_index.down.sql":   file("-- loses-data: no\nDROP INDEX users_id;"),
		"0002_func.up.sql":      file("CREATE FUNCTION f() RETURNS int AS $body$ BEGIN; COMMIT; SELECT 1 $body$ LANGUAGE sql;"),
		"0002_func.down.sql":    file("-- loses-data: no\nALTER TABLE users RENAME TO users;"),
		"README.md":             file("not a migration"),
		"seed/ignored.down.sql": file("in a folder"),
	}
}

func TestLoadOrdersByNumber(t *testing.T) {
	chain, err := Load(chainFS())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range chain {
		ids = append(ids, m.ID)
	}
	if got := strings.Join(ids, ","); got != "0001_users,0002_func,0010_index" {
		t.Fatalf("order %s", got)
	}
	if chain[0].Loses != "every user" || chain[1].Loses != "" {
		t.Fatalf("loses: %q %q", chain[0].Loses, chain[1].Loses)
	}
	if chain[0].Checksum != Checksum(chain[0].Up, chain[0].Down) {
		t.Fatal("checksum")
	}
}

func TestLoadRefuses(t *testing.T) {
	cases := map[string]struct {
		fs   fstest.MapFS
		want string
	}{
		"misnamed":      {fstest.MapFS{"1_x.up.sql": file("x")}, "not named"},
		"no down":       {fstest.MapFS{"0001_x.up.sql": file("x")}, "needs both"},
		"no loses line": {fstest.MapFS{"0001_x.up.sql": file("x"), "0001_x.down.sql": file("DROP INDEX i;")}, "must start with"},
		"loses lie":     {fstest.MapFS{"0001_x.up.sql": file("x"), "0001_x.down.sql": file("-- loses-data: no\nDROP TABLE t;")}, "says \"loses-data: no\""},
		"empty":         {fstest.MapFS{"0001_x.up.sql": file("  \n"), "0001_x.down.sql": file("-- loses-data: no\nx")}, "is empty"},
		"commit":        {fstest.MapFS{"0001_x.up.sql": file("CREATE TABLE t(); COMMIT;"), "0001_x.down.sql": file("-- loses-data: t\nDROP TABLE t;")}, "holds COMMIT"},
		"begin":         {fstest.MapFS{"0001_x.up.sql": file("begin;\nCREATE TABLE t();"), "0001_x.down.sql": file("-- loses-data: t\nDROP TABLE t;")}, "holds BEGIN"},
		"start tx":      {fstest.MapFS{"0001_x.up.sql": file("START TRANSACTION; SELECT 1"), "0001_x.down.sql": file("-- loses-data: no\nSELECT 1;")}, "START TRANSACTION"},
		"same number":   {fstest.MapFS{"0001_a.up.sql": file("x"), "0001_b.up.sql": file("x")}, "same number"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(c.fs)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestTransactionControlReadsPastQuotes(t *testing.T) {
	for _, s := range []string{
		"SELECT 'COMMIT'; SELECT \"commit\";",
		"-- COMMIT;\nSELECT 1;",
		"/* outer /* COMMIT; */ still */ SELECT 1;",
		"DO $$ BEGIN PERFORM 1; END $$;",
		"SAVEPOINT a; ROLLBACK TO a;",
		"SELECT E'it\\'s; COMMIT';",
		"CREATE FUNCTION g() RETURNS void AS $f$ BEGIN; COMMIT; $f$ LANGUAGE sql;",
		"SELECT CASE WHEN true THEN 1 ELSE 2 END;",
		"CREATE FUNCTION h() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; SELECT CASE WHEN true THEN 2 END; END;",
		"CREATE OR REPLACE PROCEDURE p() LANGUAGE sql BEGIN ATOMIC INSERT INTO t VALUES (1); END; SELECT 1;",
	} {
		if w := transactionControl(s); w != "" {
			t.Errorf("%q: found %s", s, w)
		}
	}
	for s, want := range map[string]string{
		"SELECT 1; ROLLBACK;":      "ROLLBACK",
		"BEGIN WORK; SELECT 1;":    "BEGIN",
		"abort":                    "ABORT",
		"PREPARE TRANSACTION 'x';": "PREPARE TRANSACTION",
		"SELECT 'x'; COMMIT":       "COMMIT",
		"BEGIN ISOLATION LEVEL x;": "BEGIN",
		// END is PostgreSQL's COMMIT.
		"SELECT 1; END;":       "END",
		"END TRANSACTION;":     "END",
		"select 1;\nend work;": "END",
		"CREATE FUNCTION h() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; END; END;": "END",
		"SELECT CASE WHEN true THEN 1 END; COMMIT;":                                     "COMMIT",
		// A reserved word after AS or a dot is a column name, not a CASE or an END.
		"SELECT 1 AS case; COMMIT;":                          "COMMIT",
		"SELECT t.case FROM t; COMMIT;":                      "COMMIT",
		"SELECT CASE WHEN true THEN 1 END AS end; END;":      "END",
		"SELECT t.end, CASE WHEN true THEN 1 END; ROLLBACK;": "ROLLBACK",
		// A CASE or BEGIN ATOMIC never closed leaves the rest unchecked: refused by name.
		"SELECT CASE WHEN true THEN 1; COMMIT;":                               unclosedBody,
		"CREATE FUNCTION h() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1;": unclosedBody,
	} {
		if w := transactionControl(s); w != want {
			t.Errorf("%q: found %q, want %q", s, w, want)
		}
	}
}

// TestLoadExampleMigrations loads the example tool's migrations, so the scanner is checked on the SQL a new
// project starts from.
func TestLoadExampleMigrations(t *testing.T) {
	chain, err := Load(os.DirFS("../internal/example/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) == 0 {
		t.Fatal("no example migration loaded")
	}
}

func TestLoadRefusesAnUnclosedBody(t *testing.T) {
	_, err := Load(fstest.MapFS{
		"0001_x.up.sql":   file("SELECT CASE WHEN true THEN 1; COMMIT;"),
		"0001_x.down.sql": file("-- loses-data: no\nSELECT 1;"),
	})
	if err == nil || !strings.Contains(err.Error(), "never closed") {
		t.Fatalf("got %v, want a refusal naming the CASE or BEGIN ATOMIC never closed", err)
	}
}

func m(id, up string) Migration {
	down := "-- loses-data: no\nSELECT 1;"
	return Migration{ID: id, Up: up, Down: down, Checksum: Checksum(up, down)}
}

func TestCompare(t *testing.T) {
	a, b, c := m("0001_a", "A"), m("0002_b", "B"), m("0003_c", "C")
	if got := Compare([]Migration{a, b}, []Migration{a, b}); got.Kind != Same || got.Common != 2 {
		t.Fatalf("same: %+v", got)
	}
	if got := Compare([]Migration{a}, []Migration{a, b, c}); got.Kind != Behind || len(got.Up) != 2 || got.Up[0].ID != b.ID {
		t.Fatalf("behind: %+v", got)
	}
	if got := Compare(nil, []Migration{a}); got.Kind != Behind || len(got.Up) != 1 {
		t.Fatalf("empty: %+v", got)
	}
	got := Compare([]Migration{a, b, c}, []Migration{a})
	if got.Kind != Ahead || len(got.Down) != 2 || got.Down[0].ID != c.ID || got.Down[1].ID != b.ID {
		t.Fatalf("ahead: %+v", got)
	}
	changed := m("0002_b", "B changed")
	if got := Compare([]Migration{a, b}, []Migration{a, changed}); got.Kind != Split || got.Common != 1 || !strings.Contains(got.Reason, "changed after it was applied") {
		t.Fatalf("changed: %+v", got)
	}
	other := m("0002_other", "O")
	if got := Compare([]Migration{a, other}, []Migration{a, b}); got.Kind != Split || !strings.Contains(got.Reason, "does not carry") {
		t.Fatalf("unknown: %+v", got)
	}
	if got := Compare([]Migration{b, a}, []Migration{a, b}); got.Kind != Split || got.Common != 0 {
		t.Fatalf("reordered: %+v", got)
	}
	tampered := a
	tampered.Up = "A edited in the record"
	if got := Compare([]Migration{tampered}, []Migration{a, b}); got.Kind != Split || !strings.Contains(got.Reason, "record was changed") {
		t.Fatalf("tampered: %+v", got)
	}
}

func TestReport(t *testing.T) {
	a, b, other := m("0001_a", "A"), m("0002_b", "CREATE TABLE b();"), m("0002_other", "CREATE TABLE ```x```();")
	applied, carried := []Migration{a, other}, []Migration{a, b}
	c := Compare(applied, carried)
	r := Report("PostgreSQL main at db:5432/app", "testing", applied, carried, c, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	for _, want := range []string{
		"# Split migration chains: PostgreSQL main at db:5432/app",
		"Environment: testing", "after 1 common migration(s), the last being `0001_a`",
		"2. `0002_other` " + other.Checksum + " (differs)",
		"## Carried by this tool: `0002_b` (position 2)", "CREATE TABLE b();",
		"````sql\nCREATE TABLE ```x```();\n````", "What is needed to continue", "Nothing was changed",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("report lacks %q:\n%s", want, r)
		}
	}
	if strings.Contains(r, "## Applied in the database: `0001_a`") {
		t.Error("report details a common migration")
	}
}
