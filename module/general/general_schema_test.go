package general

// The engine tests run on real databases, as tools/test-activity-record.sh starts them. Without its variables they are
// skipped.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql/enginetest"
)

// The SQL files must have the tables that dxlib's models give for these columns.
func TestSchemaStatementsAreTheModels(t *testing.T) {
	property := []enginetest.Column{
		{Name: "id", Type: types.DataTypeBigSerial, Flags: "pk"},
		{Name: "uid", Type: enginetest.UID, Flags: "d nn u"},
		{Name: "nameid", Type: types.DataTypeString255, Flags: "nn u"},
		{Name: "type", Type: types.DataTypeString30, Flags: "nn"},
		{Name: "value", Type: types.DataTypeJSON, Flags: "nn"},
		{Name: "is_deleted", Type: enginetest.False, Flags: "d nn"},
		{Name: "created_at", Type: enginetest.Now, Flags: "d nn"},
		{Name: "created_by_user_id", Type: types.DataTypeString255},
		{Name: "created_by_user_nameid", Type: types.DataTypeString255},
		{Name: "last_modified_at", Type: enginetest.Now, Flags: "d nn"},
		{Name: "last_modified_by_user_id", Type: types.DataTypeString255},
		{Name: "last_modified_by_user_nameid", Type: types.DataTypeString255},
	}
	migration := []enginetest.Column{
		{Name: "id", Type: types.DataTypeBigSerial, Flags: "pk"},
		{Name: "uid", Type: enginetest.UID, Flags: "d nn u"},
		{Name: "part_nameid", Type: types.DataTypeString100, Flags: "nn"},
		{Name: "version", Type: types.DataTypeInt64, Flags: "nn"},
		{Name: "name", Type: types.DataTypeString255, Flags: "nn"},
		{Name: "file_hash", Type: types.DataTypeString100, Flags: "nn"},
		{Name: "app_version", Type: types.DataTypeString50, Flags: "nn"},
		{Name: "status", Type: types.DataTypeString20, Flags: "nn"},
		{Name: "start_time", Type: types.DataTypeISO8601, Flags: "nn"},
		{Name: "end_time", Type: types.DataTypeISO8601},
	}
	for _, e := range enginetest.Engines {
		t.Run(e.Name, func(t *testing.T) {
			schema := enginetest.SchemaStatement(e.Type, "general")
			statements, err := SchemaStatements(e.Type, SchemaSetProperty)
			if err != nil {
				t.Fatal(err)
			}
			enginetest.CheckStatements(t, e.Type, statements, []enginetest.Model{enginetest.Table("general.property", property)}, schema...)
			if statements, err = SchemaStatements(e.Type, SchemaSetSchemaMigration); err != nil {
				t.Fatal(err)
			}
			table := enginetest.Table(tableSchemaMigration, migration)
			enginetest.CheckStatements(t, e.Type, statements, []enginetest.Model{table, enginetest.Index(table, "schema_migration_part_version_uidx", true, "part_nameid", "version")},
				append(schema, enginetest.CheckStatement(e.Type, tableSchemaMigration, "status", "STARTED", "SUCCEEDED", "FAILED"))...)
		})
	}
	if _, err := SchemaStatements(base.DXDatabaseTypePostgreSQL, "template"); err == nil || !strings.Contains(err.Error(), "SCHEMA_SET_UNKNOWN") {
		t.Errorf("an unknown set gives the error %v", err)
	}
}

func change(part string, version int64, text string) SchemaChange {
	return SchemaChange{PartNameId: part, Version: version, Name: fmt.Sprintf("%s %d", part, version), FileHash: SchemaFileHash([]byte(text))}
}

func describe(changes []SchemaChange) string {
	var s []string
	for _, c := range changes {
		s = append(s, c.Name)
	}
	return strings.Join(s, ", ")
}

func describeRows(rows []SchemaMigration) string {
	var s []string
	for _, m := range rows {
		s = append(s, m.Name+" "+string(m.Status))
	}
	return strings.Join(s, ", ")
}

func TestCompareSchema(t *testing.T) {
	wanted := []SchemaChange{change("shop", 2, "b"), change("shop", 1, "a"), change("general", 1, "g"), change("audit_log", 1, "new text"), change("shop", 3, "c")}
	have := []SchemaMigration{
		{SchemaChange: change("general", 1, "g"), Status: SchemaMigrationSucceeded},
		{SchemaChange: change("audit_log", 1, "old text"), Status: SchemaMigrationSucceeded},
		{SchemaChange: change("shop", 3, "other"), Status: SchemaMigrationFailed},
		{SchemaChange: change("shop", 9, "z"), Status: SchemaMigrationStarted},
	}
	d := CompareSchema(wanted, have)
	if d.None() || describe(d.Missing) != "shop 1, shop 2" || describe(d.Edited) != "audit_log 1" ||
		describeRows(d.Unfinished) != "shop 3 FAILED, shop 9 STARTED" || describeRows(d.Unknown) != "shop 9 STARTED" {
		t.Errorf("the difference is %+v", d)
	}
	if d = CompareSchema(wanted[2:3], have[:1]); !d.None() {
		t.Errorf("the same changes give %+v", d)
	}
	if v := SchemaVersions(append(have, SchemaMigration{SchemaChange: change("general", 4, ""), Status: SchemaMigrationSucceeded})); len(v) != 2 || v["general"] != 4 || v["audit_log"] != 1 {
		t.Errorf("the versions are %v", v)
	}
}

func TestSchemaChangeIsChecked(t *testing.T) {
	for want, c := range map[string]SchemaChange{
		"Version is 0":          change("shop", 0, ""),
		"PartNameId has 0":      change("", 1, ""),
		"PartNameId has 102":    change(strings.Repeat("é", 51), 1, ""),
		"FileHash has 0 bytes,": {PartNameId: "shop", Version: 1, Name: "x"},
	} {
		if err := (SchemaMigrations{}).Start(context.Background(), c, "1.0"); err == nil || !strings.HasPrefix(err.Error(), "SCHEMA_CHANGE_NOT_VALID") || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
}

func makeTables(t *testing.T, d *databases.DXDatabase, set SchemaSet) []string {
	t.Helper()
	statements, err := SchemaStatements(d.DatabaseType, set)
	if err != nil {
		t.Fatal(err)
	}
	enginetest.Run(t, d, statements...)
	return statements
}

func TestEngineSchemaMigration(t *testing.T) {
	ctx := context.Background()
	enginetest.Each(t, []string{"GENERAL"}, func(t *testing.T, d *databases.DXDatabase) {
		// The change that makes the list cannot write that it starts. It records itself at its end.
		statements := makeTables(t, d, SchemaSetSchemaMigration)
		m, err := SchemaMigrationsOf(d.NameId)
		if err != nil {
			t.Fatal(err)
		}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		fails := func(err error, want string) {
			t.Helper()
			if err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("got %v, want %s", err, want)
			}
		}
		before := time.Now().Add(-time.Second)
		self := change("general", 1, strings.Join(statements, ";\n"))
		must(m.Record(ctx, self, "1.0"))
		fails(m.Record(ctx, self, "1.0"), "SCHEMA_MIGRATION_ALREADY_RUN")
		fails(m.Start(ctx, self, "1.0"), "SCHEMA_MIGRATION_ALREADY_RUN")

		one, two := change("shop", 1, "a"), change("shop", 2, "b")
		must(m.Start(ctx, one, "1.0"))
		fails(m.Start(ctx, one, "1.0"), "SCHEMA_MIGRATION_UNFINISHED")
		must(m.Finish(ctx, "shop", 1, true))
		fails(m.Finish(ctx, "shop", 1, false), "SCHEMA_MIGRATION_NOT_STARTED")
		fails(m.Finish(ctx, "shop", 2, true), "SCHEMA_MIGRATION_NOT_STARTED")
		must(m.Start(ctx, two, "1.0"))
		must(m.Finish(ctx, "shop", 2, false))

		have, err := m.List(ctx)
		must(err)
		if got := describeRows(have); got != "general 1 SUCCEEDED, shop 1 SUCCEEDED, shop 2 FAILED" {
			t.Errorf("the list is %s", got)
		}
		d1 := CompareSchema([]SchemaChange{self, one, two}, have)
		if describeRows(d1.Unfinished) != "shop 2 FAILED" || len(d1.Missing)+len(d1.Edited)+len(d1.Unknown) != 0 {
			t.Errorf("the difference is %+v", d1)
		}

		// The failed change runs again, with a corrected text, in the same row.
		uid := have[2].UID
		two = change("shop", 2, "b corrected")
		must(m.Start(ctx, two, "1.1"))
		if have, err = m.List(ctx); err != nil || len(have) != 3 || have[2].Status != SchemaMigrationStarted || !have[2].EndTime.IsZero() {
			t.Errorf("after the second start: %+v, %v", have, err)
		}
		must(m.Finish(ctx, "shop", 2, true))
		have, err = m.List(ctx)
		must(err)
		last := have[2]
		if last.UID != uid || uid == "" || last.AppVersion != "1.1" || last.FileHash != two.FileHash ||
			last.StartTime.Before(before) || last.EndTime.Before(last.StartTime) || last.EndTime.After(time.Now().Add(time.Second)) {
			t.Errorf("the row is %+v, and its uid was %s", last, uid)
		}
		if d2 := CompareSchema([]SchemaChange{self, one, two}, have); !d2.None() {
			t.Errorf("the difference is %+v", d2)
		}
		// Another text for a change that ran, and an app that does not know a change.
		if d3 := CompareSchema([]SchemaChange{self, change("shop", 1, "edited")}, have); describe(d3.Edited) != "shop 1" || describeRows(d3.Unknown) != "shop 2 SUCCEEDED" {
			t.Errorf("the difference is %+v", d3)
		}

		// In a transaction the row goes away with the change.
		dtx, err := d.TransactionBegin(ctx, databases.LevelReadCommitted)
		must(err)
		must(SchemaMigrationsIn(dtx).Record(ctx, change("shop", 3, "c"), "1.1"))
		must(dtx.Rollback())
		if have, err = m.List(ctx); err != nil || len(have) != 3 {
			t.Errorf("after the rollback: %s, %v", describeRows(have), err)
		}
	})
}

// general.property works with DxmGeneral.Property as it is.
func TestEngineProperty(t *testing.T) {
	ctx := context.Background()
	enginetest.Each(t, []string{"GENERAL"}, func(t *testing.T, d *databases.DXDatabase) {
		makeTables(t, d, SchemaSetProperty)
		var g DxmGeneral
		g.Init(d.NameId)
		for _, v := range []string{"first", "second é"} {
			if err := g.Property.SetAsString(ctx, &log.Log, "shop.name", v); err != nil {
				t.Fatal(err)
			}
			if got, err := g.Property.GetAsString(ctx, &log.Log, "shop.name"); err != nil || got != v {
				t.Errorf("got %q, %v, want %q", got, err, v)
			}
		}
		if err := g.Property.SetAsInt64(ctx, &log.Log, "shop.size", 1<<60); err != nil {
			t.Fatal(err)
		}
		if got, err := g.Property.GetAsInt64(ctx, &log.Log, "shop.size"); err != nil || got != 1<<60 {
			t.Errorf("got %d, %v", got, err)
		}
	})
}

func TestSchemaSetsAreInTheFiles(t *testing.T) {
	entries, err := schemaFiles.ReadDir("sql")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 8 || !slices.Contains(names, "oracle_schema_migration.sql") {
		t.Errorf("the files are %v", names)
	}
}
