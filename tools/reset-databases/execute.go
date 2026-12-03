package resetdatabases

import (
	"context"
	"database/sql"
	"fmt"
	"io"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/internal/pg"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/marker"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/migrate"
)

func (e *engine) newMarker() marker.Marker {
	return marker.Marker{Environment: e.p.effective, WrittenAt: e.now().UTC(), WrittenBy: e.who + "@" + e.host}
}

func sameChain(a, b []migrate.Migration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Checksum != b[i].Checksum {
			return false
		}
	}
	return true
}

// execute carries the plan out under the run's lock on every database.
func (e *engine) execute(ctx context.Context, pl *plan) error {
	conns := make([]*sql.Conn, len(pl.dbs))
	defer func() {
		for _, c := range conns {
			if c != nil {
				pg.Unlock(c)
				_ = c.Close()
			}
		}
	}()
	for i, d := range pl.dbs {
		c, err := d.t.db.Conn(ctx)
		if err != nil {
			return fmt.Errorf("connecting to %s: %w", d.t.name, err)
		}
		conns[i] = c
		if err := pg.Lock(ctx, c); err != nil {
			return fmt.Errorf("%s: %w", d.t.name, err)
		}
	}

	if pl.migrate {
		for i, d := range pl.dbs {
			c := conns[i]
			cmp, applied, err := migrate.CompareDatabase(ctx, c, d.t.carried)
			if err != nil {
				return fmt.Errorf("reading %s under the lock: %w", d.t.name, err)
			}
			if !sameChain(applied, d.applied) || cmp.Kind != d.cmp.Kind {
				return fmt.Errorf("%s: its migrations changed after the plan (now %s at %s); nothing more was written. Run again to see the new plan", d.t.name, cmp.Kind, lastID(applied))
			}
			if r, ok := pl.readingOf(d.t); ok && r.Marker == nil {
				if err := r.Store.Create(ctx, e.newMarker()); err != nil {
					return fmt.Errorf("writing the first environment marker to %s: %w", r.Store.Describe(), err)
				}
				e.printf("Marker %s written to %s.\n", e.p.effective, r.Store.Describe())
			}
			if err := migrate.Run(ctx, c, cmp, func(s string) { e.printf("%s: %s done\n", d.t.name, s) }); err != nil {
				return fmt.Errorf("%s: %w", d.t.name, err)
			}
		}
		return e.writeOtherMarkers(ctx, pl)
	}

	if err := e.resetDatabases(ctx, pl, conns); err != nil {
		return err
	}
	if err := e.writeOtherMarkers(ctx, pl); err != nil {
		return err
	}
	if pl.files != nil {
		if err := e.applyFiles(ctx, pl); err != nil {
			return err
		}
	}
	if e.afterSchema != nil {
		if err := e.afterSchema(ctx); err != nil {
			return err
		}
	} else if e.cfg.OnDefineSetVariables != nil {
		if err := e.cfg.OnDefineSetVariables(); err != nil {
			return fmt.Errorf("the project's OnDefineSetVariables: %w", err)
		}
	}
	return e.seed(ctx, pl)
}

// readingOf is the plan's reading of the target's own marker.
func (pl *plan) readingOf(t *target) (marker.Reading, bool) {
	for _, r := range pl.readings {
		if p, ok := r.Store.(*marker.Postgres); ok && p.DB == t.db {
			return r, true
		}
	}
	return marker.Reading{}, false
}

// writeOtherMarkers writes the first marker of every store that is not one of the databases (the object store,
// Valkey, the project's own), once the databases are done and before any file is written: a reset refused or
// rolled back leaves none of them, and a store that gets data has its marker first.
func (e *engine) writeOtherMarkers(ctx context.Context, pl *plan) error {
	for _, r := range pl.readings {
		if r.Marker != nil || e.isTarget(r.Store) {
			continue
		}
		if err := r.Store.Create(ctx, e.newMarker()); err != nil {
			return fmt.Errorf("writing the first environment marker to %s (the databases are committed already; run again to finish): %w", r.Store.Describe(), err)
		}
		e.printf("Marker %s written to %s.\n", e.p.effective, r.Store.Describe())
	}
	return nil
}

func (e *engine) isTarget(s marker.Store) bool {
	p, ok := s.(*marker.Postgres)
	if !ok {
		return false
	}
	for _, t := range e.targets {
		if p.DB == t.db {
			return true
		}
	}
	return false
}

// resetDatabases clears each database and applies the carried chain, each in one transaction that holds every
// table's lock; all are committed together at the end, once every one has succeeded. The transactions read
// committed data at each statement, so the recheck made once the locks are held sees every commit made while the
// reset waited for them; a snapshot taken before the wait would miss those, and the reset would clear rows the plan
// never showed.
func (e *engine) resetDatabases(ctx context.Context, pl *plan, conns []*sql.Conn) error {
	var begun []*sql.Conn
	marked := make([]bool, len(pl.dbs))
	rollback := func() {
		for _, c := range begun {
			pg.Rollback(c)
		}
	}
	for i, d := range pl.dbs {
		c := conns[i]
		if err := pg.Exec(ctx, c, "BEGIN ISOLATION LEVEL READ COMMITTED"); err != nil {
			rollback()
			return fmt.Errorf("%s: starting the transaction: %w", d.t.name, err)
		}
		begun = append(begun, c)
		var err error
		marked[i], err = e.resetOne(ctx, pl, d, c)
		if err != nil {
			rollback()
			return fmt.Errorf("%s: %w; every database was rolled back, nothing was written", d.t.name, err)
		}
		e.printf("%s: cleared and %d migrations applied (not committed yet).\n", d.t.name, len(d.t.carried))
	}
	for i, c := range begun {
		if err := pg.Exec(ctx, c, "COMMIT"); err != nil {
			for _, rest := range begun[i+1:] {
				pg.Rollback(rest)
			}
			committed := make([]string, 0, i)
			for _, d := range pl.dbs[:i] {
				committed = append(committed, d.t.name)
			}
			return fmt.Errorf("committing %s failed (%w); committed before it: %v; the others were rolled back. Run the reset again to bring them together", pl.dbs[i].t.name, err, committed)
		}
		e.printf("%s: committed.\n", pl.dbs[i].t.name)
		if marked[i] {
			e.printf("Marker %s written to PostgreSQL %s, in the same transaction.\n", e.p.effective, pl.dbs[i].t.name)
		}
	}
	return nil
}

// resetOne rechecks the plan under the locks, writes the database's first marker when the plan saw none, clears
// the database and applies the carried chain, all in the transaction its caller holds. It tells whether it wrote
// the marker.
func (e *engine) resetOne(ctx context.Context, pl *plan, d dbPlan, c *sql.Conn) (bool, error) {
	if err := pg.LockTables(ctx, c); err != nil {
		return false, err
	}
	st, err := pg.ReadState(ctx, c)
	if err != nil {
		return false, err
	}
	if st.Fingerprint != d.state.Fingerprint {
		return false, fmt.Errorf("it was written to after the plan (now %d rows in %d tables, %d extensions; the plan saw %d in %d, %d extensions); run again to see the new plan", st.Rows(), len(st.Tables), len(st.Extensions), d.state.Rows(), len(d.state.Tables), len(d.state.Extensions))
	}
	applied, err := migrate.Applied(ctx, c)
	if err != nil {
		return false, err
	}
	if !sameChain(applied, d.applied) {
		return false, fmt.Errorf("its recorded migrations changed after the plan (now at %s)", lastID(applied))
	}
	m, err := marker.ReadPostgres(ctx, c)
	if err != nil {
		return false, err
	}
	reading, _ := pl.readingOf(d.t)
	write := false
	switch {
	case reading.Marker == nil && m != nil:
		return false, fmt.Errorf("an environment marker (%s) was written to it after the plan; run again to see the new plan", m.Environment)
	case reading.Marker == nil:
		if err := marker.CreateIn(ctx, c, e.newMarker()); err != nil {
			return false, fmt.Errorf("writing its first environment marker: %w", err)
		}
		write = true
	case m == nil || e.p.table.Effective(m.Environment) != e.p.effective:
		found := "none"
		if m != nil {
			found = m.Environment
		}
		return false, fmt.Errorf("its environment marker is %s inside the transaction, not %s", found, e.p.effective)
	}
	if err := pg.Clear(ctx, c); err != nil {
		return false, err
	}
	if err := migrate.Clear(ctx, c); err != nil {
		return false, err
	}
	for i, mg := range d.t.carried {
		if err := migrate.UpTx(ctx, c, mg, i+1); err != nil {
			return false, err
		}
	}
	return write, nil
}

func (e *engine) applyFiles(ctx context.Context, pl *plan) error {
	for _, it := range pl.files.Replace {
		e.alarm(ctx, WarnObjectReplaced, pl.files.Store, fmt.Sprintf("the stored object %s (%s) no longer matched its sha256 and is replaced", it.Key, it.Entry.Name), "")
	}
	open := func(ctx context.Context, en files.Entry) (io.ReadCloser, string, error) {
		src := e.source(en)
		rc, err := src.Open(ctx, en.Name)
		return rc, src.Describe(), err
	}
	err := files.Apply(ctx, e.store, *pl.files, open, func(op, key string) { e.printf("files: %s %s\n", op, key) })
	if err != nil {
		return fmt.Errorf("the files of %s (the databases are committed already; run again to finish the files): %w", pl.files.Store, err)
	}
	return nil
}

func (e *engine) seed(ctx context.Context, pl *plan) error {
	dbs := map[string]*sql.DB{}
	for _, t := range e.targets {
		dbs[t.cfg.NameId] = t.db
	}
	prefix := ""
	if e.fw.Files != nil {
		prefix = e.fw.Files.Prefix
	}
	for _, s := range pl.seedSets {
		if s.Seed == nil {
			continue
		}
		byName := map[string]files.Entry{}
		for _, en := range e.p.manifests[s.Name].Files {
			byName[en.Name] = en
		}
		e.printf("Seed set %s... ", s.Name)
		if err := s.Seed(ctx, &SeedContext{Environment: e.p.effective, Databases: dbs, Files: byName, FilesPrefix: prefix}); err != nil {
			return fmt.Errorf("the seed set %s (the schema is committed; fix the seed and run again): %w", s.Name, err)
		}
		e.printf("done\n")
	}
	if e.cfg.OnSeed != nil {
		if err := e.cfg.OnSeed(); err != nil {
			return fmt.Errorf("the project's OnSeed: %w", err)
		}
	}
	return nil
}

// setMarker changes every store's marker to the settings' environment, on purpose: with the keys, alarmed and
// audited.
func (e *engine) setMarker(ctx context.Context) error {
	stores, err := e.stores(ctx)
	if err != nil {
		return err
	}
	type change struct {
		s    marker.Store
		from string
	}
	var changes []change
	e.printf("\n==== Change the environment marker: %s ====\n", e.cfg.ProjectName)
	for _, s := range stores {
		m, err := s.Read(ctx)
		if err != nil {
			return fmt.Errorf("reading the environment marker of %s: %w", s.Describe(), err)
		}
		from := ""
		if m != nil {
			from = m.Environment
		}
		if from == e.p.opts.setMarker {
			e.printf("  - %s: already %s\n", s.Describe(), from)
			continue
		}
		e.printf("  - %s: %s -> %s\n", s.Describe(), orNone(from), e.p.opts.setMarker)
		changes = append(changes, change{s, from})
	}
	if len(changes) == 0 {
		e.printf("Every marker already names %s; nothing to change.\n", e.p.opts.setMarker)
		return nil
	}
	if err := e.audit(ctx, "plan", fmt.Sprintf("change %d markers to %s", len(changes), e.p.opts.setMarker), ""); err != nil {
		return err
	}
	if err := promptKeys(e.in, e.out, e.cfg.ConfirmationKey1, e.cfg.ConfirmationKey2); err != nil {
		_ = e.audit(ctx, "answer", "wrong confirmation keys: "+err.Error(), "")
		return err
	}
	if err := e.audit(ctx, "answer", "go ahead, with the confirmation keys", ""); err != nil {
		return err
	}
	for _, c := range changes {
		if err := c.s.Change(ctx, c.from, e.newMarker()); err != nil {
			return fmt.Errorf("changing the marker of %s: %w", c.s.Describe(), err)
		}
		detail := fmt.Sprintf("the environment marker of %s was changed from %s to %s by %s@%s", c.s.Describe(), orNone(c.from), e.p.opts.setMarker, e.who, e.host)
		e.alarm(ctx, WarnMarkerChanged, c.s.Describe(), detail, "")
		if err := e.audit(ctx, "marker", detail, ""); err != nil {
			return err
		}
		e.printf("%s\n", detail)
	}
	return nil
}
