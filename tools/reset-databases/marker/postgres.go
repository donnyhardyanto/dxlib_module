package marker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/internal/pg"
)

const pgTable = "environment_marker"

// Postgres keeps the marker as the one row of dxlib_reset.environment_marker.
type Postgres struct {
	// DB is the database; Name names it and its host in messages, without secrets.
	DB   *sql.DB
	Name string
}

var _ Store = (*Postgres)(nil)

// Describe names the database.
func (p *Postgres) Describe() string { return "PostgreSQL " + p.Name }

// Read returns the marker, nil when there is none.
func (p *Postgres) Read(ctx context.Context) (*Marker, error) { return ReadPostgres(ctx, p.DB) }

// ReadPostgres reads the marker through any connection, also inside a transaction.
func ReadPostgres(ctx context.Context, q pg.Querier) (*Marker, error) {
	ok, err := pg.TableExists(ctx, q, pgTable)
	if err != nil || !ok {
		return nil, err
	}
	var m Marker
	err = q.QueryRowContext(ctx, "SELECT environment, written_at, written_by FROM "+pg.Schema+"."+pgTable).
		Scan(&m.Environment, &m.WrittenAt, &m.WrittenBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s.%s: %w", pg.Schema, pgTable, err)
	}
	return &m, nil
}

// HoldsData tells whether the database holds anything outside the framework's schema.
func (p *Postgres) HoldsData(ctx context.Context) (bool, error) { return pg.HoldsData(ctx, p.DB) }

func (p *Postgres) write(ctx context.Context, f func(tx *sql.Tx) (sql.Result, error)) error {
	conn, err := p.DB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", p.Describe(), err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting a transaction on %s: %w", p.Describe(), err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := makeTable(ctx, tx); err != nil {
		return fmt.Errorf("%s: %w", p.Describe(), err)
	}
	r, err := f(tx)
	if err != nil {
		return fmt.Errorf("writing the marker in %s: %w", p.Describe(), err)
	}
	if err := oneRow(r); err != nil {
		return fmt.Errorf("%s: %w", p.Describe(), err)
	}
	return tx.Commit()
}

// ExecQuerier is a connection or a transaction that both reads and writes.
type ExecQuerier interface {
	pg.Querier
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// makeTable makes the marker's table when it is missing, and refuses one someone else made.
func makeTable(ctx context.Context, x ExecQuerier) error {
	for _, s := range []string{
		"CREATE SCHEMA IF NOT EXISTS " + pg.Schema,
		"REVOKE ALL ON SCHEMA " + pg.Schema + " FROM PUBLIC",
		"CREATE TABLE IF NOT EXISTS " + pg.Schema + "." + pgTable + ` (
			only_row    boolean PRIMARY KEY DEFAULT true CHECK (only_row),
			environment text NOT NULL CHECK (environment <> ''),
			written_at  timestamptz NOT NULL,
			written_by  text NOT NULL)`,
	} {
		if _, err := x.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("making the marker's table: %w", err)
		}
	}
	// The schema may have been there before, made by someone else.
	_, err := pg.TableExists(ctx, x, pgTable)
	return err
}

func oneRow(r sql.Result) error {
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("the marker is no longer what was read (rows written: %d, %v); nothing was changed, run again", n, err)
	}
	return nil
}

// CreateIn writes the first marker through a connection inside the transaction its caller holds, and commits
// nothing: the marker lands only when that transaction commits, so a transaction rolled back leaves none.
func CreateIn(ctx context.Context, x ExecQuerier, m Marker) error {
	if err := makeTable(ctx, x); err != nil {
		return err
	}
	r, err := x.ExecContext(ctx, pgInsert, m.Environment, m.WrittenAt, m.WrittenBy)
	if err != nil {
		return fmt.Errorf("writing the marker: %w", err)
	}
	return oneRow(r)
}

const pgInsert = "INSERT INTO " + pg.Schema + "." + pgTable + " (environment, written_at, written_by) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING"

// Create writes the first marker.
func (p *Postgres) Create(ctx context.Context, m Marker) error {
	return p.write(ctx, func(tx *sql.Tx) (sql.Result, error) {
		return tx.ExecContext(ctx, pgInsert, m.Environment, m.WrittenAt, m.WrittenBy)
	})
}

// Change replaces the marker when it still names from.
func (p *Postgres) Change(ctx context.Context, from string, m Marker) error {
	if from == "" {
		return p.Create(ctx, m)
	}
	return p.write(ctx, func(tx *sql.Tx) (sql.Result, error) {
		return tx.ExecContext(ctx, "UPDATE "+pg.Schema+"."+pgTable+" SET environment = $1, written_at = $2, written_by = $3 WHERE environment = $4",
			m.Environment, m.WrittenAt, m.WrittenBy, from)
	})
}
