// Package pg holds the PostgreSQL work the reset framework's packages share: scripts of several statements on one
// connection, the state of a database, and clearing it while the framework's own schema stays.
package pg

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Schema is the framework's own schema: the environment marker and the migration chain. A reset never clears it.
const Schema = "dxlib_reset"

// lockKey is the advisory lock a run holds, so that two runs never work on one database together.
const lockKey = 0x64786c69627265 // "dxlibre"

// Querier is what reading needs: *sql.DB, *sql.Conn or *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Exec runs a script of any number of statements on the connection, over PostgreSQL's simple protocol: the server
// splits the statements, so function bodies and dollar quotes are read exactly as written.
func Exec(ctx context.Context, conn *sql.Conn, script string) error {
	return conn.Raw(func(dc any) error {
		c, ok := dc.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("the connection is a %T; the reset framework needs PostgreSQL through pgx", dc)
		}
		_, err := c.Conn().PgConn().Exec(ctx, script).ReadAll()
		return err
	})
}

// InTx tells whether the connection is inside a healthy transaction.
func InTx(conn *sql.Conn) (in bool, err error) {
	err = conn.Raw(func(dc any) error {
		c, ok := dc.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("the connection is a %T; the reset framework needs PostgreSQL through pgx", dc)
		}
		in = c.Conn().PgConn().TxStatus() == 'T'
		return nil
	})
	return in, err
}

// Rollback ends the connection's transaction, if there is one, also after ctx has ended.
func Rollback(conn *sql.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = Exec(ctx, conn, "ROLLBACK")
}

// ReadOnly runs f in a read-only transaction that sees one snapshot and is always rolled back. With row security
// off a count that a policy would shorten fails instead.
func ReadOnly(ctx context.Context, conn *sql.Conn, f func() error) error {
	if err := Exec(ctx, conn, "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SET LOCAL row_security = off"); err != nil {
		return fmt.Errorf("starting a read-only transaction: %w", err)
	}
	defer Rollback(conn)
	return f()
}

// Lock takes the run's advisory lock on the connection, which holds it until Unlock or until it closes.
func Lock(ctx context.Context, conn *sql.Conn) error {
	var got bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_catalog.pg_try_advisory_lock($1)", int64(lockKey)).Scan(&got); err != nil {
		return fmt.Errorf("taking the run's lock: %w", err)
	}
	if !got {
		return errors.New("another run of a reset tool holds this database's lock; wait for it to end, then run again")
	}
	return nil
}

// Unlock gives the advisory lock back.
func Unlock(conn *sql.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = conn.ExecContext(ctx, "SELECT pg_catalog.pg_advisory_unlock($1)", int64(lockKey))
}

// TableExists tells whether the framework's schema holds the table. It refuses a schema or table owned by anyone
// but the connected role, the database's owner or a superuser: someone else could have planted what it says.
func TableExists(ctx context.Context, q Querier, table string) (bool, error) {
	var owner string
	var trusted bool
	err := q.QueryRowContext(ctx, `
		SELECT string_agg(DISTINCT r.rolname, ', '),
		       bool_and(r.rolname = current_user OR r.rolsuper OR r.oid =
		                (SELECT datdba FROM pg_catalog.pg_database WHERE datname = current_database()))
		  FROM pg_catalog.pg_class c
		  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		  JOIN pg_catalog.pg_roles r ON r.oid IN (c.relowner, n.nspowner)
		 WHERE n.nspname = $1 AND c.relname = $2
		HAVING count(*) > 0`, Schema, table).Scan(&owner, &trusted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("looking for %s.%s: %w", Schema, table, err)
	}
	if !trusted {
		return false, fmt.Errorf("%s.%s belongs to %s, who is neither the connected role, the database's owner nor a superuser, so it is not trusted; find out who made it", Schema, table, owner)
	}
	return true, nil
}

// SchemaScript makes the framework's schema, closed to other roles.
const SchemaScript = "CREATE SCHEMA IF NOT EXISTS " + Schema + "; REVOKE ALL ON SCHEMA " + Schema + " FROM PUBLIC;"

// Table is one table (or materialized view) and its rows.
type Table struct {
	Schema, Name string
	Rows         int64
	digest       string
}

// State is what a reset would clear.
type State struct {
	Tables []Table
	// Relations counts every table, view, sequence and foreign table; Routines the functions and procedures.
	Relations, Routines int64
	// LargeObjects counts the large objects, which belong to no schema.
	LargeObjects int64
	// Extensions are the extensions installed in a schema Clear drops: they go with it.
	Extensions []Extension
	// Fingerprint changes when a row is written or a relation, routine or large object is made or dropped.
	Fingerprint string
}

// Extension is an installed extension and the schema it lives in.
type Extension struct{ Name, Schema string }

// Rows sums the rows of every table.
func (s State) Rows() (n int64) {
	for _, t := range s.Tables {
		n += t.Rows
	}
	return n
}

// HoldsData tells whether anything at all is there; an empty table counts, so a doubtful database is not empty.
func (s State) HoldsData() bool { return s.Relations > 0 || s.Routines > 0 || s.LargeObjects > 0 }

// userObject keeps what belongs to neither PostgreSQL, the framework nor an extension; %s is the catalog.
const userObject = `n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' AND n.nspname <> '` + Schema + `'
	AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.%s'::regclass AND d.objid = %s.oid AND d.deptype = 'e')`

// HoldsData tells, without counting any rows, whether the database holds anything.
func HoldsData(ctx context.Context, q Querier) (bool, error) {
	s, _, err := catalogState(ctx, q)
	return s.HoldsData(), err
}

func catalogState(ctx context.Context, q Querier) (State, string, error) {
	var s State
	var relDigest, procDigest, loDigest string
	err := q.QueryRowContext(ctx, `SELECT count(*), coalesce(md5(string_agg(c.oid::text || c.relkind::text || c.relname, ',' ORDER BY c.oid)), '')
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r','p','m','f','v','S') AND `+fmt.Sprintf(userObject, "pg_class", "c")).Scan(&s.Relations, &relDigest)
	if err == nil {
		err = q.QueryRowContext(ctx, `SELECT count(*), coalesce(md5(string_agg(p.oid::text || p.xmin::text, ',' ORDER BY p.oid)), '')
			FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			WHERE `+fmt.Sprintf(userObject, "pg_proc", "p")).Scan(&s.Routines, &procDigest)
	}
	if err == nil {
		err = q.QueryRowContext(ctx, `SELECT count(*), coalesce(md5(string_agg(oid::text, ',' ORDER BY oid)), '')
			FROM pg_catalog.pg_largeobject_metadata`).Scan(&s.LargeObjects, &loDigest)
	}
	if err == nil {
		s.Extensions, err = extensions(ctx, q)
	}
	if err != nil {
		return State{}, "", fmt.Errorf("reading the database's catalog: %w", err)
	}
	digest := relDigest + procDigest + loDigest
	for _, x := range s.Extensions {
		digest += fmt.Sprintf("\n%q.%q", x.Schema, x.Name)
	}
	return s, digest, nil
}

// ReadState counts the rows of every table exactly, and takes the fingerprint in the same pass: each row version
// has its own ctid and xmin, so an update or a delete with an insert shows too, not only a changed count.
func ReadState(ctx context.Context, q Querier) (State, error) {
	s, catalog, err := catalogState(ctx, q)
	if err != nil {
		return State{}, err
	}
	names, err := tables(ctx, q, "'r','m'")
	if err != nil {
		return State{}, err
	}
	h := sha256.New()
	fmt.Fprintln(h, catalog)
	for _, t := range names {
		err := q.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(hashtextextended(ctid::text || '/' || xmin::text, 0)), 0)::text FROM ONLY `+
			pgx.Identifier{t.Schema, t.Name}.Sanitize()).Scan(&t.Rows, &t.digest)
		if err != nil {
			return State{}, fmt.Errorf("counting the rows of %s.%s: %w", t.Schema, t.Name, err)
		}
		fmt.Fprintf(h, "%q.%q %d %s\n", t.Schema, t.Name, t.Rows, t.digest)
		s.Tables = append(s.Tables, t)
	}
	s.Fingerprint = hex.EncodeToString(h.Sum(nil))
	return s, nil
}

// extensions lists the extensions whose schema Clear drops (the same schemas it lists), by name.
func extensions(ctx context.Context, q Querier) ([]Extension, error) {
	rows, err := q.QueryContext(ctx, `SELECT x.extname, n.nspname FROM pg_catalog.pg_extension x
		JOIN pg_catalog.pg_namespace n ON n.oid = x.extnamespace
		WHERE `+fmt.Sprintf(userObject, "pg_namespace", "n")+` ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("listing the extensions: %w", err)
	}
	defer rows.Close()
	var out []Extension
	for rows.Next() {
		var x Extension
		if err := rows.Scan(&x.Name, &x.Schema); err != nil {
			return nil, fmt.Errorf("listing the extensions: %w", err)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func tables(ctx context.Context, q Querier, kinds string) ([]Table, error) {
	rows, err := q.QueryContext(ctx, `SELECT n.nspname, c.relname FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN (`+kinds+`) AND `+fmt.Sprintf(userObject, "pg_class", "c")+` ORDER BY 1, 2`)
	if err != nil {
		return nil, fmt.Errorf("listing the tables: %w", err)
	}
	defer rows.Close()
	var out []Table
	for rows.Next() {
		var t Table
		if err := rows.Scan(&t.Schema, &t.Name); err != nil {
			return nil, fmt.Errorf("listing the tables: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the tables: %w", err)
	}
	return out, nil
}

// LockTables, inside a transaction, keeps every other session off every table until the transaction ends. It
// waits at most 30 seconds for a session that uses one.
func LockTables(ctx context.Context, conn *sql.Conn) error {
	names, err := tables(ctx, conn, "'r','p'")
	if err != nil || len(names) == 0 {
		return err
	}
	quoted := make([]string, len(names))
	for i, t := range names {
		quoted[i] = pgx.Identifier{t.Schema, t.Name}.Sanitize()
	}
	err = Exec(ctx, conn, "SET LOCAL lock_timeout = '30s'; LOCK TABLE ONLY "+strings.Join(quoted, ", ONLY ")+" IN ACCESS EXCLUSIVE MODE")
	if err != nil {
		return fmt.Errorf("locking %d tables (stop the services that use this database, then run again): %w", len(names), err)
	}
	return nil
}

// Clear, inside a transaction, drops every schema but PostgreSQL's, those an extension made and the framework's,
// and unlinks the large objects. An extension installed in a schema it drops is dropped with it (State.Extensions
// names them, so the plan shows them); the carried migrations must create it again. The public schema is made
// again with the owner and the grants it had.
func Clear(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, `SELECT n.nspname, pg_catalog.pg_get_userbyid(n.nspowner) FROM pg_catalog.pg_namespace n
		WHERE `+fmt.Sprintf(userObject, "pg_namespace", "n")+` ORDER BY 1`)
	if err != nil {
		return fmt.Errorf("listing the schemas: %w", err)
	}
	var script strings.Builder
	publicOwner := ""
	for rows.Next() {
		var name, owner string
		if err := rows.Scan(&name, &owner); err != nil {
			_ = rows.Close()
			return fmt.Errorf("listing the schemas: %w", err)
		}
		if name == "public" {
			publicOwner = owner
		}
		script.WriteString("DROP SCHEMA " + pgx.Identifier{name}.Sanitize() + " CASCADE;\n")
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fmt.Errorf("listing the schemas: %w", err)
	}
	if publicOwner != "" {
		script.WriteString("CREATE SCHEMA public AUTHORIZATION " + pgx.Identifier{publicOwner}.Sanitize() + ";\n")
		grants, err := publicGrants(ctx, conn)
		if err != nil {
			return err
		}
		script.WriteString(grants)
	}
	script.WriteString("SELECT pg_catalog.lo_unlink(oid) FROM pg_catalog.pg_largeobject_metadata;")
	if err := Exec(ctx, conn, script.String()); err != nil {
		return fmt.Errorf("clearing the schemas: %w", err)
	}
	return nil
}

func publicGrants(ctx context.Context, conn *sql.Conn) (string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT a.privilege_type, a.is_grantable,
		CASE WHEN a.grantee = 0 THEN '' ELSE pg_catalog.pg_get_userbyid(a.grantee) END
		FROM pg_catalog.pg_namespace n, LATERAL pg_catalog.aclexplode(n.nspacl) a
		WHERE n.nspname = 'public' AND a.grantee <> n.nspowner`)
	if err != nil {
		return "", fmt.Errorf("reading the public schema's grants: %w", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var privilege, grantee string
		var grantable bool
		if err := rows.Scan(&privilege, &grantable, &grantee); err != nil {
			return "", fmt.Errorf("reading the public schema's grants: %w", err)
		}
		if privilege != "USAGE" && privilege != "CREATE" {
			return "", fmt.Errorf("the public schema has a grant of %q, which this version cannot make again", privilege)
		}
		to := "PUBLIC"
		if grantee != "" {
			to = pgx.Identifier{grantee}.Sanitize()
		}
		b.WriteString("GRANT " + privilege + " ON SCHEMA public TO " + to)
		if grantable {
			b.WriteString(" WITH GRANT OPTION")
		}
		b.WriteString(";\n")
	}
	return b.String(), rows.Err()
}
