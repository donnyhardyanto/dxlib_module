package resetdatabases

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/internal/pg"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/marker"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/migrate"
)

// target is one database of the project.
type target struct {
	cfg DatabaseConfig
	db  *sql.DB
	// name is its host, port and database name, never a secret.
	name    string
	carried []migrate.Migration
}

// engine runs the framework once the settings are loaded.
type engine struct {
	cfg *Config
	fw  *Framework
	p   *prepared
	in  *bufio.Reader
	out io.Writer
	now func() time.Time

	run, who, host string

	targets  []*target
	store    files.Store
	external files.Source
	markers  []marker.Store
	checked  files.Checked
	verified map[string]bool

	// afterSchema runs once the databases are committed and before the seed: the glue connects dxlib's
	// databases there and calls OnDefineSetVariables.
	afterSchema func(ctx context.Context) error
}

func newEngine(cfg *Config, p *prepared, in io.Reader, out io.Writer) *engine {
	e := &engine{cfg: cfg, fw: cfg.Framework, p: p, in: bufio.NewReader(in), out: out, now: time.Now, verified: map[string]bool{}}
	e.who, e.host = "unknown", "unknown"
	if u, err := user.Current(); err == nil {
		e.who = u.Username
	}
	if h, err := os.Hostname(); err == nil {
		e.host = h
	}
	e.run = fmt.Sprintf("%s-%d", e.now().UTC().Format("20060102T150405Z"), os.Getpid())
	return e
}

func (e *engine) printf(format string, a ...any) { _, _ = fmt.Fprintf(e.out, format, a...) }

// audit records an event; a run whose plan or answer cannot be recorded does not go on.
func (e *engine) audit(ctx context.Context, kind, detail, fingerprint string) error {
	ev := AuditEvent{Time: e.now().UTC(), Run: e.run, Project: e.cfg.ProjectName, Environment: e.p.effective, Kind: kind, Detail: detail, Fingerprint: fingerprint, User: e.who, Host: e.host}
	f := e.fw.Audit
	if f == nil {
		f = fileAudit(e.auditFile())
	}
	if err := f(ctx, ev); err != nil {
		return fmt.Errorf("recording the %s event in the audit (%w); the run stops, since it cannot be accounted for", kind, err)
	}
	return nil
}

func (e *engine) auditFile() string {
	if e.fw.AuditFile != "" {
		return e.fw.AuditFile
	}
	return e.cfg.ProjectName + "-audit.jsonl"
}

// alarm hands a warning to the project's alarm channels. A failing hook is printed, never hidden, and does not
// turn a refusal into a success.
func (e *engine) alarm(ctx context.Context, kind, store, detail, report string) {
	w := Warning{Time: e.now().UTC(), Project: e.cfg.ProjectName, Environment: e.p.effective, Kind: kind, Store: store, Detail: detail, Report: report}
	if err := e.fw.Alarm(ctx, w); err != nil {
		e.printf("WARNING: the alarm hook failed for the %s warning (%v); tell the people on the alarm channels yourself: %s\n", kind, err, detail)
	}
}

// refuse alarms, audits and returns the refusal.
func (e *engine) refuse(ctx context.Context, r *refusal) error {
	e.alarm(ctx, r.kind, r.store, r.detail, r.report)
	if err := e.audit(ctx, "refused", r.Error(), ""); err != nil {
		e.printf("%v\n", err)
	}
	return r
}

// dbPlan is what the plan holds for one database.
type dbPlan struct {
	t       *target
	state   pg.State
	applied []migrate.Migration
	cmp     migrate.Comparison
}

// plan is what a run will do, read without writing.
type plan struct {
	migrate   bool
	filesMode files.Mode
	notes     []string
	readings  []marker.Reading
	dbs       []dbPlan
	files     *files.Plan
	wanted    map[string]files.Entry
	seedSets  []SeedSet
	// fingerprint changes when anything the plan describes changes in the target.
	fingerprint string
}

func (e *engine) stores(ctx context.Context) ([]marker.Store, error) {
	var out []marker.Store
	for _, t := range e.targets {
		out = append(out, &marker.Postgres{DB: t.db, Name: t.name})
	}
	if e.store != nil {
		out = append(out, &marker.Objects{Store: e.store})
	}
	return append(out, e.markers...), nil
}

// buildPlan reads the target and works out what the run does. It writes nothing.
func (e *engine) buildPlan(ctx context.Context, migrateMode bool, filesMode files.Mode) (*plan, error) {
	pl := &plan{migrate: migrateMode, seedSets: seedSetsFor(e.fw, e.p.effective)}
	stores, err := e.stores(ctx)
	if err != nil {
		return nil, err
	}
	pl.readings, err = marker.Check(ctx, stores, e.p.environment, e.p.table.Effective)
	var mm *marker.MismatchError
	if errors.As(err, &mm) {
		detail := fmt.Sprintf("the settings name %s (counted as %s) and the store's marker names %s", orNone(mm.Want), e.p.effective, mm.Found)
		if mm.Found == "" {
			detail = fmt.Sprintf("the store holds data and carries no environment marker, so it may be any environment; the settings name %s (counted as %s). If it really is that environment, mark it with --set-marker %s", orNone(mm.Want), e.p.effective, e.p.effective)
		}
		return nil, e.refuse(ctx, &refusal{kind: WarnMarkerMismatch, store: mm.Store, detail: detail})
	}
	if err != nil {
		return nil, err
	}

	for _, t := range e.targets {
		dp := dbPlan{t: t}
		conn, err := t.db.Conn(ctx)
		if err != nil {
			return nil, fmt.Errorf("connecting to %s: %w", t.name, err)
		}
		err = pg.ReadOnly(ctx, conn, func() error {
			var err error
			if dp.state, err = pg.ReadState(ctx, conn); err != nil {
				return err
			}
			dp.cmp, dp.applied, err = migrate.CompareDatabase(ctx, conn, t.carried)
			return err
		})
		_ = conn.Close()
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", t.name, err)
		}
		if !migrateMode && dp.state.HoldsData() && !e.p.rule.Wipe {
			return nil, e.refuse(ctx, &refusal{kind: WarnRuleRefused, store: t.name, detail: fmt.Sprintf("a reset clears this database, which holds %d rows in %d tables, and the rules table does not allow a wipe in %s; nothing was written. To keep the data, run with --migrate", dp.state.Rows(), len(dp.state.Tables), e.p.effective)})
		}
		if dp.cmp.Kind == migrate.Split {
			if migrateMode || len(dp.applied) > 0 {
				return nil, e.refuseSplit(ctx, dp)
			}
			// A database made before the framework records no chain. A reset, allowed to wipe it here, clears it
			// whatever was applied, so this is no split for a reset; --migrate still stops on it.
			pl.notes = append(pl.notes, fmt.Sprintf("%s records no migrations (made before the framework, or by hand); the reset clears it whatever was applied.", t.name))
			dp.cmp = migrate.Comparison{Kind: migrate.Behind, Up: t.carried}
		}
		pl.dbs = append(pl.dbs, dp)
	}

	if e.store != nil && !migrateMode {
		if err := e.planFiles(ctx, pl, filesMode); err != nil {
			return nil, err
		}
	}

	h := sha256.New()
	fmt.Fprintf(h, "migrate=%t files=%s\n", pl.migrate, pl.filesMode)
	for _, r := range pl.readings {
		env := ""
		if r.Marker != nil {
			env = r.Marker.Environment
		}
		fmt.Fprintf(h, "marker %s %q\n", r.Store.Describe(), env)
	}
	for _, d := range pl.dbs {
		fmt.Fprintf(h, "db %s %s\n", d.t.name, d.state.Fingerprint)
		for _, m := range d.applied {
			fmt.Fprintf(h, " %s %s\n", m.ID, m.Checksum)
		}
	}
	if pl.files != nil {
		fmt.Fprintf(h, "files %s\n", pl.files.Fingerprint)
	}
	pl.fingerprint = hex.EncodeToString(h.Sum(nil))
	return pl, nil
}

func (e *engine) refuseSplit(ctx context.Context, dp dbPlan) error {
	folder := e.fw.ReportFolder
	if folder == "" {
		folder = "."
	}
	text := migrate.Report(dp.t.name, e.p.effective, dp.applied, dp.t.carried, dp.cmp, e.now().UTC())
	path := filepath.Join(folder, fmt.Sprintf("%s-%s-split-%s.md", e.cfg.ProjectName, dp.t.cfg.NameId, e.now().UTC().Format("20060102T150405Z")))
	r := &refusal{kind: WarnSplitChain, store: dp.t.name, detail: "the database's migration chain and the carried one are split (" + dp.cmp.Reason + "); nothing was changed, and nothing is guessed or forced"}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		// The report holds the migrations' SQL: it goes to this run's output only, never to the alarm channels
		// or the audit, which get the reason and the path.
		r.detail += fmt.Sprintf("; the report could not be written to %s (%v), so it was printed in this run's output only", path, err)
		e.printf("\n==== Split report (not written to %s) ====\n%s\n==== End of the split report ====\n", path, text)
	} else {
		r.report = path
	}
	return e.refuse(ctx, r)
}

// planFiles checks every wanted file at its source and plans the object store.
func (e *engine) planFiles(ctx context.Context, pl *plan, asked files.Mode) error {
	mode := asked
	switch {
	case asked == files.Wipe && !e.p.rule.Wipe:
		return e.refuse(ctx, &refusal{kind: WarnRuleRefused, store: e.store.Describe(), detail: fmt.Sprintf("--files wipe was asked for, and the rules table does not allow a wipe in %s", e.p.effective)})
	case asked == files.Prune && !e.p.rule.Prune:
		return e.refuse(ctx, &refusal{kind: WarnRuleRefused, store: e.store.Describe(), detail: fmt.Sprintf("--files prune was asked for, and the rules table does not allow a prune in %s; use --files relink", e.p.effective)})
	case asked == "" && e.p.rule.Prune:
		mode = files.Prune
	case asked == "":
		mode = files.Relink
		pl.notes = append(pl.notes, fmt.Sprintf("Files: relink, not the default prune, since the rules table does not allow a prune in %s.", e.p.effective))
	}
	pl.filesMode = mode

	pl.wanted = map[string]files.Entry{}
	var wanted []files.Entry
	for _, s := range pl.seedSets {
		for _, en := range e.p.manifests[s.Name].Files {
			if err := e.verify(ctx, en); err != nil {
				var mm *files.MismatchError
				if errors.As(err, &mm) {
					return e.refuse(ctx, &refusal{kind: WarnSHA256Mismatch, store: mm.Source, detail: fmt.Sprintf("the seed set %s: %v; nothing was written", s.Name, err)})
				}
				return fmt.Errorf("checking the seed set %s's file %s: %w", s.Name, en.Name, err)
			}
			if _, ok := pl.wanted[en.SHA256]; !ok {
				pl.wanted[en.SHA256] = en
				wanted = append(wanted, en)
			}
		}
	}
	fp, err := files.BuildPlan(ctx, e.store, e.fw.Files.Prefix, mode, wanted, &e.checked)
	if err != nil {
		return fmt.Errorf("planning the files of %s: %w", e.store.Describe(), err)
	}
	pl.files = &fp
	return nil
}

func (e *engine) source(en files.Entry) files.Source {
	if en.External {
		return e.external
	}
	return files.FS{FS: e.fw.Seed, Label: "the binary's embedded seed"}
}

// verify checks a wanted file at its source once per run.
func (e *engine) verify(ctx context.Context, en files.Entry) error {
	key := en.Name + "\x00" + en.SHA256
	if e.verified[key] {
		return nil
	}
	if err := files.Verify(ctx, e.source(en), en); err != nil {
		return err
	}
	e.verified[key] = true
	return nil
}

// render prints the plan.
func (e *engine) render(pl *plan) {
	w := e.out
	fmt.Fprintf(w, "\n==== Plan: %s ====\n", e.cfg.ProjectName)
	env := e.p.effective
	if e.p.environment != e.p.effective {
		env = fmt.Sprintf("%s (settings name %q)", e.p.effective, e.p.environment)
	}
	mode := "reset: clear each database, apply the carried migrations, load the seed"
	if pl.migrate {
		mode = "migrate: keep the data, move each database's migrations up or down"
	}
	fmt.Fprintf(w, "Environment: %s\nMode: %s\nRules for %s: automatic_reset %t, skip_confirmation %t, wipe %t, prune %t\n", env, mode, e.p.effective, e.p.rule.AutomaticReset, e.p.rule.SkipConfirmation, e.p.rule.Wipe, e.p.rule.Prune)
	fmt.Fprintln(w, "Stores:")
	for _, r := range pl.readings {
		m := "no marker yet (empty; it gets " + e.p.effective + ")"
		if r.Marker != nil {
			m = "marker " + r.Marker.Environment
		}
		fmt.Fprintf(w, "  - %s: %s\n", r.Store.Describe(), m)
	}
	for _, n := range append(append([]string{}, e.p.notes...), pl.notes...) {
		fmt.Fprintf(w, "Note: %s\n", n)
	}

	var rowsLost, tablesLost int64
	var irreversible []string
	step := 0
	next := func(format string, a ...any) {
		step++
		fmt.Fprintf(w, "%d. %s\n", step, fmt.Sprintf(format, a...))
	}
	fmt.Fprintln(w, "Operations, in order:")
	for _, r := range pl.readings {
		if r.Marker == nil {
			next("write the environment marker %s to %s", e.p.effective, r.Store.Describe())
		}
	}
	for _, d := range pl.dbs {
		if pl.migrate {
			switch d.cmp.Kind {
			case "same":
				next("%s: migrations already at %s; nothing to do", d.t.name, lastID(d.applied))
			default:
				for _, m := range d.cmp.Down {
					loses := "loses no data"
					if m.Loses != "" {
						loses = "LOSES DATA: " + m.Loses
						irreversible = append(irreversible, fmt.Sprintf("%s: down %s loses %s", d.t.name, m.ID, m.Loses))
					}
					next("%s: down %s (%s)", d.t.name, m.ID, loses)
				}
				for _, m := range d.cmp.Up {
					next("%s: up %s", d.t.name, m.ID)
				}
			}
			continue
		}
		rows := d.state.Rows()
		rowsLost += rows
		tablesLost += int64(len(d.state.Tables))
		next("%s: clear %d tables (%d rows), %d relations, %d routines, %d large objects; forget the recorded chain of %d migrations", d.t.name, len(d.state.Tables), rows, d.state.Relations, d.state.Routines, d.state.LargeObjects, len(d.applied))
		for _, t := range d.state.Tables {
			if t.Rows > 0 {
				fmt.Fprintf(w, "     %s.%s: %d rows lost\n", t.Schema, t.Name, t.Rows)
			}
		}
		if d.state.HoldsData() {
			irreversible = append(irreversible, fmt.Sprintf("%s: %d rows in %d tables are deleted", d.t.name, rows, len(d.state.Tables)))
		}
		if x := d.state.Extensions; len(x) > 0 {
			names, where := make([]string, len(x)), make([]string, len(x))
			for i, ext := range x {
				names[i], where[i] = ext.Name, fmt.Sprintf("%s (in %s)", ext.Name, ext.Schema)
			}
			next("%s: drop the extensions %s with the schemas that hold them; the carried migrations must create them again", d.t.name, strings.Join(where, ", "))
			irreversible = append(irreversible, fmt.Sprintf("%s: the extensions %s are dropped", d.t.name, strings.Join(names, ", ")))
		}
		next("%s: apply %d migrations, %s", d.t.name, len(d.t.carried), chainRange(d.t.carried))
	}
	if pl.files != nil {
		f := pl.files
		if len(f.Delete) > 0 {
			next("files in %s (%s): delete %d objects, %d bytes", f.Store, f.Mode, len(f.Delete), files.Bytes(f.Delete))
			irreversible = append(irreversible, fmt.Sprintf("%s: %d objects (%d bytes) are deleted", f.Store, len(f.Delete), files.Bytes(f.Delete)))
		}
		next("files in %s (%s): keep and relink %d (%d bytes), upload %d (%d bytes), replace %d damaged (%d bytes); %d objects (%d bytes) left as they are", f.Store, f.Mode, len(f.Keep), files.Bytes(f.Keep), len(f.Upload), files.Bytes(f.Upload), len(f.Replace), files.Bytes(f.Replace), f.Untouched, f.UntouchedBytes)
		for _, it := range f.Replace {
			fmt.Fprintf(w, "     %s (%s): stored content differs from its sha256; replaced and warned\n", it.Key, it.Entry.Name)
		}
	}
	if !pl.migrate {
		if e.cfg.OnDefineSetVariables != nil {
			next("the project's OnDefineSetVariables")
		}
		for _, s := range pl.seedSets {
			n := len(e.p.manifests[s.Name].Files)
			next("seed set %s (%d files)", s.Name, n)
		}
		if e.cfg.OnSeed != nil {
			next("the project's OnSeed")
		}
	}
	if step == 0 {
		fmt.Fprintln(w, "  (nothing)")
	}
	fmt.Fprintln(w, "Totals:")
	if !pl.migrate {
		fmt.Fprintf(w, "  rows lost: %d in %d tables\n", rowsLost, tablesLost)
	}
	if pl.files != nil {
		fmt.Fprintf(w, "  objects deleted: %d (%d bytes); uploaded: %d (%d bytes); replaced: %d (%d bytes)\n", len(pl.files.Delete), files.Bytes(pl.files.Delete), len(pl.files.Upload), files.Bytes(pl.files.Upload), len(pl.files.Replace), files.Bytes(pl.files.Replace))
	}
	if len(irreversible) == 0 {
		fmt.Fprintln(w, "Irreversible: nothing")
	} else {
		fmt.Fprintf(w, "IRREVERSIBLE: %s\n", strings.Join(irreversible, "; "))
	}
	fmt.Fprintf(w, "Plan fingerprint: %s\n\n", pl.fingerprint)
}

func lastID(ms []migrate.Migration) string {
	if len(ms) == 0 {
		return "(none)"
	}
	return ms[len(ms)-1].ID
}

func chainRange(ms []migrate.Migration) string {
	if len(ms) == 0 {
		return "(none carried)"
	}
	return ms[0].ID + " to " + ms[len(ms)-1].ID
}

// summary is the plan in one line, for the audit.
func (pl *plan) summary(e *engine) string {
	var b strings.Builder
	fmt.Fprintf(&b, "migrate=%t", pl.migrate)
	for _, d := range pl.dbs {
		fmt.Fprintf(&b, "; %s rows=%d tables=%d extensions=%d chain=%s/%s up=%d down=%d", d.t.name, d.state.Rows(), len(d.state.Tables), len(d.state.Extensions), d.cmp.Kind, lastID(d.applied), len(d.cmp.Up), len(d.cmp.Down))
	}
	if pl.files != nil {
		fmt.Fprintf(&b, "; files %s delete=%d upload=%d replace=%d keep=%d", pl.filesMode, len(pl.files.Delete), len(pl.files.Upload), len(pl.files.Replace), len(pl.files.Keep))
	}
	for _, s := range pl.seedSets {
		fmt.Fprintf(&b, "; seed %s", s.Name)
	}
	return b.String()
}

func (e *engine) readLine(prompt string) (string, error) {
	e.printf("%s", prompt)
	s, err := e.in.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && s != "") {
		return "", fmt.Errorf("reading the answer from stdin: %w", err)
	}
	return strings.TrimSpace(s), nil
}

// run plans, asks and carries the run out.
func (e *engine) runOnce(ctx context.Context) error {
	if e.p.opts.setMarker != "" {
		return e.setMarker(ctx)
	}
	migrateMode, filesMode := e.p.opts.migrate, e.p.opts.filesMode
	pl, err := e.buildPlan(ctx, migrateMode, filesMode)
	if err != nil {
		return err
	}
	for {
		e.render(pl)
		if err := e.audit(ctx, "plan", pl.summary(e), pl.fingerprint); err != nil {
			return err
		}
		if e.p.opts.plan {
			return errPlanOnly
		}
		if e.p.opts.skip {
			if err := e.audit(ctx, "skip", "the confirmation was skipped (--skip-confirmation)", pl.fingerprint); err != nil {
				return err
			}
		} else {
			answer, err := e.readLine("Go ahead (g), stop (s), or change an option (c)? ")
			if err != nil {
				return err
			}
			switch strings.ToLower(answer) {
			case "g", "go":
			case "s", "stop", "":
				if err := e.audit(ctx, "answer", "stop", pl.fingerprint); err != nil {
					return err
				}
				return errStopped
			case "c", "change":
				migrateMode, filesMode, err = e.change(migrateMode, filesMode)
				if err != nil {
					return err
				}
				if pl, err = e.buildPlan(ctx, migrateMode, filesMode); err != nil {
					return err
				}
				continue
			default:
				e.printf("%q is not an answer; type g, s or c.\n", answer)
				continue
			}
			if err := promptKeys(e.in, e.out, e.cfg.ConfirmationKey1, e.cfg.ConfirmationKey2); err != nil {
				_ = e.audit(ctx, "answer", "wrong confirmation keys: "+err.Error(), pl.fingerprint)
				return err
			}
		}
		again, err := e.buildPlan(ctx, migrateMode, filesMode)
		if err != nil {
			return err
		}
		if again.fingerprint != pl.fingerprint {
			e.printf("The target changed between the plan and the go-ahead; here is the plan again.\n")
			if err := e.audit(ctx, "answer", "target changed after the go-ahead; plan shown again", again.fingerprint); err != nil {
				return err
			}
			pl = again
			if e.p.opts.skip {
				return errors.New("the target changed while the plan was made again; nothing was written. Run again once whatever writes to it has stopped")
			}
			continue
		}
		if !e.p.opts.skip {
			if err := e.audit(ctx, "answer", "go ahead, with the confirmation keys", pl.fingerprint); err != nil {
				return err
			}
		}
		if err := e.execute(ctx, pl); err != nil {
			_ = e.audit(ctx, "failed", err.Error(), pl.fingerprint)
			return err
		}
		return e.audit(ctx, "done", pl.summary(e), pl.fingerprint)
	}
}

func (e *engine) change(migrateMode bool, filesMode files.Mode) (bool, files.Mode, error) {
	e.printf("Options: 1) mode is %s (switch between reset and migrate)  2) files is %s (wipe, relink or prune)\n", map[bool]string{true: "migrate", false: "reset"}[migrateMode], orDefault(string(filesMode)))
	a, err := e.readLine("Which option (1 or 2), and for 2 the new value, e.g. \"2 relink\"? ")
	if err != nil {
		return migrateMode, filesMode, err
	}
	f := strings.Fields(a)
	switch {
	case len(f) == 1 && f[0] == "1":
		migrateMode = !migrateMode
		if migrateMode {
			filesMode = ""
		}
	case len(f) == 2 && f[0] == "2" && !migrateMode:
		m, err := files.ParseMode(f[1])
		if err != nil {
			e.printf("%v; nothing changed.\n", err)
			return migrateMode, filesMode, nil
		}
		filesMode = m
	default:
		e.printf("%q changes nothing (files apply to a reset only).\n", a)
	}
	return migrateMode, filesMode, nil
}

func orDefault(s string) string {
	if s == "" {
		return "the default"
	}
	return s
}
