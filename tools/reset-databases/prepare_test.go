package resetdatabases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
)

// chainFS is a carried chain of n migrations, each making one table t<i>; the last one's down loses data when
// losesLast is set.
func chainFS(n int, losesLast bool) fstest.MapFS {
	m := fstest.MapFS{}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("%04d_t", i)
		m[id+".up.sql"] = &fstest.MapFile{Data: []byte(fmt.Sprintf("CREATE TABLE t%d (id integer PRIMARY KEY, v text);", i))}
		// A down that loses nothing keeps the rows under another name; the loader refuses a "no" over a DROP.
		down := fmt.Sprintf("-- loses-data: no\nALTER TABLE t%d RENAME TO t%d_down;", i, i)
		if losesLast && i == n {
			down = fmt.Sprintf("-- loses-data: every row of t%d\nDROP TABLE t%d;", i, i)
		}
		m[id+".down.sql"] = &fstest.MapFile{Data: []byte(down)}
	}
	return m
}

func entryOf(name string, data []byte, external bool) files.Entry {
	s := sha256.Sum256(data)
	return files.Entry{Name: name, SHA256: hex.EncodeToString(s[:]), Size: int64(len(data)), External: external}
}

type recorder struct {
	warnings []Warning
	events   []AuditEvent
	// onAudit, when set, runs at each audit event: a test changes the target there, at a known step of the run.
	onAudit func(AuditEvent)
}

func (r *recorder) alarm(_ context.Context, w Warning) error {
	r.warnings = append(r.warnings, w)
	return nil
}
func (r *recorder) audit(_ context.Context, e AuditEvent) error {
	r.events = append(r.events, e)
	if r.onAudit != nil {
		r.onAudit(e)
	}
	return nil
}

func (r *recorder) kinds() (w []string) {
	for _, x := range r.warnings {
		w = append(w, x.Kind)
	}
	return w
}

func (r *recorder) auditKinds() (k []string) {
	for _, x := range r.events {
		k = append(k, x.Kind)
	}
	return k
}

func testConfig(env string, rec *recorder) *Config {
	return &Config{
		ProjectName:      "example",
		ConfirmationKey1: "k1",
		ConfirmationKey2: "k2",
		EnvVarPrefix:     "EXAMPLE",
		Databases:        []DatabaseConfig{{NameId: "app", Migrations: chainFS(2, false)}},
		Framework: &Framework{
			Environment: env,
			Alarm:       rec.alarm,
			Audit:       rec.audit,
		},
	}
}

func noEnv(string) string { return "" }

func TestPrepareUnknownOrMissingEnvironmentCountsAsProduction(t *testing.T) {
	for _, env := range []string{"", "qa-7", "PRODUCTION"} {
		rec := &recorder{}
		p, err := prepare(testConfig(env, rec), nil, noEnv, &bytes.Buffer{})
		if err != nil {
			t.Fatalf("%q: %v", env, err)
		}
		if p.effective != "production" || p.rule.SkipConfirmation || p.rule.Wipe {
			t.Errorf("%q: effective %s, rule %+v", env, p.effective, p.rule)
		}
		if len(p.notes) == 0 {
			t.Errorf("%q: no note says it counts as production", env)
		}
	}
}

func TestPrepareReadsTheEnvironmentVariable(t *testing.T) {
	p, err := prepare(testConfig("", &recorder{}), nil, func(k string) string {
		if k == "EXAMPLE_ENVIRONMENT" {
			return "testing"
		}
		return ""
	}, &bytes.Buffer{})
	if err != nil || p.effective != "testing" {
		t.Fatalf("effective %v, %v", p, err)
	}
}

func TestSkipConfirmationIsRefusedOutsideTheRules(t *testing.T) {
	for env, allowed := range map[string]bool{"dev-local": true, "development": true, "testing": true, "staging": false, "production": false, "unknown": false} {
		_, err := prepare(testConfig(env, &recorder{}), []string{"--skip-confirmation"}, noEnv, &bytes.Buffer{})
		var r *refusal
		if allowed && err != nil {
			t.Errorf("%s: refused: %v", env, err)
		}
		if !allowed && (!errors.As(err, &r) || r.kind != WarnSkipRefused) {
			t.Errorf("%s: want a skip-refused refusal, got %v", env, err)
		}
	}
}

func TestOldSwitchesAreIgnoredWithANote(t *testing.T) {
	p, err := prepare(testConfig("production", &recorder{}), nil, func(k string) string {
		if k == "EXAMPLE_IS_DEV" || k == "EXAMPLE_RESET_BYPASS_CONFIRMATION" {
			return "true"
		}
		return ""
	}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if p.rule.SkipConfirmation || len(p.notes) != 2 {
		t.Fatalf("rule %+v notes %q", p.rule, p.notes)
	}
}

func TestPrepareRefusesAnUnusableConfiguration(t *testing.T) {
	cases := map[string]func(c *Config){
		"Framework.Alarm":        func(c *Config) { c.Framework.Alarm = nil },
		"must both be set":       func(c *Config) { c.ConfirmationKey2 = " " },
		"has no Migrations":      func(c *Config) { c.Databases[0].Migrations = nil },
		"not in the rules table": func(c *Config) { c.Framework.SeedSets = []SeedSet{{Name: "s", Environments: []string{"qa"}}} },
		"names no environment":   func(c *Config) { c.Framework.SeedSets = []SeedSet{{Name: "s"}} },
		"names no object store": func(c *Config) {
			c.Framework.SeedSets = []SeedSet{{Name: "s", Environments: []string{"testing"}, Manifest: manifest(t, false)}}
		},
		"no outside source": func(c *Config) {
			c.Framework.Files = &Files{Store: memStore(nil)}
			c.Framework.SeedSets = []SeedSet{{Name: "s", Environments: []string{"testing"}, Manifest: manifest(t, true)}}
		},
		"loses-data": func(c *Config) {
			c.Databases[0].Migrations = fstest.MapFS{"0001_a.up.sql": {Data: []byte("x")}, "0001_a.down.sql": {Data: []byte("x")}}
		},
		"not an environment of the rules table": func(c *Config) {},
	}
	for want, change := range cases {
		c := testConfig("testing", &recorder{})
		change(c)
		args := []string(nil)
		if want == "not an environment of the rules table" {
			args = []string{"--set-marker", "qa"}
		}
		_, err := prepare(c, args, noEnv, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
}

func TestSetMarkerMustNameTheSettingsEnvironment(t *testing.T) {
	_, err := prepare(testConfig("testing", &recorder{}), []string{"--set-marker", "staging"}, noEnv, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "differs from the environment") {
		t.Fatalf("got %v", err)
	}
	_, err = prepare(testConfig("testing", &recorder{}), []string{"--set-marker", "testing", "--skip-confirmation"}, noEnv, &bytes.Buffer{})
	var r *refusal
	if !errors.As(err, &r) {
		t.Fatalf("a skipped confirmation with --set-marker: got %v", err)
	}
}

func TestOptions(t *testing.T) {
	for _, bad := range [][]string{{"--files", "all"}, {"--migrate", "--files", "wipe"}, {"--set-marker", "testing", "--plan"}, {"extra"}} {
		if _, err := parseOptions(bad, &bytes.Buffer{}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	o, err := parseOptions([]string{"--files=relink", "--plan"}, &bytes.Buffer{})
	if err != nil || o.filesMode != files.Relink || !o.plan {
		t.Fatalf("%+v %v", o, err)
	}
}

func TestFrameworkMainVersionConnectsToNothing(t *testing.T) {
	rec := &recorder{}
	c := testConfig("production", rec)
	out := &bytes.Buffer{}
	c.Framework.Out = out
	c.Framework.Args = []string{"--version"}
	c.Framework.SeedVersion = "2026.12.1"
	c.Framework.Release = "example 1.0.0"
	c.Framework.Seed = fstest.MapFS{"seed/a.json": {Data: []byte(`{"a":1}`)}}
	if code := frameworkMain(c, true); code != exitDone {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{"release example 1.0.0", "seed version 2026.12.1, 1 embedded seed files, sha256 ", "migrations: app: 2, last 0002_t"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("--version printed %q, without %q", out, want)
		}
	}
}

func TestFrameworkMainRefusesASkipBeforeAnyConnection(t *testing.T) {
	rec := &recorder{}
	c := testConfig("staging", rec)
	out := &bytes.Buffer{}
	c.Framework.Out = out
	c.Framework.Args = []string{"--skip-confirmation"}
	if code := frameworkMain(c, true); code != exitFailed {
		t.Fatalf("exit %d: %s", code, out)
	}
	if k := rec.kinds(); len(k) != 1 || k[0] != WarnSkipRefused {
		t.Fatalf("alarm heard %q", k)
	}
	if k := rec.auditKinds(); len(k) != 1 || k[0] != "refused" {
		t.Fatalf("audit heard %q", k)
	}
}

func TestEmbeddedSeedOverTheLimitIsRefused(t *testing.T) {
	_, _, err := seedDigest(fstest.MapFS{"big.bin": {Data: make([]byte, 11)}}, 10)
	if err == nil || !strings.Contains(err.Error(), "over the embedding limit") {
		t.Fatalf("got %v", err)
	}
}

func TestDefaultAuditAppendsPrivateLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	f := fileAudit(path)
	for _, k := range []string{"plan", "answer"} {
		if err := f(context.Background(), AuditEvent{Kind: k}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var e AuditEvent
	if len(lines) != 2 || json.Unmarshal([]byte(lines[1]), &e) != nil || e.Kind != "answer" {
		t.Fatalf("audit file %q", data)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("audit file mode %v", st.Mode())
	}
}

func manifest(t *testing.T, external bool) []byte {
	t.Helper()
	data, err := json.Marshal(files.Manifest{Files: []files.Entry{entryOf("doc.txt", []byte("hello"), external)}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func memStore(m *files.Memory) func(context.Context) (files.Store, error) {
	return func(context.Context) (files.Store, error) {
		if m == nil {
			return &files.Memory{Name: "memory"}, nil
		}
		return m, nil
	}
}
