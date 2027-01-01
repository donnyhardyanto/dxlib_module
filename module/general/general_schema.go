package general

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"sort"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

//go:embed sql/*.sql
var schemaFiles embed.FS

// SchemaSet is a group of tables of the schema general.
type SchemaSet string

const (
	// SchemaSetProperty has general.property, the table of DxmGeneral.Property.
	SchemaSetProperty SchemaSet = "property"
	// SchemaSetSchemaMigration has general.schema_migration, the list of the schema changes that ran.
	SchemaSetSchemaMigration SchemaSet = "schema_migration"
)

// SchemaStatements gives the SQL statements that make the tables of a set, in the order to run them. Run each one by
// itself, without parameters: SQL Server and Oracle take one statement at a time.
//
// The text of a set never changes after a release. The statements make the schema general on PostgreSQL and SQL Server.
// On Oracle a schema is a user, so make the user GENERAL first. MariaDB has no schemas, and "general." is a part of the
// table name there. The statements fail when a table exists.
func SchemaStatements(databaseType base.DXDatabaseType, set SchemaSet) ([]string, error) {
	if set != SchemaSetProperty && set != SchemaSetSchemaMigration {
		return nil, fmt.Errorf("SCHEMA_SET_UNKNOWN: %q is not a set of general; use %s or %s", set, SchemaSetProperty, SchemaSetSchemaMigration)
	}
	return enginesql.SchemaFile(schemaFiles, databaseType, string(set))
}

// SchemaMigrationStatus says how far a schema change is.
type SchemaMigrationStatus string

const (
	SchemaMigrationStarted   SchemaMigrationStatus = "STARTED"
	SchemaMigrationSucceeded SchemaMigrationStatus = "SUCCEEDED"
	SchemaMigrationFailed    SchemaMigrationStatus = "FAILED"
)

// SchemaChange is one change of the tables that an app brings.
type SchemaChange struct {
	// PartNameId is the part of the database that changes, mostly the schema, such as "user_management".
	PartNameId string
	// Version is 1 or more. It is unique in the part.
	Version int64
	// Name says what the change does.
	Name string
	// FileHash is the checksum of the text of the change, as SchemaFileHash gives it.
	FileHash string
}

// SchemaMigration is a row of general.schema_migration. While a change of RunSchemaChanges is not finished, FileHash has
// the number of the statements that ran, a ":", and their checksum.
type SchemaMigration struct {
	SchemaChange
	UID        string
	AppVersion string // the version of the app that brought the change
	Status     SchemaMigrationStatus
	StartTime  time.Time
	EndTime    time.Time // zero while the change runs
}

// SchemaFileHash gives the SHA-256 checksum of the text of a change as hexadecimal text.
func SchemaFileHash(text []byte) string {
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}

// SchemaMigrations writes and reads general.schema_migration. It only keeps the list. RunSchemaChanges runs the changes
// and keeps the list with it. A program that runs its changes itself makes sure that one of it runs at a time.
type SchemaMigrations struct{ q enginesql.Queries }

// SchemaMigrationsOf works outside a transaction. Use it on MariaDB and Oracle, where a change of a table commits by
// itself, so a transaction cannot take it back.
func SchemaMigrationsOf(databaseNameId string) (SchemaMigrations, error) {
	d, err := enginesql.Database(databaseNameId)
	if err != nil {
		return SchemaMigrations{}, err
	}
	return SchemaMigrations{enginesql.OnDatabase(d)}, nil
}

// SchemaMigrationsIn works in the transaction. On PostgreSQL and SQL Server the change and its row are then saved
// together or not at all.
func SchemaMigrationsIn(dtx *databases.DXDatabaseTx) SchemaMigrations {
	return SchemaMigrations{enginesql.InTransaction(dtx)}
}

const tableSchemaMigration = "general.schema_migration"

func (c SchemaChange) check(appVersion string) error {
	if c.Version < 1 {
		return fmt.Errorf("SCHEMA_CHANGE_NOT_VALID: part %q: Version is %d, and it must be 1 or more", c.PartNameId, c.Version)
	}
	for _, v := range []struct {
		name, value string
		most        int
	}{{"PartNameId", c.PartNameId, 100}, {"Name", c.Name, 255}, {"FileHash", c.FileHash, 100}, {"appVersion", appVersion, 50}} {
		if v.value == "" || len(v.value) > v.most {
			return fmt.Errorf("SCHEMA_CHANGE_NOT_VALID: part %q version %d: %s has %d bytes, and it must have 1 to %d", c.PartNameId, c.Version, v.name, len(v.value), v.most)
		}
	}
	return nil
}

// Start writes that a change starts. A change that failed before starts again in the same row, with the new Name,
// FileHash and appVersion. A change that succeeded, or that started and did not end, gives an error. When an installer
// stopped halfway, look at the database, and then end the change with Finish.
func (m SchemaMigrations) Start(ctx context.Context, c SchemaChange, appVersion string) error {
	return m.write(ctx, c, appVersion, SchemaMigrationStarted)
}

// Record writes in one step that a change succeeded. It is for a change that runs in the same transaction, and for the
// change that makes general.schema_migration itself, which has no row before it ran.
func (m SchemaMigrations) Record(ctx context.Context, c SchemaChange, appVersion string) error {
	return m.write(ctx, c, appVersion, SchemaMigrationSucceeded)
}

func (m SchemaMigrations) write(ctx context.Context, c SchemaChange, appVersion string, status SchemaMigrationStatus) error {
	if err := c.check(appVersion); err != nil {
		return err
	}
	now := m.q.Time(time.Now())
	args := utils.JSON{"part": c.PartNameId, "change_version": c.Version, "change_name": c.Name, "hash": c.FileHash, "app_version": appVersion, "new_status": string(status), "start_time": now}
	end := "NULL"
	if status == SchemaMigrationSucceeded {
		end, args["end_time"] = ":end_time", now
	}
	have, err := m.one(ctx, c.PartNameId, c.Version)
	if err != nil {
		return failed(c, "read", err)
	}
	column, table := m.q.Column, m.q.Table(tableSchemaMigration)
	if have == nil {
		_, err = m.q.Exec(ctx, "INSERT INTO "+table+" ("+m.q.Columns([]string{"part_nameid", "version", "name", "file_hash", "app_version", "status", "start_time", "end_time"})+
			") VALUES (:part, :change_version, :change_name, :hash, :app_version, :new_status, :start_time, "+end+")", args)
		return failed(c, "insert", err)
	}
	if have.Status != SchemaMigrationFailed {
		return refused(c, have.Status)
	}
	args["old_status"] = string(SchemaMigrationFailed)
	changed, err := m.q.Exec(ctx, "UPDATE "+table+" SET "+column("name")+" = :change_name, "+column("file_hash")+" = :hash, "+column("app_version")+" = :app_version, "+
		column("status")+" = :new_status, "+column("start_time")+" = :start_time, "+column("end_time")+" = "+end+
		" WHERE "+column("part_nameid")+" = :part AND "+column("version")+" = :change_version AND "+column("status")+" = :old_status", args)
	if err == nil && changed != 1 {
		return refused(c, "changed by another installer")
	}
	return failed(c, "update", err)
}

func refused(c SchemaChange, status SchemaMigrationStatus) error {
	code := "SCHEMA_MIGRATION_ALREADY_RUN"
	if status != SchemaMigrationSucceeded {
		code = "SCHEMA_MIGRATION_UNFINISHED"
	}
	return fmt.Errorf("%s: part %q version %d (%s) has the status %s", code, c.PartNameId, c.Version, c.Name, status)
}

func failed(c SchemaChange, step string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("SCHEMA_MIGRATION_NOT_WRITTEN: part %q version %d (%s), %s: %w", c.PartNameId, c.Version, c.Name, step, err)
}

// Finish writes the result of a change that Start began.
//
// For a change that RunSchemaChanges did not end, give succeeded = false. The next RunSchemaChanges then goes on with the
// statement after those that ran. When all statements of the change ran, call Record after Finish instead. Finish refuses
// succeeded = true for such a change (SCHEMA_MIGRATION_UNFINISHED), because its row does not have the checksum of the
// whole change yet.
func (m SchemaMigrations) Finish(ctx context.Context, partNameId string, version int64, succeeded bool) error {
	c := SchemaChange{PartNameId: partNameId, Version: version}
	status := SchemaMigrationFailed
	if succeeded {
		status = SchemaMigrationSucceeded
		have, err := m.one(ctx, partNameId, version)
		if err != nil {
			return failed(c, "read", err)
		}
		if have != nil && have.Status == SchemaMigrationStarted {
			if n, ok := progressOf(have.FileHash); ok {
				return fmt.Errorf("SCHEMA_MIGRATION_UNFINISHED: part %q version %d (%s): RunSchemaChanges began this change, and its row says that the first %d statements ran. "+
					"Call Finish with succeeded = false. Then start RunSchemaChanges again, and it goes on with the next statement; or, when all statements of the change ran, call Record for it", partNameId, version, have.Name, n)
			}
		}
	}
	return m.updateStarted(ctx, c, m.q.Column("status")+" = :new_status, "+m.q.Column("end_time")+" = :end_time",
		utils.JSON{"new_status": string(status), "end_time": m.q.Time(time.Now())})
}

// updateStarted changes the row of a change that started and did not end.
func (m SchemaMigrations) updateStarted(ctx context.Context, c SchemaChange, set string, args utils.JSON) error {
	args["part"], args["change_version"], args["old_status"] = c.PartNameId, c.Version, string(SchemaMigrationStarted)
	column := m.q.Column
	changed, err := m.q.Exec(ctx, "UPDATE "+m.q.Table(tableSchemaMigration)+" SET "+set+" WHERE "+
		column("part_nameid")+" = :part AND "+column("version")+" = :change_version AND "+column("status")+" = :old_status", args)
	if err != nil {
		return failed(c, "update", err)
	}
	if changed != 1 {
		return fmt.Errorf("SCHEMA_MIGRATION_NOT_STARTED: part %q version %d has no row with the status %s", c.PartNameId, c.Version, SchemaMigrationStarted)
	}
	return nil
}

// List gives all rows, in the order of the part and the version.
func (m SchemaMigrations) List(ctx context.Context) ([]SchemaMigration, error) {
	return m.read(ctx, "", utils.JSON{})
}

func (m SchemaMigrations) one(ctx context.Context, part string, version int64) (*SchemaMigration, error) {
	rows, err := m.read(ctx, " WHERE "+m.q.Column("part_nameid")+" = :part AND "+m.q.Column("version")+" = :change_version", utils.JSON{"part": part, "change_version": version})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func (m SchemaMigrations) read(ctx context.Context, where string, args utils.JSON) ([]SchemaMigration, error) {
	column := m.q.Column
	rows, err := m.q.Rows(ctx, "SELECT "+m.q.Columns([]string{"uid", "part_nameid", "version", "name", "file_hash", "app_version", "status", "start_time", "end_time"})+
		" FROM "+m.q.Table(tableSchemaMigration)+where+" ORDER BY "+column("part_nameid")+", "+column("version"), args)
	if err != nil {
		return nil, err
	}
	migrations := make([]SchemaMigration, 0, len(rows))
	for _, row := range rows {
		text := func(name string) string {
			if b, ok := row[name].([]byte); ok {
				return string(b)
			}
			s, _ := row[name].(string)
			return s
		}
		r := SchemaMigration{SchemaChange: SchemaChange{PartNameId: text("part_nameid"), Name: text("name"), FileHash: text("file_hash")},
			UID: text("uid"), AppVersion: text("app_version"), Status: SchemaMigrationStatus(text("status"))}
		if r.Version, err = enginesql.ParseInteger(row["version"]); err == nil {
			r.StartTime, err = enginesql.ParseTime(row["start_time"])
		}
		if err == nil && row["end_time"] != nil {
			r.EndTime, err = enginesql.ParseTime(row["end_time"])
		}
		if err != nil {
			return nil, fmt.Errorf("SCHEMA_MIGRATION_NOT_READ: part %q version %v: %w", r.PartNameId, row["version"], err)
		}
		migrations = append(migrations, r)
	}
	return migrations, nil
}

// SchemaVersions gives the version of each part: the highest one that succeeded.
func SchemaVersions(have []SchemaMigration) map[string]int64 {
	versions := map[string]int64{}
	for _, m := range have {
		if m.Status == SchemaMigrationSucceeded {
			versions[m.PartNameId] = max(versions[m.PartNameId], m.Version)
		}
	}
	return versions
}

// SchemaDifference is what CompareSchema finds. All lists are empty when the database is as the app wants it.
type SchemaDifference struct {
	// Missing are the changes of the app that never ran here, in the order of the part and the version.
	Missing []SchemaChange
	// Edited are the changes that succeeded here with another text than the app has now.
	Edited []SchemaChange
	// Unfinished are the rows of changes that started and did not end, or that failed.
	Unfinished []SchemaMigration
	// Unknown are the rows of changes that the app does not have, such as those of a newer version of the app.
	Unknown []SchemaMigration
}

// None says that there is no difference.
func (d SchemaDifference) None() bool {
	return len(d.Missing)+len(d.Edited)+len(d.Unfinished)+len(d.Unknown) == 0
}

// CompareSchema compares the changes of the app with the rows that List gives.
func CompareSchema(wanted []SchemaChange, have []SchemaMigration) SchemaDifference {
	type key struct {
		part    string
		version int64
	}
	var d SchemaDifference
	rows := map[key]SchemaMigration{}
	for _, m := range have {
		rows[key{m.PartNameId, m.Version}] = m
	}
	known := map[key]bool{}
	for _, c := range wanted {
		k := key{c.PartNameId, c.Version}
		known[k] = true
		m, ran := rows[k]
		switch {
		case !ran:
			d.Missing = append(d.Missing, c)
		case m.Status == SchemaMigrationSucceeded && m.FileHash != c.FileHash:
			d.Edited = append(d.Edited, c)
		}
	}
	for _, m := range have {
		if m.Status != SchemaMigrationSucceeded {
			d.Unfinished = append(d.Unfinished, m)
		}
		if !known[key{m.PartNameId, m.Version}] {
			d.Unknown = append(d.Unknown, m)
		}
	}
	sort.SliceStable(d.Missing, func(i, j int) bool {
		a, b := d.Missing[i], d.Missing[j]
		return a.PartNameId < b.PartNameId || a.PartNameId == b.PartNameId && a.Version < b.Version
	})
	return d
}
