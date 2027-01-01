package general

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib_module/v2/module/audit_log"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql/enginetest"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
)

func script(part string, version int64, statements ...string) SchemaScript {
	return SchemaScript{PartNameId: part, Version: version, Name: change(part, version, "").Name, Statements: statements}
}

func listScript(t *testing.T, databaseType base.DXDatabaseType) SchemaScript {
	t.Helper()
	s, err := SchemaMigrationScript(databaseType)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wantError(t *testing.T, err error, prefix string, parts ...string) {
	t.Helper()
	if err == nil || !strings.HasPrefix(err.Error(), prefix) {
		t.Fatalf("got the error %v, want %s", err, prefix)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("the error has no %q: %v", p, err)
		}
	}
}

func TestSchemaScriptsAreChecked(t *testing.T) {
	first := listScript(t, base.DXDatabaseTypeMariaDB)
	renamed := first
	renamed.Name = "other"
	for want, scripts := range map[string][]SchemaScript{
		"the first change must be":              nil,
		`must be the one that SchemaMigration`:  {script("shop", 1, "a"), first},
		`part "shop" version 1 has no statemen`: {first, script("shop", 1)},
		"statement 2 is empty":                  {first, script("shop", 1, "a", " \n")},
		"version 2 comes after version 3":       {first, script("shop", 3, "a"), script("audit_log", 1, "a"), script("shop", 2, "a")},
		"version 1 comes after version 1":       {first, script("shop", 1, "a"), script("shop", 1, "a")},
		"Version is 0":                          {first, script("shop", 0, "a")},
		"the first change must be the one":      {renamed},
	} {
		wantError(t, checkScripts(base.DXDatabaseTypeMariaDB, "1.0", scripts), "SCHEMA_CHANGE_NOT_VALID", want)
	}
	wantError(t, checkScripts(base.DXDatabaseTypeMariaDB, "", []SchemaScript{first}), "SCHEMA_CHANGE_NOT_VALID", "appVersion has 0")
	if err := checkScripts(base.DXDatabaseTypeMariaDB, "1.0", []SchemaScript{first, script("shop", 2, "a"), script("audit_log", 1, "a"), script("shop", 5, "a")}); err != nil {
		t.Error(err)
	}
}

func TestResumeOfASchemaChange(t *testing.T) {
	s := script("shop", 1, "a", "b", "c")
	for _, c := range []struct {
		status SchemaMigrationStatus
		hash   string
		done   int
		err    string
	}{
		{SchemaMigrationFailed, s.progress(0), 0, ""},
		{SchemaMigrationFailed, s.progress(2), 2, ""},
		{SchemaMigrationFailed, script("shop", 1, "a", "b", "wrong").progress(2), 2, ""},
		{SchemaMigrationStarted, s.progress(3), 3, ""},
		{SchemaMigrationStarted, s.progress(1), 0, "SCHEMA_MIGRATION_UNFINISHED"},
		{SchemaMigrationFailed, script("shop", 1, "other", "b").progress(1), 0, "SCHEMA_CHANGE_EDITED"},
		{SchemaMigrationFailed, script("shop", 1, "a", "b", "c", "d").progress(4), 0, "SCHEMA_CHANGE_EDITED"},
		{SchemaMigrationSucceeded, script("shop", 1, "a").Change().FileHash, 0, "SCHEMA_CHANGE_EDITED"},
		{SchemaMigrationFailed, s.Change().FileHash, 0, "SCHEMA_MIGRATION_UNFINISHED"}, // written with Start and Finish
		{SchemaMigrationSucceeded, s.progress(2), 0, "SCHEMA_MIGRATION_UNFINISHED"},    // changed by hand
		{SchemaMigrationSucceeded, s.progress(3), 0, "SCHEMA_MIGRATION_UNFINISHED"},
	} {
		done, err := resume(s, s.Change(), SchemaMigration{SchemaChange: SchemaChange{FileHash: c.hash}, Status: c.status})
		if c.err != "" {
			wantError(t, err, c.err, `part "shop" version 1`)
		} else if err != nil || done != c.done {
			t.Errorf("%s %s: got %d, %v, want %d", c.status, c.hash, done, err, c.done)
		}
	}
}

// When a commit gives an error, the database may have saved the change.
func TestAnErrorOfACommitDoesNotSayWhatIsSaved(t *testing.T) {
	s := script("shop", 1, "a")
	for _, together := range []bool{true, false} {
		r := schemaRun{script: s, change: s.Change(), at: 1, place: "the row in " + tableSchemaMigration, commits: true}
		err := r.failed(context.Background(), nil, together, true, errors.New("the connection broke"))
		wantError(t, err, "SCHEMA_CHANGE_FAILED", "the commit of the row in general.schema_migration: the connection broke; nobody knows if this is saved")
	}
}

func TestTheLogSaysWhereAChangeStarts(t *testing.T) {
	for done, want := range []string{"from statement 1 of 2", "from statement 2 of 2", "its 2 statements ran before, and only its row is left"} {
		if got := (&schemaRun{script: script("shop", 1, "a", "b"), done: done}).from(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestAnErrorNamesTheStatementWithoutItsValues(t *testing.T) {
	for text, want := range map[string]string{
		"-- A user's table\nCREATE TABLE \"a\".\"b\" (\n  x\n)": `statement 1 of 1 (CREATE TABLE "a"."b" ...)`,
		"CREATE USER reader IDENTIFIED BY geheim":               "statement 1 of 1 (CREATE USER reader IDENTIFIED BY ...)",
		"ALTER ROLE reader PASSWORD 'geheim'":                   "statement 1 of 1 (ALTER ROLE reader PASSWORD ...)",
		"INSERT INTO b VALUES('geheim')":                        "statement 1 of 1 (INSERT INTO b VALUES ...)",
		"DROP":                                                  "statement 1 of 1 (DROP ...)",
	} {
		if got := script("shop", 1, text).statement(0); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestSchemaFileStatements(t *testing.T) {
	got := SchemaFileStatements([]byte("-- The items;\nCREATE A (\n  x ';' y\n); \r\n\n-- Second\nCREATE B;\n-- the end;"))
	if want := []string{"CREATE A (\n  x ';' y\n)", "-- Second\nCREATE B"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// runner has what the engine tests need on one database.
type runner struct {
	t        *testing.T
	d        *databases.DXDatabase
	list     SchemaScript
	together bool // a change and its row are one transaction
}

func eachRunner(t *testing.T, f func(t *testing.T, r runner)) {
	t.Helper()
	enginetest.Each(t, []string{"GENERAL"}, func(t *testing.T, d *databases.DXDatabase) {
		f(t, runner{t, d, listScript(t, d.DatabaseType), d.DatabaseType == base.DXDatabaseTypePostgreSQL || d.DatabaseType == base.DXDatabaseTypeSQLServer})
	})
}

func (r runner) table(name string) string {
	return enginetest.QuoteTable(r.d.DatabaseType, "general."+name)
}

func (r runner) run(scripts ...SchemaScript) (string, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ran, err := RunSchemaChanges(ctx, r.d.NameId, "1.0", append([]SchemaScript{r.list}, scripts...))
	return describe(ran), err
}

func (r runner) mustRun(want string, scripts ...SchemaScript) {
	r.t.Helper()
	if ran, err := r.run(scripts...); err != nil || ran != want {
		r.t.Fatalf("ran %q, %v, want %q", ran, err, want)
	}
}

func (r runner) migrations() SchemaMigrations {
	r.t.Helper()
	m, err := SchemaMigrationsOf(r.d.NameId)
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

// wantRows checks the list. The first row is the one of the list itself.
func (r runner) wantRows(want string) []SchemaMigration {
	r.t.Helper()
	have, err := r.migrations().List(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	if got := describeRows(have); got != want {
		r.t.Errorf("the list is %q, want %q", got, want)
	}
	return have
}

func (r runner) wantCount(name string, want int64) {
	r.t.Helper()
	n, _, err := enginesql.OnDatabase(r.d).Integer(context.Background(), "SELECT COUNT(*) AS n FROM "+r.table(name), nil)
	if err != nil || n != want {
		r.t.Errorf("%s has %d rows, %v, want %d", name, n, err, want)
	}
}

func (r runner) wantTable(name string, want bool) {
	r.t.Helper()
	if there, err := enginesql.OnDatabase(r.d).TableExists(context.Background(), "general."+name); err != nil || there != want {
		r.t.Errorf("the table %s is there: %v, %v, want %v", name, there, err, want)
	}
}

func TestEngineRunSchemaChanges(t *testing.T) {
	eachRunner(t, func(t *testing.T, r runner) {
		item, visit := r.table("item"), r.table("visit")
		// The part shop comes first, although audit_log is before it in the alphabet.
		shop1 := script("shop", 1, "CREATE TABLE "+item+" (n INTEGER, opens VARCHAR(20))", "INSERT INTO "+item+" VALUES (1, 'a:b 08:30')")
		log1 := script("audit_log", 1, "CREATE TABLE "+visit+" (n INTEGER)", "INSERT INTO "+visit+" SELECT n FROM "+item)
		shop2 := script("shop", 2, "ALTER TABLE "+item+" ADD m INTEGER", "UPDATE "+item+" SET m = n + 1")

		r.d.Connection.SetMaxOpenConns(1) // the runner needs one connection only
		r.mustRun("schema_migration, shop 1, audit_log 1, shop 2", shop1, log1, shop2)
		r.d.Connection.SetMaxOpenConns(0)
		rows := r.wantRows("audit_log 1 SUCCEEDED, schema_migration SUCCEEDED, shop 1 SUCCEEDED, shop 2 SUCCEEDED")
		r.wantCount("item", 1)
		r.wantCount("visit", 1)
		for _, m := range rows {
			if m.AppVersion != "1.0" || m.EndTime.Before(m.StartTime) || m.EndTime.IsZero() {
				t.Errorf("the row is %+v", m)
			}
		}
		if d := CompareSchema([]SchemaChange{r.list.Change(), shop1.Change(), log1.Change(), shop2.Change()}, rows); !d.None() {
			t.Errorf("the difference is %+v", d)
		}

		// A second run does nothing.
		r.mustRun("", shop1, log1, shop2)
		if again := r.wantRows("audit_log 1 SUCCEEDED, schema_migration SUCCEEDED, shop 1 SUCCEEDED, shop 2 SUCCEEDED"); !slices.Equal(again, rows) {
			t.Errorf("the rows were %+v, and are %+v", rows, again)
		}
		r.wantCount("item", 1)

		// Edited changes are refused, all of them, and the new change does not run.
		insert := script("shop", 3, "INSERT INTO "+item+" (n) VALUES (3)")
		edited1, edited2 := shop1, log1
		edited1.Statements = []string{shop1.Statements[0], "INSERT INTO " + item + " VALUES (2, 'x')"}
		edited2.Statements = log1.Statements[:1]
		ran, err := r.run(edited1, edited2, shop2, insert)
		wantError(t, err, "SCHEMA_CHANGE_EDITED", `part "shop" version 1 `, `part "audit_log" version 1 `, shop1.Change().FileHash, edited1.Change().FileHash)
		if ran != "" {
			t.Errorf("ran %q", ran)
		}
		r.wantCount("item", 1)

		// Only the new change runs. A row that the list does not have stays as it is.
		r.mustRun("shop 3", shop1, shop2, insert)
		r.wantCount("item", 2)

		// A new change with a version under one that ran is refused.
		if ran, err = r.run(shop1, log1, shop2, insert, script("invoice", 2, "DROP TABLE "+item)); err != nil || ran != "invoice 2" {
			t.Fatalf("ran %q, %v", ran, err)
		}
		_, err = r.run(shop1, script("invoice", 1, "DROP TABLE "+visit), script("invoice", 2, "DROP TABLE "+item))
		wantError(t, err, "SCHEMA_CHANGE_OUT_OF_ORDER", `part "invoice" version 1`, "version 2 ran already")
		// Also when the list does not have the higher version, such as the list of an older app.
		ran, err = r.run(shop1, script("invoice", 1, "DROP TABLE "+visit))
		wantError(t, err, "SCHEMA_CHANGE_OUT_OF_ORDER", `part "invoice" version 1`, "version 2 ran already")
		if ran != "" {
			t.Errorf("ran %q", ran)
		}
		r.wantTable("visit", true)

		if r.together { // one text can have many statements
			r.mustRun("photo 1", script("photo", 1, "CREATE TABLE "+item+" (n INTEGER); INSERT INTO "+item+" VALUES (7); INSERT INTO "+item+" VALUES (8);"))
			r.wantCount("item", 2)
		}
	})
}

// The tables that this repository has, as the README says to use them.
func TestEngineRunnerMakesTheTablesOfTheModules(t *testing.T) {
	enginetest.Each(t, []string{"GENERAL", "AUDIT_LOG"}, func(t *testing.T, d *databases.DXDatabase) {
		must := func(statements []string, err error) []string {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			return statements
		}
		r := runner{t: t, d: d, list: listScript(t, d.DatabaseType)}
		scripts := []SchemaScript{
			script("audit_log", 1, must(audit_log.SchemaStatements(d.DatabaseType, audit_log.SchemaSetErrorLog))...),
			script("general", 2, must(SchemaStatements(d.DatabaseType, SchemaSetProperty))...),
			script("audit_log", 2, must(audit_log.SchemaStatements(d.DatabaseType, audit_log.SchemaSetActivityOutbox))...),
			script("audit_log", 3, must(audit_log.SchemaStatements(d.DatabaseType, audit_log.SchemaSetActivityLog))...),
		}
		want := "schema_migration, audit_log 1, general 2, audit_log 2, audit_log 3"
		if d.DatabaseType == base.DXDatabaseTypePostgreSQL {
			text, err := (&user_management.DxmUserManagement{}).PostgreSQLSchema()
			scripts = append(scripts, script("user_management", 1, must([]string{text}, err)...))
			want += ", user_management 1"
		}
		r.mustRun(want, scripts...)
		r.mustRun("", scripts...)
	})
}

// Each change adds a row, so a change that ran twice shows.
func TestEngineTwoRunnersAtOnce(t *testing.T) {
	eachRunner(t, func(t *testing.T, r runner) {
		item := r.table("item")
		scripts := []SchemaScript{script("shop", 1, "CREATE TABLE "+item+" (n INTEGER)", "INSERT INTO "+item+" VALUES (1)")}
		for v := int64(2); v <= 6; v++ {
			scripts = append(scripts, script("shop", v, "INSERT INTO "+item+" VALUES (1)"))
		}
		// Both wait for the lock, so that both start at the same time.
		session, err := enginesql.LockSchema(context.Background(), r.d)
		if err != nil {
			t.Fatal(err)
		}
		type result struct {
			ran string
			err error
		}
		results := make(chan result, 2)
		for range 2 {
			go func() {
				ran, err := r.run(scripts...)
				results <- result{ran, err}
			}()
		}
		time.Sleep(3 * schemaTestPause)
		select {
		case early := <-results:
			t.Fatalf("a runner ended while another one had the lock: %+v", early)
		default:
		}
		session.Close()
		got := []result{<-results, <-results}
		var all []string // the runners can share the changes
		for _, g := range got {
			if g.err != nil {
				t.Error(g.err)
			}
			if g.ran != "" {
				all = append(all, strings.Split(g.ran, ", ")...)
			}
		}
		slices.Sort(all)
		if want := "schema_migration, shop 1, shop 2, shop 3, shop 4, shop 5, shop 6"; strings.Join(all, ", ") != want {
			t.Errorf("the runners ran %+v, want each of %s one time", got, want)
		}
		r.wantCount("item", 6)
	})
}

const schemaTestPause = 250 * time.Millisecond

// A setting that a change leaves in its session does not reach the next change.
func TestEngineASettingEndsWithItsChange(t *testing.T) {
	type setting struct{ set, isSet string }
	settings := map[base.DXDatabaseType]setting{
		base.DXDatabaseTypePostgreSQL: {"SET search_path TO general", "current_schema() = 'general'"},
		base.DXDatabaseTypeMariaDB:    {"SET SESSION sql_mode = 'ANSI_QUOTES'", "@@SESSION.sql_mode = 'ANSI_QUOTES'"},
		base.DXDatabaseTypeSQLServer:  {"SET DATEFIRST 3", "@@DATEFIRST = 3"},
		base.DXDatabaseTypeOracle:     {"ALTER SESSION SET CURRENT_SCHEMA = GENERAL", "SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') = 'GENERAL'"},
	}
	eachRunner(t, func(t *testing.T, r runner) {
		item, visit, s := r.table("item"), r.table("visit"), settings[r.d.DatabaseType]
		addWhenSet := "INSERT INTO " + visit + " SELECT n FROM " + item + " WHERE " + s.isSet
		r.d.Connection.SetMaxOpenConns(1)
		r.mustRun("schema_migration, shop 1, shop 2",
			script("shop", 1, "CREATE TABLE "+item+" (n INTEGER)", "INSERT INTO "+item+" VALUES (1)", "CREATE TABLE "+visit+" (n INTEGER)", s.set, addWhenSet),
			script("shop", 2, addWhenSet))
		r.d.Connection.SetMaxOpenConns(0)
		r.wantCount("visit", 1) // from the change that made the setting
	})
}

func TestEngineRunnerWaitsUntilItsContextEnds(t *testing.T) {
	eachRunner(t, func(t *testing.T, r runner) {
		session, err := enginesql.LockSchema(context.Background(), r.d)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*schemaTestPause)
		defer cancel()
		_, err = RunSchemaChanges(ctx, r.d.NameId, "1.0", []SchemaScript{r.list})
		wantError(t, err, "SCHEMA_LOCK_NOT_FREE", "another runner", "deadline exceeded")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the error does not wrap the end of the context: %v", err)
		}
		session.Close()
		r.mustRun("schema_migration")
	})
}

func TestEngineAFailedChangeGoesOn(t *testing.T) {
	eachRunner(t, func(t *testing.T, r runner) {
		item, visit := r.table("item"), r.table("visit")
		shop1 := script("shop", 1, "CREATE TABLE "+item+" (n INTEGER)")
		create, insert := "CREATE TABLE "+visit+" (n INTEGER)", "INSERT INTO "+item+" VALUES (1)"
		wrong := script("shop", 2, create, insert, "INSERT INTO "+r.table("nowhere")+" VALUES (1)", insert)
		shop3 := script("shop", 3, insert)

		var rows string
		for range 2 { // the second start fails at the same place, and runs nothing twice
			ran, err := r.run(shop1, wrong, shop3)
			wantError(t, err, "SCHEMA_CHANGE_FAILED", `part "shop" version 2 (shop 2), statement 3 of 4 (INSERT INTO`)
			if !strings.Contains(strings.ToLower(err.Error()), "nowhere") && r.d.DatabaseType != base.DXDatabaseTypeOracle || errors.Unwrap(err) == nil {
				t.Errorf("the error of the database is not in %v", err)
			}
			if rows == "" && ran != "schema_migration, shop 1" || rows != "" && ran != "" {
				t.Errorf("ran %q", ran)
			}
			if r.together { // nothing of the change stays
				rows = "schema_migration SUCCEEDED, shop 1 SUCCEEDED"
				r.wantCount("item", 0)
			} else {
				rows = "schema_migration SUCCEEDED, shop 1 SUCCEEDED, shop 2 FAILED"
				r.wantCount("item", 1)
			}
			r.wantRows(rows)
			r.wantTable("visit", !r.together)
		}

		if !r.together { // the statements that ran may not change
			edited := script("shop", 2, create, "INSERT INTO "+item+" VALUES (2)", insert)
			_, err := r.run(shop1, edited, shop3)
			wantError(t, err, "SCHEMA_CHANGE_EDITED", "its first 2 statements ran")
			r.wantCount("item", 1)
		}

		// The statement that failed gets a corrected text.
		r.mustRun("shop 2, shop 3", shop1, script("shop", 2, create, insert, "INSERT INTO "+visit+" VALUES (1)", insert), shop3)
		r.wantCount("item", 3)
		r.wantCount("visit", 1)
		r.wantRows("schema_migration SUCCEEDED, shop 1 SUCCEEDED, shop 2 SUCCEEDED, shop 3 SUCCEEDED")
	})
}

// The last statement ran, and the program stopped before the row said so. A person looked, and ends the change.
func TestEngineAPersonEndsAChange(t *testing.T) {
	eachRunner(t, func(t *testing.T, r runner) {
		ctx, m := context.Background(), r.migrations()
		r.mustRun("schema_migration")
		create, insert := "CREATE TABLE "+r.table("item")+" (n INTEGER)", "INSERT INTO "+r.table("item")+" VALUES (1)"
		shop1 := script("shop", 1, create, insert)
		enginetest.Run(t, r.d, create, insert)
		begun := shop1.Change()
		begun.FileHash = shop1.progress(1)
		if err := m.Start(ctx, begun, "1.0"); err != nil {
			t.Fatal(err)
		}

		_, err := r.run(shop1)
		wantError(t, err, "SCHEMA_MIGRATION_UNFINISHED", "statement 2 of 2", "SchemaMigrations.Record")
		wantError(t, m.Finish(ctx, "shop", 1, true), "SCHEMA_MIGRATION_UNFINISHED", `part "shop" version 1`, "first 1 statements ran", "succeeded = false", "Record")
		r.wantRows("schema_migration SUCCEEDED, shop 1 STARTED")

		if err = m.Finish(ctx, "shop", 1, false); err != nil {
			t.Fatal(err)
		}
		if err = m.Record(ctx, shop1.Change(), "1.0"); err != nil {
			t.Fatal(err)
		}
		r.mustRun("", shop1)
		r.wantCount("item", 1)
		if d := CompareSchema([]SchemaChange{r.list.Change(), shop1.Change()}, r.wantRows("schema_migration SUCCEEDED, shop 1 SUCCEEDED")); !d.None() {
			t.Errorf("the difference is %+v", d)
		}
	})
}

// A check that waits for the commit makes the commit fail.
func TestEngineTheCommitFails(t *testing.T) {
	eachRunner(t, func(t *testing.T, r runner) {
		if r.d.DatabaseType != base.DXDatabaseTypePostgreSQL && r.d.DatabaseType != base.DXDatabaseTypeOracle {
			t.Skip("only PostgreSQL and Oracle have a check that waits for the commit")
		}
		r.mustRun("schema_migration")
		insert := "INSERT INTO " + r.table("item") + " VALUES (1)"
		_, err := r.run(script("shop", 1, "CREATE TABLE "+r.table("item")+" (n INTEGER UNIQUE DEFERRABLE INITIALLY DEFERRED)", insert, insert))
		if r.together {
			wantError(t, err, "SCHEMA_CHANGE_FAILED", "the commit of the change: ", "nobody knows if this is saved")
			r.wantRows("schema_migration SUCCEEDED")
			return
		}
		wantError(t, err, "SCHEMA_CHANGE_FAILED", "the commit of the row in general.schema_migration after statement 3 of 3 (INSERT INTO", "nobody knows if this is saved")
		r.wantRows("schema_migration SUCCEEDED, shop 1 STARTED")
		r.wantCount("item", 1)
	})
}

// The caller ends the call while a statement runs.
func TestEngineAStopInTheMiddleOfAStatement(t *testing.T) {
	stopInTheMiddle(t, func(t *testing.T, r runner, scripts []SchemaScript) error {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err := RunSchemaChanges(ctx, r.d.NameId, "1.0", scripts)
		return err
	})
}

// The database ends the connection of the runner while a statement runs, and the context goes on.
func TestEngineTheConnectionBreaksInAStatement(t *testing.T) {
	type session struct{ find, end string }
	sessions := map[base.DXDatabaseType]session{
		base.DXDatabaseTypePostgreSQL: {"SELECT pid FROM pg_stat_activity WHERE datname = current_database() AND query = 'SELECT pg_sleep(6)'", "SELECT pg_terminate_backend(%s)"},
		base.DXDatabaseTypeMariaDB:    {"SELECT id FROM information_schema.processlist WHERE info = 'DO SLEEP(6)'", "KILL %s"},
		base.DXDatabaseTypeSQLServer:  {"SELECT session_id FROM sys.dm_exec_requests WHERE wait_type = 'WAITFOR' AND database_id = DB_ID()", "KILL %s"},
		base.DXDatabaseTypeOracle:     {"SELECT sid || ',' || serial# FROM v$session WHERE event = 'PL/SQL lock timer'", "ALTER SYSTEM KILL SESSION '%s' IMMEDIATE"},
	}
	stopInTheMiddle(t, func(t *testing.T, r runner, scripts []SchemaScript) error {
		stopped := make(chan error, 1)
		go func() {
			_, err := RunSchemaChanges(context.Background(), r.d.NameId, "1.0", scripts)
			stopped <- err
		}()
		s := sessions[r.d.DatabaseType]
		var id string
		for err := r.d.Connection.Get(&id, s.find); err != nil; err = r.d.Connection.Get(&id, s.find) {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			select {
			case early := <-stopped:
				t.Fatalf("the runner ended before its connection was found: %v", early)
			case <-time.After(schemaTestPause / 5):
			}
		}
		_, killed := r.d.Connection.Exec(fmt.Sprintf(s.end, id))
		err := <-stopped
		if err == nil {
			t.Fatalf("the runner went on without its connection %s: %v", id, killed)
		}
		if !r.together && !strings.Contains(err.Error(), "nobody knows if this statement ran") {
			t.Errorf("the error does not say that the statement may have run: %v", err)
		}
		return err
	})
}

func stopInTheMiddle(t *testing.T, stop func(t *testing.T, r runner, scripts []SchemaScript) error) {
	t.Helper()
	eachRunner(t, func(t *testing.T, r runner) {
		item, visit := r.table("item"), r.table("visit")
		slow := map[base.DXDatabaseType]string{
			base.DXDatabaseTypePostgreSQL: "SELECT pg_sleep(6)",
			base.DXDatabaseTypeMariaDB:    "DO SLEEP(6)",
			base.DXDatabaseTypeSQLServer:  "WAITFOR DELAY '00:00:06'",
			base.DXDatabaseTypeOracle:     "BEGIN DBMS_SESSION.SLEEP(6); END;",
		}[r.d.DatabaseType]
		create, insert := "CREATE TABLE "+item+" (n INTEGER)", "INSERT INTO "+item+" VALUES (1)"
		r.mustRun("schema_migration")
		err := stop(t, r, []SchemaScript{r.list, script("shop", 1, create, insert, slow)})
		wantError(t, err, "SCHEMA_CHANGE_FAILED", "statement 3 of 3")

		// The connection ended, so the lock is free again at the latest when the statement ends in the database.
		corrected := script("shop", 1, create, insert, "CREATE TABLE "+visit+" (n INTEGER)")
		if r.together {
			r.mustRun("shop 1", corrected)
		} else {
			r.wantRows("schema_migration SUCCEEDED, shop 1 STARTED")
			_, err = r.run(corrected)
			wantError(t, err, "SCHEMA_MIGRATION_UNFINISHED", `part "shop" version 1`, "statement 3 of 3 (CREATE TABLE", "Finish")
			r.wantTable("visit", false)
			if err = r.migrations().Finish(context.Background(), "shop", 1, false); err != nil {
				t.Fatal(err)
			}
			r.mustRun("shop 1", corrected)
		}
		r.wantCount("item", 1)
		r.wantTable("visit", true)
		r.wantRows("schema_migration SUCCEEDED, shop 1 SUCCEEDED")
	})
}

// A stop between the table general.schema_migration and its first row.
func TestEngineTheListIsThereWithoutARow(t *testing.T) {
	eachRunner(t, func(t *testing.T, r runner) {
		made := 1 + slices.IndexFunc(r.list.Statements, func(s string) bool { return strings.HasPrefix(s, "CREATE TABLE ") })
		enginetest.Run(t, r.d, r.list.Statements[:made]...)
		r.mustRun("schema_migration")
		rows := r.wantRows("schema_migration SUCCEEDED")
		if rows[0].SchemaChange != r.list.Change() {
			t.Errorf("the row is %+v", rows[0])
		}
		// The other statements of the change ran too.
		if _, err := r.d.Connection.Exec(r.list.Statements[len(r.list.Statements)-1]); err == nil {
			t.Error("the check of the status was not there")
		}

		// A database that has a table already: write its change in the list, and it does not run.
		enginetest.Run(t, r.d, "CREATE TABLE "+r.table("item")+" (n INTEGER)")
		shop1 := script("shop", 1, "CREATE TABLE "+r.table("item")+" (n INTEGER)")
		if err := r.migrations().Record(context.Background(), shop1.Change(), "0.9"); err != nil {
			t.Fatal(err)
		}
		r.mustRun("shop 2", shop1, script("shop", 2, "INSERT INTO "+r.table("item")+" VALUES (1)"))
	})
}

func TestEngineAListThatAnotherProgramMade(t *testing.T) {
	eachRunner(t, func(t *testing.T, r runner) {
		enginetest.Run(t, r.d, r.list.Statements...)
		_, err := r.run()
		wantError(t, err, "SCHEMA_CHANGE_FAILED", "was there without a row for this change", "SchemaMigrations.Record")
	})
}

// Oracle makes a trigger with a wrong text and gives no error. It must count as one.
func TestEngineOracleTextWithErrors(t *testing.T) {
	eachRunner(t, func(t *testing.T, r runner) {
		if r.d.DatabaseType != base.DXDatabaseTypeOracle {
			t.Skip("only Oracle makes an object with a wrong text")
		}
		create := "CREATE TABLE " + r.table("item") + " (n INTEGER, m INTEGER)"
		trigger := func(column string) string {
			return "CREATE OR REPLACE TRIGGER " + r.table("item_m") + " BEFORE INSERT ON " + r.table("item") + " FOR EACH ROW\nBEGIN\n  :NEW." + column + " := 5;\nEND;"
		}
		// Only the object of the statement counts, not one that somebody else made.
		broken := func(name, text string) string {
			return "CREATE OR REPLACE PROCEDURE " + name + " IS\nBEGIN\n  " + text + ";\nEND;"
		}
		enginetest.Run(t, r.d, broken(r.table("broken"), "nowhere"))
		_, err := r.run(script("shop", 1, create, trigger("nowhere")))
		wantError(t, err, "SCHEMA_CHANGE_FAILED", "statement 2 of 2 (CREATE OR REPLACE TRIGGER", "its text has errors", "NOWHERE")
		r.wantRows("schema_migration SUCCEEDED, shop 1 FAILED")
		r.mustRun("shop 1", script("shop", 1, create, trigger("m")))
		enginetest.Run(t, r.d, "INSERT INTO "+r.table("item")+" (n) VALUES (1)")
		if m, _, err := enginesql.OnDatabase(r.d).Integer(context.Background(), "SELECT m AS n FROM "+r.table("item"), nil); err != nil || m != 5 {
			t.Errorf("the trigger wrote %d, %v", m, err)
		}

		// Without a schema in its name, the object is in the schema of the session.
		t.Cleanup(func() { enginetest.Run(t, r.d, "DROP PROCEDURE IF EXISTS schema_run_test") })
		_, err = r.run(script("shop", 2, broken("schema_run_test", "nowhere")))
		wantError(t, err, "SCHEMA_CHANGE_FAILED", "SCHEMA_RUN_TEST", "NOWHERE")
		r.mustRun("shop 2", script("shop", 2, broken("schema_run_test", "NULL")))
	})
}
