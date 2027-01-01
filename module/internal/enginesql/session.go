package enginesql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/jmoiron/sqlx"
)

// schemaLock is the lock of a session that lets one runner of schema changes work on a database at a time.
type schemaLock struct {
	try         string // gives one number and does not wait
	taken, busy int64  // the number when this connection has the lock now, and when another one has it
}

var (
	postgreSQLSchemaLock = schemaLock{"SELECT pg_try_advisory_lock(hashtextextended('general.schema_migration', 0))::int", 1, 0}
	schemaLocks          = map[base.DXDatabaseType]schemaLock{
		base.DXDatabaseTypePostgreSQL:    postgreSQLSchemaLock,
		base.DXDatabaseTypePostgresSQLV2: postgreSQLSchemaLock,
		// The lock is for the whole server, so its name has the database. A name has at most 64 characters.
		base.DXDatabaseTypeMariaDB: {"SELECT GET_LOCK(CONCAT('schema_migration:', SHA1(LOWER(DATABASE()))), 0)", 1, 0},
		base.DXDatabaseTypeSQLServer: {"DECLARE @n INT; EXEC @n = sp_getapplock @Resource = N'general.schema_migration', @LockMode = 'Exclusive', " +
			"@LockOwner = 'Session', @LockTimeout = 0; SELECT @n", 0, -1},
		// 6 is the exclusive mode, and 0 the seconds to wait. A commit does not release the lock.
		base.DXDatabaseTypeOracle: {"SELECT DBMS_LOCK.REQUEST(1062147483, 6, 0) FROM dual", 0, 1},
	}
)

// schemaLockPause is the longest time between two tries to take the lock. The first pauses are shorter, because the
// database can need a moment to release the lock of a connection that just ended.
const schemaLockPause = 200 * time.Millisecond

// Session is one connection that has the lock for schema changes. The work goes through the same connection, so when the
// connection breaks, the lock and the work end together. Use one Session for one change: Close ends the settings that
// the change left in it.
type Session struct {
	Type     base.DXDatabaseType
	database *databases.DXDatabase
	conn     *sqlx.Conn
}

// LockSchema reserves a connection and waits for the lock until ctx ends. Call Close at the end.
func LockSchema(ctx context.Context, d *databases.DXDatabase) (*Session, error) {
	t := base.StringToDXDatabaseType(d.Connection.DriverName())
	lock, ok := schemaLocks[t]
	if !ok {
		return nil, fmt.Errorf("DATABASE_TYPE_NOT_SUPPORTED: there is no lock for the database type %v", t)
	}
	conn, err := d.Connection.Connx(ctx)
	if err != nil {
		return nil, fmt.Errorf("cannot get a connection to database %q: %w", d.NameId, err)
	}
	s := &Session{Type: t, database: d, conn: conn}
	start, waits := time.Now(), false
	for pause := schemaLockPause / 32; ; pause = min(2*pause, schemaLockPause) {
		var n sql.NullInt64
		if err = conn.QueryRowxContext(ctx, lock.try).Scan(&n); err != nil {
			break
		}
		if n.Valid && n.Int64 == lock.taken {
			return s, nil
		}
		if !n.Valid || n.Int64 != lock.busy {
			err = fmt.Errorf("the database answered %+v to %s", n, lock.try)
			break
		}
		waits = true
		if 2*pause == schemaLockPause { // once, after the first pauses
			log.Log.Infof("Schema changes of database %q: another runner has the lock, waiting until it is free", d.NameId)
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
			continue
		}
		err = ctx.Err()
		break
	}
	s.Close()
	if waits && ctx.Err() != nil {
		return nil, fmt.Errorf("SCHEMA_LOCK_NOT_FREE: database %q: another runner of schema changes had the lock for the whole wait of %s: %w", d.NameId, time.Since(start).Round(time.Millisecond), err)
	}
	hint := ""
	if t == base.DXDatabaseTypeOracle {
		hint = " (the account needs EXECUTE on DBMS_LOCK)"
	}
	return nil, fmt.Errorf("SCHEMA_LOCK_FAILED: database %q%s: %w", d.NameId, hint, err)
}

// Close ends the session in the database. That releases the lock, and the settings that a change left in the session go
// away with it. To give the connection back to the pool would keep both.
func (s *Session) Close() {
	_ = s.conn.Raw(func(driverConn any) error {
		if c, ok := driverConn.(*stdlib.Conn); ok { // database/sql gives this one back to pgxpool, which drops it when it is closed
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = c.Conn().Close(ctx)
		}
		return driver.ErrBadConn // so that database/sql closes it
	})
	_ = s.conn.Close()
}

// Transaction runs f in a transaction on the connection of the session, and commits when f gives no error.
func (s *Session) Transaction(ctx context.Context, f func(dtx *databases.DXDatabaseTx) error) error {
	options := &sql.TxOptions{Isolation: databases.LevelReadCommitted}
	if s.Type == base.DXDatabaseTypeOracle {
		options = nil // its driver takes only the default, which is the same level
	}
	tx, err := s.conn.BeginTxx(ctx, options)
	if err != nil {
		return fmt.Errorf("cannot start a transaction on database %q: %w", s.database.NameId, err)
	}
	return finish(&databases.DXDatabaseTx{Tx: tx, Database: s.database, Log: &log.Log, Ctx: ctx}, f)
}

// TableExists says if the table schema.table is in the database.
func (q Queries) TableExists(ctx context.Context, name string) (bool, error) {
	schema, table, _ := strings.Cut(name, ".")
	args := utils.JSON{"schema_name": schema, "table_name": table}
	var where string
	switch q.Type {
	case base.DXDatabaseTypeMariaDB:
		where = "information_schema.tables WHERE table_schema = DATABASE() AND table_name = :table_name"
		args = utils.JSON{"table_name": name}
	case base.DXDatabaseTypeSQLServer:
		where = "sys.tables WHERE SCHEMA_NAME(schema_id) = :schema_name AND name = :table_name"
	case base.DXDatabaseTypeOracle:
		where = "all_tables WHERE owner = :schema_name AND table_name = :table_name"
		args = utils.JSON{"schema_name": strings.ToUpper(schema), "table_name": strings.ToUpper(table)}
	default: // PostgreSQL: its information_schema leaves out the tables that the account has no right on
		where = "pg_catalog.pg_tables WHERE schemaname = :schema_name AND tablename = :table_name"
	}
	n, _, err := q.Integer(ctx, "SELECT COUNT(*) AS n FROM "+where, args)
	return n > 0, err
}

// RunText runs a statement as it is, without parameters. sqlx would take the ":" in a text such as '08:30' or uid::text
// for the start of a name. With an error, refused says that the statement did not run. Without refused it may have run.
// It may also have run when the connection broke. Then nothing more can be written through the connection.
//
// Oracle makes a procedure, a function, a package, a type or a trigger also when its text is wrong, and its driver does
// not say so. After a statement that makes or compiles one, RunText reads the faults of that object and gives them as an
// error with refused. The object is there, and does not work.
func RunText(ctx context.Context, dtx *databases.DXDatabaseTx, statement string) (refused bool, err error) {
	if _, err = dtx.ExecContext(ctx, statement); err != nil {
		return ctx.Err() == nil, err // when ctx ends, the database may still go on with the statement
	}
	q := InTransaction(dtx)
	if q.Type != base.DXDatabaseTypeOracle {
		return false, nil
	}
	o, ok := oracleObjectOf(statement)
	if !ok {
		return false, nil
	}
	args := utils.JSON{"object_name": o.name, "object_type": o.types[0], "other_type": o.types[len(o.types)-1]}
	owner := "SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA')"
	if o.owner != "" {
		owner, args["object_owner"] = ":object_owner", o.owner
	}
	faults, err := q.Rows(ctx, "SELECT owner, name, type, line, text FROM all_errors WHERE attribute = 'ERROR' AND owner = "+owner+
		" AND name = :object_name AND type IN (:object_type, :other_type) ORDER BY type, sequence", args)
	if err != nil || len(faults) == 0 {
		return false, err
	}
	texts := make([]string, 0, len(faults))
	for _, f := range faults {
		texts = append(texts, fmt.Sprintf("%v %v.%v line %v: %v", f["type"], f["owner"], f["name"], f["line"], f["text"]))
	}
	return true, fmt.Errorf("the object is made, but its text has errors: %s", strings.Join(texts, "; "))
}

// oracleObject is an object whose text Oracle compiles, as all_errors names it.
type oracleObject struct {
	owner string // empty for the schema of the session
	name  string
	types []string
}

// oracleObjectText finds the object in a statement. In the pattern, ~ is a space or a comment, and @ is a name.
var oracleObjectText = regexp.MustCompile(strings.NewReplacer(
	"~", `(?:\s|--[^\n]*\n|/\*(?s:.*?)\*/)`,
	"@", `("[^"]+"|[^\s".(;/-]+)`,
).Replace(`(?i)^~*(CREATE|ALTER)~+(?:OR~+REPLACE~+)?(?:(?:NON)?EDITIONABLE~+)?(PROCEDURE|FUNCTION|TRIGGER|PACKAGE|TYPE)(~+BODY)?~+(?:IF~+(?:NOT~+)?EXISTS~+)?(?:@~*\.~*)?@`))

// oracleObjectOf gives the object that a statement makes, or compiles with ALTER ... COMPILE.
func oracleObjectOf(statement string) (o oracleObject, ok bool) {
	m := oracleObjectText.FindStringSubmatch(statement)
	if m == nil {
		return o, false
	}
	name := func(s string) string {
		if strings.HasPrefix(s, `"`) {
			return strings.Trim(s, `"`)
		}
		return strings.ToUpper(s)
	}
	o.owner, o.name = name(m[4]), name(m[5])
	kind := strings.ToUpper(m[2])
	body := kind + " BODY"
	switch {
	case strings.EqualFold(m[1], "ALTER"):
		o.types = []string{kind, body}
		return o, strings.Contains(strings.ToUpper(statement), "COMPILE")
	case m[3] != "":
		o.types = []string{body}
	default:
		o.types = []string{kind}
	}
	return o, true
}
