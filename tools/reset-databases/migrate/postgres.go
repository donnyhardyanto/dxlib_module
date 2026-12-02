package migrate

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/internal/pg"
)

const chainTable = "migration_chain"

const chainScript = pg.SchemaScript + `
CREATE TABLE IF NOT EXISTS ` + pg.Schema + `.` + chainTable + ` (
	position   integer PRIMARY KEY CHECK (position > 0),
	id         text NOT NULL UNIQUE,
	checksum   text NOT NULL,
	up_sql     text NOT NULL,
	down_sql   text NOT NULL,
	loses      text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now(),
	applied_by text NOT NULL DEFAULT session_user);`

// Applied reads the chain the database records; it is empty when nothing was ever recorded.
func Applied(ctx context.Context, q pg.Querier) ([]Migration, error) {
	ok, err := pg.TableExists(ctx, q, chainTable)
	if err != nil || !ok {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT position, id, checksum, up_sql, down_sql, loses FROM "+pg.Schema+"."+chainTable+" ORDER BY position")
	if err != nil {
		return nil, fmt.Errorf("migrate: reading the recorded chain: %w", err)
	}
	defer rows.Close()
	var out []Migration
	for rows.Next() {
		var position int
		var m Migration
		if err := rows.Scan(&position, &m.ID, &m.Checksum, &m.Up, &m.Down, &m.Loses); err != nil {
			return nil, fmt.Errorf("migrate: reading the recorded chain: %w", err)
		}
		if position != len(out)+1 {
			return nil, fmt.Errorf("migrate: %w: the recorded chain has %s at position %d where %d should come; a record is missing", ErrSplit, m.ID, position, len(out)+1)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migrate: reading the recorded chain: %w", err)
	}
	return out, nil
}

// Clear forgets the recorded chain, inside the transaction that clears the schemas it describes.
func Clear(ctx context.Context, conn *sql.Conn) error {
	if err := pg.Exec(ctx, conn, chainScript+"DELETE FROM "+pg.Schema+"."+chainTable); err != nil {
		return fmt.Errorf("migrate: clearing the recorded chain: %w", err)
	}
	return nil
}

// UpTx applies one migration and records it at the position, inside the transaction the connection is in.
func UpTx(ctx context.Context, conn *sql.Conn, m Migration, position int) error {
	if err := step(ctx, conn, m.ID+" up", m.Up); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, "INSERT INTO "+pg.Schema+"."+chainTable+
		" (position, id, checksum, up_sql, down_sql, loses) VALUES ($1, $2, $3, $4, $5, $6)",
		position, m.ID, m.Checksum, m.Up, m.Down, m.Loses)
	if err != nil {
		return fmt.Errorf("migrate: recording %s: %w", m.ID, err)
	}
	return nil
}

// step runs the script and proves it stayed in the same transaction.
func step(ctx context.Context, conn *sql.Conn, what, script string) error {
	const current = "SELECT pg_catalog.pg_current_xact_id()::text"
	var before, after string
	if in, err := pg.InTx(conn); err != nil || !in {
		return fmt.Errorf("migrate: %s: the connection is not in a transaction (%v)", what, err)
	}
	if err := conn.QueryRowContext(ctx, current).Scan(&before); err != nil {
		return fmt.Errorf("migrate: %s: %w", what, err)
	}
	if err := pg.Exec(ctx, conn, script); err != nil {
		return fmt.Errorf("migrate: %s: %w", what, err)
	}
	// A script may leave a role or settings behind; the next step must not run with them.
	if err := pg.Exec(ctx, conn, "RESET ROLE; RESET ALL"); err != nil {
		return fmt.Errorf("migrate: %s: resetting the session after it: %w", what, err)
	}
	in, err := pg.InTx(conn)
	if err == nil && in {
		err = conn.QueryRowContext(ctx, current).Scan(&after)
	}
	if err != nil || !in || before != after {
		return fmt.Errorf("migrate: %s ended the tool's transaction itself (%v), so part of it may be committed; look at the database before running again", what, err)
	}
	return nil
}

// Run carries out the comparison's downs or ups on the connection, each in a transaction of its own with its
// record, so a failure leaves the chain exact: every step before it is applied, and nothing of the failed one.
// done, when set, is told of each finished step. The caller holds the run's lock and has compared under it.
func Run(ctx context.Context, conn *sql.Conn, c Comparison, done func(step string)) error {
	if c.Kind == Split {
		return fmt.Errorf("migrate: %w: %s", ErrSplit, c.Reason)
	}
	inTx := func(what string, f func() error) error {
		if err := pg.Exec(ctx, conn, "BEGIN"); err != nil {
			return fmt.Errorf("migrate: %s: starting its transaction: %w", what, err)
		}
		defer pg.Rollback(conn)
		if err := f(); err != nil {
			return err
		}
		if err := pg.Exec(ctx, conn, "COMMIT"); err != nil {
			return fmt.Errorf("migrate: %s: committing: %w", what, err)
		}
		if done != nil {
			done(what)
		}
		return nil
	}
	for _, m := range c.Down {
		err := inTx(m.ID+" down", func() error {
			if err := step(ctx, conn, m.ID+" down", m.Down); err != nil {
				return err
			}
			r, err := conn.ExecContext(ctx, "DELETE FROM "+pg.Schema+"."+chainTable+
				" WHERE id = $1 AND position = (SELECT max(position) FROM "+pg.Schema+"."+chainTable+")", m.ID)
			if err != nil {
				return fmt.Errorf("migrate: removing the record of %s: %w", m.ID, err)
			}
			if n, err := r.RowsAffected(); err != nil || n != 1 {
				return fmt.Errorf("migrate: %s is no longer the last recorded migration (rows: %d, %v); its down was rolled back", m.ID, n, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for i, m := range c.Up {
		err := inTx(m.ID+" up", func() error {
			if err := pg.Exec(ctx, conn, chainScript); err != nil {
				return fmt.Errorf("migrate: making the chain's table: %w", err)
			}
			if _, err := pg.TableExists(ctx, conn, chainTable); err != nil {
				return err
			}
			return UpTx(ctx, conn, m, c.Common+i+1)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Up brings a database that is behind up to the carried chain, for an install that keeps its data. It refuses a
// database that is ahead (a down needs a person and a plan: use the reset tool's --migrate) or split, and one
// that holds data but records no chain. Check the environment marker before calling it.
func Up(ctx context.Context, db *sql.DB, carried []Migration, done func(step string)) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("migrate: connecting: %w", err)
	}
	defer conn.Close()
	if err := pg.Lock(ctx, conn); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	defer pg.Unlock(conn)
	c, _, err := CompareDatabase(ctx, conn, carried)
	if err != nil {
		return err
	}
	if c.Kind == Ahead {
		return fmt.Errorf("migrate: the database is ahead by %d migrations, the last being %s; take it down with the reset tool's --migrate, or run the release that carries them", len(c.Down), c.Down[0].ID)
	}
	return Run(ctx, conn, c, done)
}

// CompareDatabase reads the recorded chain and compares it. A database that holds data but records no chain is a
// split: what was applied to it is unknown.
func CompareDatabase(ctx context.Context, q pg.Querier, carried []Migration) (Comparison, []Migration, error) {
	applied, err := Applied(ctx, q)
	if err != nil {
		return Comparison{}, nil, err
	}
	c := Compare(applied, carried)
	if len(applied) == 0 && len(carried) > 0 {
		holds, err := pg.HoldsData(ctx, q)
		if err != nil {
			return Comparison{}, nil, err
		}
		if holds {
			return Comparison{Kind: Split, Reason: "the database holds tables or other objects but records no migrations, so what was applied to it is unknown"}, nil, nil
		}
	}
	return c, applied, nil
}
