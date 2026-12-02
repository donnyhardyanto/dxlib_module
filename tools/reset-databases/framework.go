package resetdatabases

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/marker"
)

// Framework turns the reset tool into the generic reset framework: environment markers in every store, one
// rules table, a plan shown before the confirmation, migrations up and down with a stop on split chains, and
// seed files in an object store. Setting Config.Framework is the opt-in; without it Run behaves as before.
// Every field is the project's configuration as data; the project's own code is its seed functions and hooks.
type Framework struct {
	// Environment names the environment the settings point at: dev-local, development, testing, staging,
	// production, or another name of the rules table. Empty: read from <EnvVarPrefix>_ENVIRONMENT. Unknown or
	// missing counts as production.
	Environment string
	// Rules is the project's rules table (rules.Parse); nil is the default table.
	Rules []byte

	// Release names the project's release; empty: the main module's version and VCS revision.
	Release string
	// SeedVersion names the seed data's version.
	SeedVersion string
	// Seed holds every embedded seed file (the project's go:embed). Its sha256 is reported with the release.
	Seed fs.FS
	// EmbedLimitBytes is the largest file Seed may hold; a larger one belongs in the external source. Default
	// 8 MiB.
	EmbedLimitBytes int64
	// SeedSets are the project's seed sets; each runs in the environments it names, in this order.
	SeedSets []SeedSet

	// Files keeps the seed sets' files in an object store; nil when the project has none.
	Files *Files
	// Markers adds the project's other stores that carry a marker, such as marker.Valkey.
	Markers func(ctx context.Context) ([]marker.Store, error)

	// Alarm receives every refusal and warning (required): the project's alarm channels. It never receives a
	// secret the framework knows of.
	Alarm func(ctx context.Context, w Warning) error
	// Audit receives each plan, answer, skip, refusal and outcome. Default: lines of JSON appended to AuditFile.
	Audit func(ctx context.Context, e AuditEvent) error
	// AuditFile is the default audit's file. Default "<ProjectName>-audit.jsonl" in the working folder.
	AuditFile string
	// ReportFolder is where a split's report is written. Default the working folder.
	ReportFolder string

	// Args are the command-line options; nil: os.Args[1:]. In and Out default to stdin and stdout.
	Args []string
	In   io.Reader
	Out  io.Writer
}

// Files names the object store and where the external seed files come from.
type Files struct {
	// Store opens the object store, for example files.NewS3.
	Store func(ctx context.Context) (files.Store, error)
	// Prefix is where the files are kept in the store: empty or a path ending in /.
	Prefix string
	// External opens the outside source of the manifests' external files (a files.Folder or files.StoreSource),
	// as the settings name it; nil when no file is external.
	External func(ctx context.Context) (files.Source, error)
}

// SeedSet is one set of seed data.
type SeedSet struct {
	Name string
	// Environments are the environments it runs in; it must name at least one, each in the rules table.
	Environments []string
	// Manifest lists its files (files.Manifest, JSON); nil when it has none.
	Manifest []byte
	// Seed writes the data, after the migrations; nil for a set of files alone.
	Seed func(ctx context.Context, s *SeedContext) error
}

// SeedContext is what a seed function gets.
type SeedContext struct {
	Environment string
	// Databases are the databases by their NameId.
	Databases map[string]*sql.DB
	// Files are the set's files by name; Key gives each one's object key.
	Files       map[string]files.Entry
	FilesPrefix string
}

// Key returns the object key of the set's file, "" when the set has no such file.
func (s *SeedContext) Key(name string) string {
	e, ok := s.Files[name]
	if !ok {
		return ""
	}
	return files.Key(s.FilesPrefix, e.SHA256)
}

// Warning is what Alarm receives.
type Warning struct {
	Time        time.Time `json:"time"`
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	// Kind is one of the Warn constants.
	Kind string `json:"kind"`
	// Store names the store or file it concerns.
	Store  string `json:"store,omitempty"`
	Detail string `json:"detail"`
	// Report is the file of a split's report.
	Report string `json:"report,omitempty"`
}

// The kinds of Warning.
const (
	WarnMarkerMismatch = "marker-mismatch"
	WarnSplitChain     = "split-chain"
	WarnSkipRefused    = "skip-refused"
	WarnSHA256Mismatch = "sha256-mismatch"
	WarnRuleRefused    = "rule-refused"
	WarnObjectReplaced = "object-replaced"
	WarnMarkerChanged  = "marker-changed"
)

// AuditEvent is what Audit receives.
type AuditEvent struct {
	Time        time.Time `json:"time"`
	Run         string    `json:"run"`
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	// Kind is plan, answer, skip, refused, done or failed.
	Kind        string `json:"kind"`
	Detail      string `json:"detail"`
	Fingerprint string `json:"fingerprint,omitempty"`
	User        string `json:"user"`
	Host        string `json:"host"`
}

// Carries is what the binary carries.
type Carries struct {
	Release     string
	Framework   string
	SeedVersion string
	// SeedSHA256 is the sha256 over the embedded seed files' names and sha256s.
	SeedSHA256 string
	SeedFiles  int
	// Migrations names each database's carried chain: its length and its last id.
	Migrations []string
}

func (c Carries) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "release %s, reset framework %s\nseed version %s, %d embedded seed files, sha256 %s\n", c.Release, c.Framework, orNone(c.SeedVersion), c.SeedFiles, c.SeedSHA256)
	for _, m := range c.Migrations {
		fmt.Fprintf(&b, "migrations: %s\n", m)
	}
	return b.String()
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func releaseOf(fw *Framework) (release, framework string) {
	release, framework = fw.Release, "(unknown)"
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return orNone(release), framework
	}
	for _, d := range info.Deps {
		if d.Path == "github.com/donnyhardyanto/dxlib_module/v2" {
			framework = d.Version
		}
	}
	if info.Main.Path == "github.com/donnyhardyanto/dxlib_module/v2" {
		framework = info.Main.Version
	}
	if release == "" {
		release = info.Main.Path + " " + info.Main.Version
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				release += " " + s.Value
			}
			if s.Key == "vcs.modified" && s.Value == "true" {
				release += " (with changes not committed)"
			}
		}
	}
	return release, framework
}

// seedDigest hashes every embedded seed file and refuses one over the limit.
func seedDigest(fsys fs.FS, limit int64) (sum string, n int, err error) {
	h := sha256.New()
	if fsys != nil {
		var names []string
		err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			names = append(names, p)
			return nil
		})
		if err != nil {
			return "", 0, fmt.Errorf("reading the embedded seed files: %w", err)
		}
		sort.Strings(names)
		for _, p := range names {
			data, err := fs.ReadFile(fsys, p)
			if err != nil {
				return "", 0, fmt.Errorf("reading the embedded seed file %s: %w", p, err)
			}
			if int64(len(data)) > limit {
				return "", 0, fmt.Errorf("the embedded seed file %s is %d bytes, over the embedding limit of %d; serve it from the external source, listed in its manifest with \"external\": true", p, len(data), limit)
			}
			s := sha256.Sum256(data)
			fmt.Fprintf(h, "%s\x00%s\n", p, hex.EncodeToString(s[:]))
		}
		n = len(names)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// fileAudit appends each event as a line of JSON to the file, and syncs it.
func fileAudit(path string) func(context.Context, AuditEvent) error {
	return func(_ context.Context, e AuditEvent) error {
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("opening the audit file %s: %w", path, err)
		}
		_, err = f.Write(append(line, '\n'))
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("writing the audit file %s: %w", path, err)
		}
		return nil
	}
}
