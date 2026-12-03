# Database Reset Tool Library

A reusable library for creating database reset tools in dxlib-based projects.

## For Humans: Quick Start

### Create a Reset Tool for Your Project

1. **Create main.go:**
```go
package main

import (
    resetdb "github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases"
    // Import your project packages
)

func main() {
    config := &resetdb.Config{
        ProjectName:        "my-project-reset",
        ProjectDescription: "My Project Reset Tool",
        ConfirmationKey1:   "your-key-1",
        ConfirmationKey2:   "your-key-2",
        EnvVarPrefix:       "MY_PROJECT",

        Databases: []resetdb.DatabaseConfig{
            {
                NameId:      "main",
                DisplayName: "Main Database",
                Model:       models.MainDB,
                CreateDDL:   models.MainDB.CreateDDL,
                GetSQLContent: assets.GetSQLContent,
                DDLOutputFileName: "db_main.sql",
            },
        },

        OnDefineConfiguration: infrastructure.DefineConfiguration,
        OnDefineSetVariables:  infrastructure.DoOnDefineSetVariables,
        OnSeed:                seed.Seed,
    }

    resetdb.Run(config)
}
```

2. **Build and run:**
```bash
go build -o my-project-reset
MY_PROJECT_IS_DEV=true ./my-project-reset
```

## For AI Agents: Automated Generation

See **AI_INSTRUCTIONS.md** for complete instructions on:
- Reading project configuration from `reset-tool-config.json`
- Validating configuration against `reset-config.schema.json`
- Generating reset tool code automatically
- Common issues and solutions

## Features

- ✅ **Multi-database support**: Reset multiple databases in one operation
- ✅ **All database types**: PostgreSQL, MySQL/MariaDB, SQL Server, Oracle
- ✅ **Safety checks**: Production safeguards prevent accidental data loss
- ✅ **Confirmation prompts**: Two-key confirmation before destructive operations
- ✅ **Error reporting**: Clear, actionable error messages with visual banners
- ✅ **Flexible seeding**: Custom seed functions for initial data
- ✅ **DDL export**: Automatically exports DDL for documentation

## Environment Variables

| Variable | Description | Default |
|----------|-------------|---------|
| `{PREFIX}_IS_DEV` | Enable development mode (allows DROP) | `false` |
| `{PREFIX}_RESET_DELETE_AND_CREATE_DB` | Drop and recreate databases (dev mode only) | `false` |
| `{PREFIX}_RESET_BYPASS_CONFIRMATION` | Skip confirmation prompts (dev mode only) | `0` |
| `DB_{TYPE}_ADDRESS` | Admin database connection address | (from vault) |
| `DB_{TYPE}_USER_NAME` | Admin database username | (from vault) |
| `DB_{TYPE}_USER_PASSWORD` | Admin database password | (from vault) |

Where `{PREFIX}` is your `EnvVarPrefix` and `{TYPE}` is the database type (POSTGRES, MYSQL, SQLSERVER, ORACLE).

## Safety Features

### Production Protection
- When `{PREFIX}_IS_DEV=false`:
  - Database DROP is **BLOCKED** (cannot be overridden)
  - Confirmation prompts are **REQUIRED** (cannot be bypassed)
  - Attempts to override trigger critical safety violation errors

### Development Flexibility
- When `{PREFIX}_IS_DEV=true`:
  - Database DROP is allowed when {PREFIX}_RESET_DELETE_AND_CREATE_DB=true (off by default)
  - Confirmation can be bypassed with {PREFIX}_RESET_BYPASS_CONFIRMATION=1 (off by default)
  - Full control over reset behavior

## Configuration Types

### Config
Main configuration for the reset tool.

### DatabaseConfig
Configuration for a single database.

### DatabaseModel Interface
```go
type DatabaseModel interface {
    Init() error
}
```

Your database models must implement this interface.

## The reset framework (`Config.Framework`, from v2.2.0)

Setting `Config.Framework` turns the tool into a generic reset framework. A project's reset tool is then two
parts compiled into one binary: this framework, which holds every safety rule, and a thin project part that
is configuration as data plus the project's own seed functions. Its `main.go` stays a `Config` value and a
`Run` call. With `Framework` nil, `Run` and `RunNoVault` behave exactly as before.

**Never deployed.** The tool is for people and test runners only. Never put it in a compose file, a Podman or
Kubernetes manifest, a container image, an OS package or a scheduled job.

### The generic part (this package)

1. **One unit.** The project embeds everything with `go:embed` and hands it over: the migrations of each
   database (`DatabaseConfig.Migrations`), the seed files (`Framework.Seed`), the seed sets and their file
   manifests, and its rules table if it differs. The binary needs only the target's connection settings and
   secrets; it downloads nothing and calls no other program. `--version` prints the release, the seed version,
   the sha256 of the embedded seed and every migration it carries. A file larger than `EmbedLimitBytes`
   (8 MiB by default) is refused in `Seed`: it belongs in the external source.
2. **Big seed files from outside, checked.** A manifest entry with `"external": true` comes from the source
   `Files.External` opens (`files.Folder` for a folder, `files.StoreSource` for an S3 location). Each file is
   checked against the embedded manifest (name, sha256, size); a mismatch is refused.
3. **Environment marker in every store.** A PostgreSQL database carries the one row of
   `dxlib_reset.environment_marker`, the object store the object `.dxlib-reset-environment-marker.json`, and a
   Valkey store, when the project adds `marker.Valkey` through `Framework.Markers`, the key
   `dxlib-reset:environment-marker`. A marker is written once, at the first reset of an empty store, and never
   changed by a reset. A database's first marker is written inside its reset transaction, after the recheck
   under the locks; the other stores' first markers once the databases are committed and before any file is
   written. A reset that is refused or rolled back leaves no new marker. Before writing anything the tool reads every marker and compares it with the
   environment its settings name; a mismatch, or a missing marker on a store that holds data, stops the run
   and warns. `--set-marker <env>` changes the markers on purpose, behind the confirmation keys and an audit
   record.
4. **One rules table, as data** (`rules/default.json`, or `Framework.Rules`): per environment,
   `automatic_reset`, `skip_confirmation`, `wipe` and `prune`. Default: dev-local, development and testing
   allow all four; staging is exactly production; production allows none. An environment not in the table,
   or none at all, counts as production. The environment comes from `Framework.Environment`, otherwise
   `<EnvVarPrefix>_ENVIRONMENT`. The old `<PREFIX>_IS_DEV`, `_RESET_DELETE_AND_CREATE_DB` and
   `_RESET_BYPASS_CONFIRMATION` are ignored with a note.
5. **Plan before confirmation.** Reading only, the tool prints the environment, the mode and the hosts, then
   each operation in order: the rows each database loses (exact counts), the migrations up or down (a down that
   loses data says what), the seed sets, and for files the counts and bytes deleted, kept, relinked, uploaded
   and replaced; then the totals and an `IRREVERSIBLE` line for whatever cannot be undone. It asks: go ahead
   (`g`, then the two confirmation keys), stop (`s`, nothing changed) or change an option (`c`, then the plan
   again). `--plan` prints it and exits. The plan's fingerprint is taken again after the keys and again under
   the locks; when the target has changed, the plan is shown again. The plan and the answer are audited.
6. **Skip confirmation** (`--skip-confirmation`, for automated tests) is never the default. It needs both
   `skip_confirmation` and `automatic_reset` in the environment's rule, and anywhere else it is refused before
   any connection is opened. The plan is still printed and audited, and so is every skip.
7. **Files in an S3-compatible store** (`files.NewS3`, credentials from a `credentials.Provider`),
   content-addressed: each file is kept at `<Files.Prefix><sha256>`. `--files=` picks the mode: `wipe` (delete
   everything, upload again), `relink` (keep, upload only what is missing) or `prune` (relink, then delete
   what no seed set names; the default). A stored object whose content no longer matches its sha256 is
   replaced and warned. Wipe and prune need the rule's `wipe` and `prune`; where prune is not allowed, the
   default falls back to relink, and an explicit `--files=prune` is refused.
8. **Migrations up and down.** Each database's migrations are `NNNN_name.up.sql` and `NNNN_name.down.sql`
   pairs; every down starts with `-- loses-data: no` or `-- loses-data: <what is lost>` (a down that says
   `no` but drops, truncates or deletes is refused). The database records the chain applied, id and checksum,
   in `dxlib_reset.migration_chain`, with each migration's SQL, so a down runs the SQL the database applied.
   Compared with the chain the binary carries, a database is the same, behind (up), ahead on the same chain
   (down), or split: an unknown migration, a changed checksum or diverging chains. A split stops everything
   before any change, raises a warning, and writes a report (`<project>-<database>-split-<time>.md`, mode
   0600, in `ReportFolder`) with both chains, the split point, each differing migration's SQL and checksum,
   the environment, and what is needed to continue, ready to hand to a person or an assistant. When the report
   cannot be written, its text is printed in the run's output only; the warning and the audit name the path
   and the reason, never the SQL. Nothing is guessed or forced. `--migrate` keeps the data and moves each database up or down only (an install that
   keeps its data); a reset clears the database and runs every migration up.
9. **Warnings** for every refusal (marker mismatch, split chain, skip refused, rule refused, object replaced,
   marker changed) go to `Framework.Alarm`, the project's alarm channels (required). Neither warnings nor the
   audit carry a secret the framework knows of.

A reset runs per database under an advisory lock and in one transaction (read committed, so the recheck sees
every commit made while it waited for the locks): it locks the tables, checks the fingerprint and the marker
again, writes the first marker when the plan found none, drops the user schemas (keeping `dxlib_reset`),
recreates `public` with its owner and grants, and applies every migration with its chain row. An extension
installed in a dropped schema (`public` included) is dropped with it: the plan names each one, and the carried
migrations must create it again (`CREATE EXTENSION IF NOT EXISTS ...`). A table made after the recheck and
before the schemas are dropped is not seen; stop the services that write to the database before a reset. The transactions of all databases commit
only after every one has succeeded, but two databases are not one atomic commit: a failure between two
commits leaves the first reset. Then the files, `OnDefineSetVariables`, the seed sets of the environment in
order, and `OnSeed`.

Connections: each database's address, user, password and name come from dxlib's storage settings under its
`NameId`; its connection options (`sslmode`, `sslrootcert` and the other libpq keywords) are read together with the host
and port, so `sslmode=verify-full` checks the certificate against that host, `require` encrypts, `prefer` (the
default) tries TLS first and `disable` connects in plaintext. A host or port in the options is overridden by
the address.

Exit status: 0 done (also `--plan`, `--version`, and a stop at the plan), 1 refused or failed, 2 the command
line or the configuration is not usable.

### The project part

```go
//go:embed migrations/main
var mainMigrations embed.FS

//go:embed seed
var seedFiles embed.FS

//go:embed seed/documents.manifest.json
var documentsManifest []byte

func main() {
    mig, _ := fs.Sub(mainMigrations, "migrations/main")
    resetdb.Run(&resetdb.Config{
        ProjectName:      "my-project-reset",
        ConfirmationKey1: "your-key-1",
        ConfirmationKey2: "your-key-2",
        EnvVarPrefix:     "MY_PROJECT",
        Databases: []resetdb.DatabaseConfig{
            {NameId: "main", DisplayName: "Main Database", Model: models.MainDB, Migrations: mig},
        },
        OnDefineConfiguration: infrastructure.DefineConfiguration,
        Framework: &resetdb.Framework{
            SeedVersion: "2026.12.1",
            Seed:        seedFiles,
            SeedSets: []resetdb.SeedSet{
                {Name: "base", Environments: []string{"dev-local", "development", "testing", "staging", "production"}, Seed: seed.Base},
                {Name: "documents", Environments: []string{"dev-local", "testing"}, Manifest: documentsManifest, Seed: seed.Documents},
            },
            Files: &resetdb.Files{
                Store:    openObjectStore,    // files.NewS3(...)
                Prefix:   "seed/",
                External: openExternalSource, // files.Folder{Path: ...}, nil when no file is external
            },
            Alarm: alarm.Send,
        },
    })
}
```

The project keeps its configuration as data (name, databases, the rules table if it differs, the seed sets
per environment, the manifests), its embedded files, its seed functions and its alarm hook. A manifest is
JSON: `{"files": [{"name": "a/b.pdf", "sha256": "<64 hex>", "size": 123, "content_type": "application/pdf",
"metadata": {"kind": "sample"}, "external": true}]}`. A seed function gets a `*SeedContext` with the
environment, the databases by `NameId` (`*sql.DB`) and the set's files; `Key(name)` gives a file's object key.

`internal/example` is the smallest project part that builds: one migration, one seed file and an alarm on
stderr. `TestExampleBinaryFromAnEmptyFolder` builds it and runs it from an empty folder with no settings:
`--version` reports what the binary carries, and `--skip-confirmation` (no environment set, so production)
is refused before any connection, with the alarm and the audit file as its only traces.

### Moving an existing tool to the framework

The framework is opt-in: an existing `Config` keeps working unchanged. To move, set `Framework` and give each
database `Migrations`; with `Framework` set, the databases must be PostgreSQL, and `Migrations` replace
`CreateDDL`, `GetSQLContent` and the DDL file. Set `<PREFIX>_ENVIRONMENT` (or `Framework.Environment`) on every
target: the old `IS_DEV` switches are ignored, and a target with none counts as production. A database that
holds data but no recorded chain yet is reset only where the rule allows `wipe`; its first reset writes its
marker and chain.

## License

Same as dxlib framework.
