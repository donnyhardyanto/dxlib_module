package resetdatabases

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/migrate"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/rules"
)

// options are the command-line options of a framework run.
type options struct {
	// plan prints the plan and exits; nothing is written.
	plan bool
	// skip skips the confirmation keys, where the rules table allows it.
	skip bool
	// migrate keeps the data and moves each database's migrations up or down instead of resetting it.
	migrate bool
	// filesMode is what is done with the stored files; "" is the default (prune, or relink where prune is not
	// allowed).
	filesMode files.Mode
	// setMarker changes every store's environment marker to this name, on purpose.
	setMarker string
	// version prints what the binary carries and exits.
	version bool
}

// prepared is everything a run knows before it connects to anything.
type prepared struct {
	opts options
	// environment is the name the settings give; effective is the table's name for it (production when unknown).
	environment, effective string
	envSource              string
	table                  rules.Table
	rule                   rules.Rule
	// notes are printed before the plan: settings that are ignored or that change the run.
	notes []string
	// manifests are the seed sets' parsed manifests, by set name.
	manifests map[string]files.Manifest
	// carried are each database's carried migrations, by NameId.
	carried map[string][]migrate.Migration
}

// refusal is a stop that the alarm hears of.
type refusal struct {
	kind   string
	store  string
	detail string
	report string
}

func (r *refusal) Error() string {
	s := "refused (" + r.kind + ")"
	if r.store != "" {
		s += " on " + r.store
	}
	s += ": " + r.detail
	if r.report != "" {
		s += "; report written to " + r.report
	}
	return s
}

// The ends of a run that change nothing and are not failures.
var (
	errPlanOnly = errors.New("the plan was printed and nothing was changed (--plan)")
	errStopped  = errors.New("stopped at the plan; nothing was changed")
	errVersion  = errors.New("version printed")
)

// environmentVariable is where the environment's name is read from when Framework.Environment is empty.
func environmentVariable(cfg *Config) string {
	if cfg.EnvVarPrefix == "" {
		return "RESET_ENVIRONMENT"
	}
	return cfg.EnvVarPrefix + "_ENVIRONMENT"
}

func parseOptions(args []string, out io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("reset", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.BoolVar(&o.plan, "plan", false, "print the plan and exit; nothing is written")
	fs.BoolVar(&o.skip, "skip-confirmation", false, "skip the confirmation keys (only where the rules table allows it; for automated tests)")
	fs.BoolVar(&o.migrate, "migrate", false, "keep the data: move each database's migrations up or down instead of resetting it")
	mode := fs.String("files", "", "what to do with the stored files: wipe, relink or prune (default prune, or relink where prune is not allowed)")
	fs.StringVar(&o.setMarker, "set-marker", "", "change every store's environment marker to this environment, with the confirmation keys and an audit record")
	fs.BoolVar(&o.version, "version", false, "print the release, the seed version and the sha256 of the embedded seed, and exit")
	if err := fs.Parse(args); err != nil {
		return o, fmt.Errorf("reading the command line %q: %w", strings.Join(args, " "), err)
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("reading the command line: %q is not an option; run with -h for the options", fs.Arg(0))
	}
	if *mode != "" {
		m, err := files.ParseMode(*mode)
		if err != nil {
			return o, fmt.Errorf("reading --files: %w", err)
		}
		o.filesMode = m
	}
	if o.migrate && o.filesMode != "" {
		return o, errors.New("--files goes with a reset; --migrate keeps the data and leaves the stored files as they are")
	}
	if o.setMarker != "" && (o.migrate || o.filesMode != "" || o.plan) {
		return o, errors.New("--set-marker runs alone: it changes the markers and nothing else")
	}
	return o, nil
}

// prepare reads the options, the settings and the rules table. It connects to nothing, so every refusal here
// comes before anything is read from or written to a store.
func prepare(cfg *Config, args []string, getenv func(string) string, out io.Writer) (*prepared, error) {
	fw := cfg.Framework
	p := &prepared{manifests: map[string]files.Manifest{}, carried: map[string][]migrate.Migration{}}

	opts, err := parseOptions(args, out)
	if err != nil {
		return nil, err
	}
	p.opts = opts

	p.table = rules.Default()
	if fw.Rules != nil {
		if p.table, err = rules.Parse(fw.Rules); err != nil {
			return nil, fmt.Errorf("reading the project's rules table: %w", err)
		}
	}

	p.environment, p.envSource = strings.TrimSpace(fw.Environment), "Framework.Environment"
	if p.environment == "" {
		p.envSource = environmentVariable(cfg)
		p.environment = strings.TrimSpace(getenv(p.envSource))
	}
	p.effective = p.table.Effective(p.environment)
	p.rule = p.table.For(p.effective)
	switch {
	case p.environment == "":
		p.notes = append(p.notes, fmt.Sprintf("No environment is named (%s is empty), so the run counts as %s.", p.envSource, rules.Production))
	case !p.table.Known(p.environment):
		p.notes = append(p.notes, fmt.Sprintf("The environment %q (from %s) is not in the rules table (%s), so the run counts as %s.", p.environment, p.envSource, strings.Join(p.table.Names(), ", "), rules.Production))
	}

	// The switches of the tool before the framework mean nothing here: the environment and the rules table decide.
	for _, v := range []string{"_IS_DEV", "_RESET_DELETE_AND_CREATE_DB", "_RESET_BYPASS_CONFIRMATION"} {
		name := cfg.EnvVarPrefix + v
		if getenv(name) != "" {
			p.notes = append(p.notes, fmt.Sprintf("%s is set and ignored: with the framework the environment (%s) and the rules table decide; skip the confirmation with --skip-confirmation.", name, p.envSource))
		}
	}

	if err := validate(cfg, p); err != nil {
		return nil, err
	}

	if opts.skip && opts.setMarker != "" {
		return p, &refusal{kind: WarnSkipRefused, detail: "--set-marker always asks for the confirmation keys; --skip-confirmation cannot go with it"}
	}
	if opts.skip && !opts.plan && !opts.version && !(p.rule.SkipConfirmation && p.rule.AutomaticReset) {
		return p, &refusal{kind: WarnSkipRefused, detail: fmt.Sprintf("--skip-confirmation was asked for, and the rules table does not allow it in %s (skip_confirmation %t, automatic_reset %t); nothing was read or written. Run without it and enter the confirmation keys", p.effective, p.rule.SkipConfirmation, p.rule.AutomaticReset)}
	}
	if opts.setMarker != "" {
		if !p.table.Known(opts.setMarker) {
			return nil, fmt.Errorf("--set-marker %q: not an environment of the rules table (%s)", opts.setMarker, strings.Join(p.table.Names(), ", "))
		}
		if opts.setMarker != p.effective {
			return nil, fmt.Errorf("--set-marker %q differs from the environment the settings name (%q from %s); set the settings to %q first, so they and the markers agree afterwards", opts.setMarker, p.environment, p.envSource, opts.setMarker)
		}
	}
	return p, nil
}

// validate checks the project's configuration as data.
func validate(cfg *Config, p *prepared) error {
	fw := cfg.Framework
	var problems []string
	if fw.Alarm == nil {
		problems = append(problems, "Framework.Alarm is not set: every refusal and warning must reach the project's alarm channels")
	}
	if strings.TrimSpace(cfg.ConfirmationKey1) == "" || strings.TrimSpace(cfg.ConfirmationKey2) == "" {
		problems = append(problems, "ConfirmationKey1 and ConfirmationKey2 must both be set")
	}
	if cfg.ProjectName == "" {
		problems = append(problems, "ProjectName is not set")
	}
	seen := map[string]bool{}
	for _, d := range cfg.Databases {
		if d.NameId == "" {
			problems = append(problems, "a database has no NameId")
			continue
		}
		if seen[d.NameId] {
			problems = append(problems, fmt.Sprintf("the database %s is listed twice", d.NameId))
		}
		seen[d.NameId] = true
		if d.Migrations == nil {
			problems = append(problems, fmt.Sprintf("the database %s has no Migrations: with the framework its schema comes from its migrations (put the DDL in 0001_*.up.sql)", d.NameId))
			continue
		}
		chain, err := migrate.Load(d.Migrations)
		if err != nil {
			problems = append(problems, fmt.Sprintf("the migrations of %s: %v", d.NameId, err))
			continue
		}
		p.carried[d.NameId] = chain
	}
	names := map[string]bool{}
	for _, s := range fw.SeedSets {
		if s.Name == "" || names[s.Name] {
			problems = append(problems, fmt.Sprintf("a seed set has no name, or its name %q is used twice", s.Name))
		}
		names[s.Name] = true
		if len(s.Environments) == 0 {
			problems = append(problems, fmt.Sprintf("the seed set %s names no environment", s.Name))
		}
		for _, e := range s.Environments {
			if !p.table.Known(e) {
				problems = append(problems, fmt.Sprintf("the seed set %s names the environment %q, which is not in the rules table (%s)", s.Name, e, strings.Join(p.table.Names(), ", ")))
			}
		}
		if s.Manifest == nil {
			continue
		}
		m, err := files.ParseManifest(s.Manifest)
		if err != nil {
			problems = append(problems, fmt.Sprintf("the manifest of the seed set %s: %v", s.Name, err))
			continue
		}
		p.manifests[s.Name] = m
		if len(m.Files) > 0 && fw.Files == nil {
			problems = append(problems, fmt.Sprintf("the seed set %s lists files, and Framework.Files names no object store", s.Name))
		}
		for _, e := range m.Files {
			if e.External && (fw.Files == nil || fw.Files.External == nil) {
				problems = append(problems, fmt.Sprintf("the seed set %s lists %s as external, and Framework.Files.External names no outside source", s.Name, e.Name))
			}
			if !e.External && fw.Seed == nil {
				problems = append(problems, fmt.Sprintf("the seed set %s lists %s as embedded, and Framework.Seed is not set", s.Name, e.Name))
			}
		}
	}
	if fw.Files != nil && fw.Files.Store == nil {
		problems = append(problems, "Framework.Files is set without its Store")
	}
	if len(problems) > 0 {
		return fmt.Errorf("the reset tool's configuration is not usable:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

// seedSetsFor returns the seed sets that run in the environment, in their order.
func seedSetsFor(fw *Framework, effective string) []SeedSet {
	var out []SeedSet
	for _, s := range fw.SeedSets {
		for _, e := range s.Environments {
			if e == effective {
				out = append(out, s)
				break
			}
		}
	}
	return out
}
