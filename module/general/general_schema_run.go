package general

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

// SchemaScript is a change of the tables with the SQL statements that make it.
type SchemaScript struct {
	// PartNameId, Version and Name are those of SchemaChange.
	PartNameId string
	Version    int64
	Name       string
	// Statements run in this order, each one by itself, as it is and without parameters. They have no statement such as
	// COMMIT that ends a transaction. SchemaFileStatements gives them for the text of a file.
	Statements []string
}

// Change gives the change without its statements. Its FileHash is the checksum of all statements.
func (s SchemaScript) Change() SchemaChange {
	return SchemaChange{PartNameId: s.PartNameId, Version: s.Version, Name: s.Name, FileHash: s.hash(len(s.Statements))}
}

// hash gives the checksum of the first n statements.
func (s SchemaScript) hash(n int) string {
	return SchemaFileHash([]byte(strings.Join(s.Statements[:n], ";\n")))
}

// progress is the FileHash of a row while only the first n statements ran.
func (s SchemaScript) progress(n int) string { return strconv.Itoa(n) + ":" + s.hash(n) }

// SchemaFileStatements splits the text of a SQL file: each statement ends with ";" at the end of a line. A statement
// with such a ";" inside, for example the body of a function, does not fit: put it in SchemaScript.Statements yourself.
func SchemaFileStatements(text []byte) []string { return enginesql.Statements(string(text)) }

// SchemaMigrationScript gives the change that makes general.schema_migration: version 1 of the part "general". It is the
// first one in each list for RunSchemaChanges.
func SchemaMigrationScript(databaseType base.DXDatabaseType) (SchemaScript, error) {
	statements, err := SchemaStatements(databaseType, SchemaSetSchemaMigration)
	return SchemaScript{PartNameId: "general", Version: 1, Name: "schema_migration", Statements: statements}, err
}

// RunSchemaChanges runs the changes that did not run yet on the database, in the order of the list, and writes each one
// in general.schema_migration. It gives the changes that this call ran, also when it stops with an error. It makes no
// backup: make one before the call.
//
// The list has all changes of the app, also those that ran before. It starts with SchemaMigrationScript, and the
// versions of a part go up. The order of the parts is free, so a part can come after the part that it needs.
//
// One runner works on a database at a time. Another one waits until ctx ends, and then finds nothing to do.
//
// Nothing runs when a change of the list was edited after it ran (SCHEMA_CHANGE_EDITED), or when a change is new and a
// higher version of its part ran before (SCHEMA_CHANGE_OUT_OF_ORDER). At the first change that fails, the call stops
// with SCHEMA_CHANGE_FAILED and the error of the database. The next call goes on from there:
//
//   - PostgreSQL and SQL Server save a change and its row together or not at all. The change runs again from its start.
//   - MariaDB and Oracle save each change of a table at once. The row says which statements ran, so the next call goes on
//     with the statement that failed. That statement and those after it may have a corrected text. When the program
//     stopped in the middle of a statement, nobody knows if the statement ran. The next call then stops with
//     SCHEMA_MIGRATION_UNFINISHED, and says which statement it is and what to do.
func RunSchemaChanges(ctx context.Context, databaseNameId, appVersion string, scripts []SchemaScript) (ran []SchemaChange, err error) {
	d, err := enginesql.Database(databaseNameId)
	if err != nil {
		return nil, err
	}
	if err = checkScripts(base.StringToDXDatabaseType(d.Connection.DriverName()), appVersion, scripts); err != nil {
		return nil, err
	}
	session, err := enginesql.LockSchema(ctx, d)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	var runs []*schemaRun
	if err = session.Transaction(ctx, func(dtx *databases.DXDatabaseTx) (err error) {
		runs, err = planSchema(ctx, SchemaMigrationsIn(dtx), scripts)
		return err
	}); err != nil {
		return nil, err
	}
	for i, r := range runs {
		log.Log.Infof("Schema change %d of %d on database %q: part %q version %d (%s), from statement %d of %d",
			i+1, len(runs), databaseNameId, r.change.PartNameId, r.change.Version, r.change.Name, r.done+1, len(r.script.Statements))
		if err = r.run(ctx, session, appVersion); err != nil {
			return ran, err
		}
		ran = append(ran, r.change)
	}
	log.Log.Infof("Schema changes on database %q: %d ran now, %d ran before", databaseNameId, len(ran), len(scripts)-len(ran))
	return ran, nil
}

func checkScripts(databaseType base.DXDatabaseType, appVersion string, scripts []SchemaScript) error {
	first, err := SchemaMigrationScript(databaseType)
	if err != nil {
		return err
	}
	if len(scripts) == 0 || scripts[0].Change() != first.Change() {
		return fmt.Errorf("SCHEMA_CHANGE_NOT_VALID: the first change must be the one that SchemaMigrationScript gives, part %q version %d", first.PartNameId, first.Version)
	}
	versions := map[string]int64{}
	for _, s := range scripts {
		if err = s.Change().check(appVersion); err != nil {
			return err
		}
		if len(s.Statements) == 0 {
			return fmt.Errorf("SCHEMA_CHANGE_NOT_VALID: part %q version %d has no statement", s.PartNameId, s.Version)
		}
		for i, statement := range s.Statements {
			if strings.TrimSpace(statement) == "" {
				return fmt.Errorf("SCHEMA_CHANGE_NOT_VALID: part %q version %d: statement %d is empty", s.PartNameId, s.Version, i+1)
			}
		}
		if s.Version <= versions[s.PartNameId] {
			return fmt.Errorf("SCHEMA_CHANGE_NOT_VALID: part %q: version %d comes after version %d in the list, and the versions of a part must go up", s.PartNameId, s.Version, versions[s.PartNameId])
		}
		versions[s.PartNameId] = s.Version
	}
	return nil
}

// schemaRun is a change that has to run, or to go on.
type schemaRun struct {
	script SchemaScript
	change SchemaChange
	// done is the number of the statements that ran before.
	done int
	// begin is the number of the statements that ran when the row is written. It is more than done only for the change
	// that makes the list. It is -1 when the row says already that the change runs.
	begin int
	// noRow says that the list was there without a row for the change that makes it.
	noRow bool

	// at is the index of the statement that runs, or their number after the last one.
	at int
	// unknown says that the statement at may have run, and that the row does not say so.
	unknown bool
}

// planSchema gives the changes that have to run, or all reasons why nothing may run.
func planSchema(ctx context.Context, m SchemaMigrations, scripts []SchemaScript) ([]*schemaRun, error) {
	hasList, err := m.q.TableExists(ctx, tableSchemaMigration)
	if err != nil {
		return nil, fmt.Errorf("SCHEMA_MIGRATION_NOT_READ: cannot look for the table %s: %w", tableSchemaMigration, err)
	}
	type key struct {
		part    string
		version int64
	}
	rows := map[key]*SchemaMigration{}
	if hasList {
		have, err := m.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("SCHEMA_MIGRATION_NOT_READ: cannot read %s: %w", tableSchemaMigration, err)
		}
		for i := range have {
			rows[key{have[i].PartNameId, have[i].Version}] = &have[i]
		}
	}
	highest := map[string]int64{} // of the changes of the list that have a row
	for _, s := range scripts {
		if rows[key{s.PartNameId, s.Version}] != nil {
			highest[s.PartNameId] = s.Version
		}
	}
	var runs []*schemaRun
	var refusals []error
	for i, s := range scripts {
		r := &schemaRun{script: s, change: s.Change()}
		row := rows[key{s.PartNameId, s.Version}]
		switch {
		case row != nil:
			if row.Status == SchemaMigrationSucceeded && row.FileHash == r.change.FileHash {
				continue
			}
			if r.done, err = resume(r.script, r.change, *row); err != nil {
				refusals = append(refusals, err)
				continue
			}
			r.begin = r.done
			if row.Status == SchemaMigrationStarted {
				r.begin = -1
			}
		case i == 0: // the list itself
			r.begin = 1 + slices.IndexFunc(s.Statements, func(s string) bool { return strings.HasPrefix(s, "CREATE TABLE ") })
			if hasList { // the runner stopped between the table and its first row
				r.done, r.noRow = r.begin, true
			}
		case s.Version < highest[s.PartNameId]:
			refusals = append(refusals, fmt.Errorf("SCHEMA_CHANGE_OUT_OF_ORDER: part %q version %d (%s) never ran here, and version %d ran already; give the new change a version above it", s.PartNameId, s.Version, s.Name, highest[s.PartNameId]))
			continue
		}
		runs = append(runs, r)
	}
	return runs, errors.Join(refusals...)
}

// resume gives the number of the statements that ran, for a row that does not say that this change succeeded.
func resume(s SchemaScript, c SchemaChange, row SchemaMigration) (int, error) {
	at := fmt.Sprintf("part %q version %d (%s)", c.PartNameId, c.Version, c.Name)
	if row.Status == SchemaMigrationSucceeded {
		return 0, fmt.Errorf("SCHEMA_CHANGE_EDITED: %s was edited after it ran: app version %s ran it at %s with the checksum %s, and its text has the checksum %s now; "+
			"put the old text back, and make a new change with the next version", at, row.AppVersion, row.EndTime.Format(time.RFC3339), row.FileHash, c.FileHash)
	}
	number, _, ours := strings.Cut(row.FileHash, ":")
	done, err := strconv.Atoi(number)
	if !ours || err != nil || done < 0 {
		return 0, fmt.Errorf("SCHEMA_MIGRATION_UNFINISHED: %s has the status %s, and another program than RunSchemaChanges wrote that; end the change with that program", at, row.Status)
	}
	n := len(s.Statements)
	if done > n || s.progress(done) != row.FileHash {
		return 0, fmt.Errorf("SCHEMA_CHANGE_EDITED: %s was edited after a part of it ran: its first %d statements ran at %s and are saved, and their text is another one now; "+
			"put the old text of these statements back; only the statements after them may change", at, done, row.StartTime.Format(time.RFC3339))
	}
	if row.Status == SchemaMigrationStarted && done < n {
		return 0, fmt.Errorf("SCHEMA_MIGRATION_UNFINISHED: %s stopped at %s, and nobody knows if that statement ran. The statements before it ran. Look in the database. "+
			"When the statement ran, take it back by hand, or change its text so that it can run again. Then call SchemaMigrations.Finish for this change with succeeded = false, and start again: "+
			"the runner goes on with this statement", at, s.statement(done))
	}
	return done, nil
}

// statement names the statement with this index in an error. It gives the first words only, because a text can have a
// password in it.
func (s SchemaScript) statement(i int) string {
	var words []string
	for _, line := range strings.Split(s.Statements[i], "\n") {
		if line = strings.TrimSpace(line); !strings.HasPrefix(line, "--") {
			words = append(words, strings.Fields(line)...)
		}
	}
	text := strings.Join(words[:min(len(words), 5)], " ")
	if end := strings.IndexAny(text, "('"); end >= 0 {
		text = strings.TrimSpace(text[:end])
	}
	return fmt.Sprintf("statement %d of %d (%s ...)", i+1, len(s.Statements), text)
}

// run runs the change. Each step is a transaction of its own on an engine that saves a change of a table at once. On
// the others all steps are one transaction.
func (r *schemaRun) run(ctx context.Context, session *enginesql.Session, appVersion string) error {
	n := len(r.script.Statements)
	r.at = r.done
	var steps []func(dtx *databases.DXDatabaseTx) error
	for i := r.done; i <= n; i++ {
		if i == r.begin {
			steps = append(steps, func(dtx *databases.DXDatabaseTx) error {
				c := r.change
				c.FileHash = r.script.progress(i)
				return SchemaMigrationsIn(dtx).Start(ctx, c, appVersion)
			})
		}
		if i < n {
			steps = append(steps, func(dtx *databases.DXDatabaseTx) error {
				r.at, r.unknown = i, true
				if refused, err := enginesql.RunText(ctx, dtx, r.script.Statements[i]); err != nil {
					r.unknown = !refused
					return err
				}
				if i < r.begin {
					return nil // there is no row yet
				}
				return SchemaMigrationsIn(dtx).ran(ctx, r.change, r.script.progress(i+1))
			})
		}
	}
	steps = append(steps, func(dtx *databases.DXDatabaseTx) error {
		m := SchemaMigrationsIn(dtx)
		if err := m.ran(ctx, r.change, r.change.FileHash); err != nil {
			return err
		}
		return m.Finish(ctx, r.change.PartNameId, r.change.Version, true)
	})
	together := session.Type != base.DXDatabaseTypeMariaDB && session.Type != base.DXDatabaseTypeOracle
	if together {
		all := steps
		steps = []func(dtx *databases.DXDatabaseTx) error{func(dtx *databases.DXDatabaseTx) error {
			for _, step := range all {
				if err := step(dtx); err != nil {
					return err
				}
			}
			return nil
		}}
	}
	for i, step := range steps {
		err := ctx.Err()
		if err == nil {
			err = session.Transaction(ctx, step)
		}
		if err != nil {
			return r.failed(ctx, session, together, i > r.begin-r.done, err)
		}
		if r.unknown { // the statement ran, and that is saved
			r.at, r.unknown = r.at+1, false
		}
	}
	return nil
}

// failed gives the error of a change that stopped. When the row says that the change runs (hasBegun), and it is sure how
// far the change is, the row gets the status FAILED.
func (r *schemaRun) failed(ctx context.Context, session *enginesql.Session, together, hasBegun bool, cause error) error {
	place, next := "the row in "+tableSchemaMigration, ""
	if r.at < len(r.script.Statements) {
		place = r.script.statement(r.at)
	}
	switch {
	case together:
		next = "nothing of this change is saved, and the next start runs it from its first statement"
	case !hasBegun:
		next = "the next start goes on from here"
	case r.unknown:
		next = "nobody knows if this statement ran, so the row keeps the status STARTED, and the next start says what to do"
	default:
		next = fmt.Sprintf("the %d statements before are saved, and the next start goes on after them", r.at)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := session.Transaction(ctx, func(dtx *databases.DXDatabaseTx) error {
			return SchemaMigrationsIn(dtx).Finish(ctx, r.change.PartNameId, r.change.Version, false)
		}); err != nil {
			// The connection broke, so the error of the statement does not say if the database ended it.
			next = fmt.Sprintf("the %d statements before are saved, and the row keeps the status STARTED, because it could not get the status FAILED: %v", r.at, err)
			if r.at < len(r.script.Statements) {
				next += "; nobody knows if this statement ran, and the next start says what to do"
			}
		}
	}
	if r.noRow {
		next += "; " + tableSchemaMigration + " was there without a row for this change: when another program made the table, write the row with SchemaMigrations.Record"
	}
	return fmt.Errorf("SCHEMA_CHANGE_FAILED: part %q version %d (%s), %s: %w; %s", r.change.PartNameId, r.change.Version, r.change.Name, place, cause, next)
}

// ran writes the checksum of the statements that ran in the row of a change that runs.
func (m SchemaMigrations) ran(ctx context.Context, c SchemaChange, hash string) error {
	return m.updateStarted(ctx, c, m.q.Column("file_hash")+" = :hash", utils.JSON{"hash": hash})
}
