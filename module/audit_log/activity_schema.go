package audit_log

import (
	"embed"
	"fmt"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

//go:embed sql/*.sql
var schemaFiles embed.FS

// SchemaSet is a group of tables that stand in one database. Each set can have a database of its own.
type SchemaSet string

const (
	// SchemaSetErrorLog has error_log and v_error_log.
	SchemaSetErrorLog SchemaSet = "error_log"
	// SchemaSetActivityOutbox has user_activity_log_outbox and user_activity_log_outbox_counter. It stands in the
	// database whose changes the lines are about.
	SchemaSetActivityOutbox SchemaSet = "activity_outbox"
	// SchemaSetActivityLog has user_activity_log, user_activity_log_archive and v_user_activity_log. It cannot go into a
	// database that already has a table user_activity_log of its own.
	SchemaSetActivityLog SchemaSet = "activity_log"
)

// SchemaStatements gives the SQL statements that make the tables and views of a set, in the order to run them. Run each
// one by itself, without parameters: SQL Server and Oracle take one statement at a time.
//
// The text of a set never changes after a release. A later change of a table comes as a further set of statements.
// The statements make the schema audit_log on PostgreSQL and SQL Server. On Oracle a schema is a user, so make the user
// AUDIT_LOG first. MariaDB has no schemas, and "audit_log." is a part of the table name there. The statements fail when
// a table exists.
func SchemaStatements(databaseType base.DXDatabaseType, set SchemaSet) ([]string, error) {
	switch set {
	case SchemaSetErrorLog, SchemaSetActivityOutbox, SchemaSetActivityLog:
	default:
		return nil, fmt.Errorf("SCHEMA_SET_UNKNOWN: %q is not a set of audit_log; use %s, %s or %s", set, SchemaSetErrorLog, SchemaSetActivityOutbox, SchemaSetActivityLog)
	}
	return enginesql.SchemaFile(schemaFiles, databaseType, string(set))
}
