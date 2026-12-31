// Package enginesql has the small differences between the database engines that the modules need for SQL text of their
// own: names, times, and the form of the values that come back.
package enginesql

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/db"
	"github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib/utils"
)

var statementEnd = regexp.MustCompile(`;[ \t]*(?:\n|$)`)

// Statements splits the text of a SQL file: each statement ends with ";" at the end of a line. The statements come
// without the ";", because Oracle refuses it. A part that has only "--" comments is no statement.
func Statements(text string) []string {
	var statements []string
	for _, s := range statementEnd.Split(strings.ReplaceAll(text, "\r\n", "\n"), -1) {
		if s = strings.TrimSpace(s); !onlyComments(s) {
			statements = append(statements, s)
		}
	}
	return statements
}

func onlyComments(statement string) bool {
	for _, line := range strings.Split(statement, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "--") {
			return false
		}
	}
	return true
}

// Database gives the connected database with this name.
func Database(nameId string) (*databases.DXDatabase, error) {
	d := databases.Manager.Get(nameId)
	if d == nil {
		return nil, fmt.Errorf("DATABASE_NOT_FOUND: databases.Manager has no database %q", nameId)
	}
	if err := d.EnsureConnection(); err != nil {
		return nil, fmt.Errorf("DATABASE_NOT_CONNECTED: database %q: %w", nameId, err)
	}
	return d, nil
}

// Queries reads and writes on a database or in a transaction. SQL text names its arguments as :name.
type Queries struct {
	Type  base.DXDatabaseType
	query func(ctx context.Context, statement string, arguments utils.JSON) ([]utils.JSON, error)
	exec  func(ctx context.Context, statement string, arguments utils.JSON) (int64, error)
}

// OnDatabase gives the Queries that run outside a transaction.
func OnDatabase(d *databases.DXDatabase) Queries {
	return Queries{
		Type: base.StringToDXDatabaseType(d.Connection.DriverName()),
		query: func(ctx context.Context, statement string, arguments utils.JSON) ([]utils.JSON, error) {
			_, rows, err := db.QueryRows(ctx, d.Connection, nil, statement, arguments)
			return rows, err
		},
		exec: func(ctx context.Context, statement string, arguments utils.JSON) (int64, error) {
			result, err := db.Exec(ctx, d.Connection, statement, arguments)
			if err != nil {
				return 0, err
			}
			return result.RowsAffected()
		},
	}
}

// InTransaction gives the Queries that run in the transaction.
func InTransaction(dtx *databases.DXDatabaseTx) Queries {
	return Queries{
		Type: base.StringToDXDatabaseType(dtx.DriverName()),
		query: func(ctx context.Context, statement string, arguments utils.JSON) ([]utils.JSON, error) {
			_, rows, err := db.TxQueryRows(ctx, dtx.Tx, nil, statement, arguments)
			return rows, err
		},
		exec: func(ctx context.Context, statement string, arguments utils.JSON) (int64, error) {
			result, err := db.TxExec(ctx, dtx.Tx, statement, arguments)
			if err != nil {
				return 0, err
			}
			return result.RowsAffected()
		},
	}
}

// Before gives the same Queries, but f runs before each statement. A test uses it to let another program work between
// two statements.
func (q Queries) Before(f func()) Queries {
	query, exec := q.query, q.exec
	q.query = func(ctx context.Context, statement string, arguments utils.JSON) ([]utils.JSON, error) {
		f()
		return query(ctx, statement, arguments)
	}
	q.exec = func(ctx context.Context, statement string, arguments utils.JSON) (int64, error) {
		f()
		return exec(ctx, statement, arguments)
	}
	return q
}

// Rows runs a statement that gives rows.
func (q Queries) Rows(ctx context.Context, statement string, arguments utils.JSON) ([]utils.JSON, error) {
	return q.query(ctx, statement, arguments)
}

// Exec runs a statement and gives the number of rows it changed.
func (q Queries) Exec(ctx context.Context, statement string, arguments utils.JSON) (int64, error) {
	return q.exec(ctx, statement, arguments)
}

// Integer runs a statement that gives one number in the column n. found is false when there is no row or no value.
func (q Queries) Integer(ctx context.Context, statement string, arguments utils.JSON) (n int64, found bool, err error) {
	rows, err := q.query(ctx, statement, arguments)
	if err != nil || len(rows) == 0 || rows[0]["n"] == nil {
		return 0, false, err
	}
	n, err = ParseInteger(rows[0]["n"])
	return n, err == nil, err
}

// Transaction runs f in a transaction of its own and commits when f gives no error. Unlike DXDatabase.Tx it logs
// nothing, and unlike DXDatabaseTx.Finish it returns the error of the commit.
func Transaction(ctx context.Context, d *databases.DXDatabase, f func(q Queries) error) error {
	dtx, err := d.TransactionBegin(ctx, databases.LevelReadCommitted)
	if err != nil {
		return fmt.Errorf("cannot start a transaction on database %q: %w", d.NameId, err)
	}
	return finish(dtx, func(dtx *databases.DXDatabaseTx) error { return f(InTransaction(dtx)) })
}

// finish runs f, and then commits, or rolls back when f gives an error.
func finish(dtx *databases.DXDatabaseTx, f func(dtx *databases.DXDatabaseTx) error) error {
	committed := false
	defer func() {
		if !committed {
			_ = dtx.Rollback() // the error of f, or the panic on its way, is the cause to report
		}
	}()
	if err := f(dtx); err != nil {
		return err
	}
	if err := dtx.Commit(); err != nil {
		return fmt.Errorf("cannot commit on database %q: %w", dtx.Database.NameId, err)
	}
	committed = true
	return nil
}

// Table gives a table name for a statement.
func (q Queries) Table(name string) string { return db.QualifyTableNameForExec(q.Type, name) }

// Column gives a column name for a statement. Oracle needs the quotes, because uid is one of its own functions.
func (q Queries) Column(name string) string {
	switch q.Type {
	case base.DXDatabaseTypeOracle:
		return `"` + strings.ToUpper(name) + `"`
	case base.DXDatabaseTypeSQLServer:
		return "[" + name + "]"
	case base.DXDatabaseTypeMariaDB:
		return "`" + name + "`"
	}
	return `"` + name + `"`
}

// Columns gives a list of column names for a statement.
func (q Queries) Columns(names []string) string {
	columns := make([]string, 0, len(names))
	for _, n := range names {
		columns = append(columns, q.Column(n))
	}
	return strings.Join(columns, ", ")
}

// FirstRows ends an ordered SELECT, so that it gives at most n rows.
func (q Queries) FirstRows(n int) string {
	if q.Type == base.DXDatabaseTypeSQLServer || q.Type == base.DXDatabaseTypeOracle {
		return fmt.Sprintf(" OFFSET 0 ROWS FETCH NEXT %d ROWS ONLY", n)
	}
	return fmt.Sprintf(" LIMIT %d", n)
}

// Time gives an instant in the form of a column of types.DataTypeISO8601. MariaDB keeps it as a text in UTC.
func (q Queries) Time(t time.Time) any {
	t = t.UTC().Truncate(time.Microsecond)
	if q.Type == base.DXDatabaseTypeMariaDB {
		return t.Format(types.ISO8601TextLayout)
	}
	return t
}

// ParseTime reads a value of a column of types.DataTypeISO8601: UTC, whole microseconds.
func ParseTime(v any) (time.Time, error) {
	switch t := v.(type) {
	case time.Time:
		return t.UTC().Truncate(time.Microsecond), nil
	case []byte:
		return ParseTime(string(t))
	case string:
		parsed, err := time.Parse(time.RFC3339Nano, t)
		if err != nil {
			return time.Time{}, fmt.Errorf("%q is not a time: %w", t, err)
		}
		return parsed.UTC().Truncate(time.Microsecond), nil
	}
	return time.Time{}, fmt.Errorf("a time was expected, and the database gave %T", v)
}

// ParseInteger reads a value of a column with whole numbers.
func ParseInteger(v any) (int64, error) {
	switch n := v.(type) {
	case int64:
		return n, nil
	case int32:
		return int64(n), nil
	case int:
		return int64(n), nil
	case float64:
		if n != math.Trunc(n) || math.Abs(n) > 1<<53 {
			return 0, fmt.Errorf("%v is not a whole number", n)
		}
		return int64(n), nil
	case []byte:
		return ParseInteger(string(n))
	case string:
		i, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%q is not a whole number: %w", n, err)
		}
		return i, nil
	}
	return 0, fmt.Errorf("a whole number was expected, and the database gave %T", v)
}

// SchemaFile gives the statements of the file sql/<engine>_<set>.sql.
func SchemaFile(files fs.FS, databaseType base.DXDatabaseType, set string) ([]string, error) {
	var engine string
	switch databaseType {
	case base.DXDatabaseTypePostgreSQL, base.DXDatabaseTypePostgresSQLV2:
		engine = "postgresql"
	case base.DXDatabaseTypeMariaDB:
		engine = "mariadb"
	case base.DXDatabaseTypeSQLServer:
		engine = "sqlserver"
	case base.DXDatabaseTypeOracle:
		engine = "oracle"
	default:
		return nil, fmt.Errorf("DATABASE_TYPE_NOT_SUPPORTED: there are no tables for the database type %v", databaseType)
	}
	text, err := fs.ReadFile(files, "sql/"+engine+"_"+set+".sql")
	if err != nil {
		return nil, err
	}
	return Statements(string(text)), nil
}
