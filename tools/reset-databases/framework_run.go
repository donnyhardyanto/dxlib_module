package resetdatabases

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/donnyhardyanto/dxlib/app"
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/configuration"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// The exit statuses of a framework run.
const (
	exitDone    = 0 // done, --plan, --version, or stopped at the plan
	exitFailed  = 1 // refused or failed
	exitSetting = 2 // the command line or the configuration is not usable
)

// runFramework is Run and RunNoVault with Config.Framework set; it ends the process.
func runFramework(config *Config, useVault bool) {
	os.Exit(frameworkMain(config, useVault))
}

func frameworkMain(config *Config, useVault bool) int {
	fw := config.Framework
	var in io.Reader = os.Stdin
	var out io.Writer = os.Stdout
	args := os.Args[1:]
	if fw.In != nil {
		in = fw.In
	}
	if fw.Out != nil {
		out = fw.Out
	}
	if fw.Args != nil {
		args = fw.Args
	}
	ctx := context.Background()

	// Everything before the first connection, the vault's included.
	p, err := prepare(config, args, os.Getenv, out)
	var r *refusal
	if errors.As(err, &r) {
		e := newEngine(config, p, in, out)
		_ = e.refuse(ctx, r)
		_, _ = fmt.Fprintf(out, "REFUSED: %v\n", r)
		return exitFailed
	}
	if err != nil {
		_, _ = fmt.Fprintf(out, "%s reset tool: %v\n", config.ProjectName, err)
		return exitSetting
	}
	if p.opts.version {
		c, err := carries(config, p)
		if err != nil {
			_, _ = fmt.Fprintf(out, "%s reset tool: %v\n", config.ProjectName, err)
			return exitFailed
		}
		_, _ = fmt.Fprint(out, c.String())
		return exitDone
	}
	if _, _, err := seedDigest(fw.Seed, embedLimit(fw)); err != nil {
		_, _ = fmt.Fprintf(out, "%s reset tool: %v\n", config.ProjectName, err)
		return exitSetting
	}

	log.SetFormatSimple()
	if useVault {
		setupVaults()
	}
	app.Set(config.ProjectName, config.ProjectDescription, config.ProjectDescription, false, config.ProjectName+"-debug", "abc")
	app.App.OnDefineConfiguration = func() error { return defineFrameworkConfiguration(config) }
	app.App.OnDefineSetVariables = nil
	app.App.OnStartStorageReady = nil
	app.App.OnExecute = nil
	var result error
	app.App.OnAfterConfigurationStartAll = func() error {
		result = runEngine(ctx, config, p, in, out)
		if errors.Is(result, errPlanOnly) || errors.Is(result, errStopped) {
			return nil
		}
		return result
	}
	err = app.App.Run()
	switch {
	case errors.Is(result, errPlanOnly), errors.Is(result, errStopped):
		_, _ = fmt.Fprintf(out, "%v\n", result)
		return exitDone
	case result != nil:
		_, _ = fmt.Fprintf(out, "FAILED: %v\n", result)
		return exitFailed
	case err != nil:
		_, _ = fmt.Fprintf(out, "FAILED before the plan: %v\n", err)
		return exitFailed
	}
	_, _ = fmt.Fprintln(out, "Done.")
	return exitDone
}

func embedLimit(fw *Framework) int64 {
	if fw.EmbedLimitBytes > 0 {
		return fw.EmbedLimitBytes
	}
	return 8 << 20
}

// carries is what --version prints.
func carries(config *Config, p *prepared) (Carries, error) {
	fw := config.Framework
	var c Carries
	c.Release, c.Framework = releaseOf(fw)
	c.SeedVersion = fw.SeedVersion
	var err error
	if c.SeedSHA256, c.SeedFiles, err = seedDigest(fw.Seed, embedLimit(fw)); err != nil {
		return c, err
	}
	for _, d := range config.Databases {
		chain := p.carried[d.NameId]
		c.Migrations = append(c.Migrations, fmt.Sprintf("%s: %d, last %s", d.NameId, len(chain), lastID(chain)))
	}
	return c, nil
}

// defineFrameworkConfiguration is the configuration step of a framework run: the project's own settings, and no
// connection at start, since the framework opens its own.
func defineFrameworkConfiguration(config *Config) error {
	if config.OnDefineConfiguration != nil {
		if err := config.OnDefineConfiguration(); err != nil {
			return err
		}
	}
	if storage, ok := configuration.Manager.Configurations["storage"]; ok && storage != nil && storage.Data != nil {
		configStorage := *storage.Data
		for _, d := range config.Databases {
			if c, ok := configStorage[d.NameId].(utils.JSON); ok {
				c["is_connect_at_start"] = false
				c["must_connected"] = false
			}
		}
		if c, ok := configStorage["task-dispatcher-report"].(utils.JSON); ok {
			c["is_connect_at_start"] = false
			c["must_connected"] = false
		}
	}
	if config.DisableRedisConnections {
		if redisCfg, ok := configuration.Manager.Configurations["redis"]; ok && redisCfg != nil && redisCfg.Data != nil {
			for _, v := range *redisCfg.Data {
				if c, ok := v.(utils.JSON); ok {
					c["must_connected"] = false
					c["is_connect_at_start"] = false
				}
			}
		}
	}
	for _, d := range config.Databases {
		if d.Model == nil {
			continue
		}
		if err := d.Model.Init(); err != nil {
			return fmt.Errorf("initialising the model of %s: %w", d.NameId, err)
		}
	}
	return nil
}

// runEngine opens the stores and runs the framework.
func runEngine(ctx context.Context, config *Config, p *prepared, in io.Reader, out io.Writer) error {
	fw := config.Framework
	e := newEngine(config, p, in, out)
	defer func() {
		for _, t := range e.targets {
			_ = t.db.Close()
		}
	}()
	for _, dc := range config.Databases {
		db, name, err := openDXDatabase(dc.NameId)
		if err != nil {
			return err
		}
		e.targets = append(e.targets, &target{cfg: dc, db: db, name: name, carried: p.carried[dc.NameId]})
	}
	var err error
	if fw.Files != nil {
		if e.store, err = fw.Files.Store(ctx); err != nil {
			return fmt.Errorf("opening the object store: %w", err)
		}
		if fw.Files.External != nil {
			if e.external, err = fw.Files.External(ctx); err != nil {
				return fmt.Errorf("opening the outside source of the seed files: %w", err)
			}
		}
	}
	if fw.Markers != nil {
		if e.markers, err = fw.Markers(ctx); err != nil {
			return fmt.Errorf("opening the project's other marked stores: %w", err)
		}
	}
	e.afterSchema = func(ctx context.Context) error {
		for _, dc := range config.Databases {
			if d := databases.Manager.Databases[dc.NameId]; d != nil && !d.Connected {
				if err := d.Connect(); err != nil {
					return fmt.Errorf("connecting dxlib's database %s for the seed: %w", dc.NameId, err)
				}
			}
		}
		if config.OnDefineSetVariables != nil {
			if err := config.OnDefineSetVariables(); err != nil {
				return fmt.Errorf("the project's OnDefineSetVariables: %w", err)
			}
		}
		return nil
	}
	return e.runOnce(ctx)
}

// openDXDatabase opens a database of dxlib's storage settings through pgx, with every value passed as is (a
// password may hold spaces or quotes). The name it returns holds no secret.
func openDXDatabase(nameID string) (*sql.DB, string, error) {
	d := databases.Manager.Databases[nameID]
	if d == nil {
		return nil, "", fmt.Errorf("the storage settings hold no database %q", nameID)
	}
	if d.DatabaseType != base.DXDatabaseTypePostgreSQL && d.DatabaseType != base.DXDatabaseTypePostgresSQLV2 {
		return nil, "", fmt.Errorf("the database %s is %s; the reset framework supports PostgreSQL only", nameID, d.DatabaseType.String())
	}
	host, port, err := net.SplitHostPort(d.Address)
	if err != nil {
		return nil, "", fmt.Errorf("the address %q of %s is not host:port: %w", d.Address, nameID, err)
	}
	db, err := openPostgres(host, port, d.UserName, d.UserPassword, d.DatabaseName, d.ConnectionOptions)
	if err != nil {
		return nil, "", fmt.Errorf("the settings of %s: %w", nameID, err)
	}
	return db, fmt.Sprintf("%s (%s/%s)", nameID, d.Address, d.DatabaseName), nil
}

// openPostgres opens a pool on one database; options are libpq keyword settings such as "sslmode=verify-full".
func openPostgres(host, port, user, password, database, options string) (*sql.DB, error) {
	cfg, err := postgresConfig(host, port, user, password, database, options)
	if err != nil {
		return nil, err
	}
	return stdlib.OpenDB(*cfg), nil
}

// postgresConfig reads the host, the port and the options as one keyword string, so the TLS settings and the
// fallbacks (sslmode=prefer's plaintext try, with this host) are planned for the host the settings name, not for
// the default one. The address comes after the options and wins over a host or port they carry. The user, the
// password and the database are set afterwards, as they are, so a password may hold spaces or quotes.
func postgresConfig(host, port, user, password, database, options string) (*pgx.ConnConfig, error) {
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return nil, fmt.Errorf("the port %q: %w", port, err)
	}
	conn := strings.TrimSpace(options) + " host=" + keywordValue(host) + " port=" + keywordValue(port)
	cfg, err := pgx.ParseConfig(strings.TrimSpace(conn))
	if err != nil {
		return nil, fmt.Errorf("reading the connection options with the host %s: %w", host, err)
	}
	cfg.User, cfg.Password, cfg.Database = user, password, database
	return cfg, nil
}

// keywordValue quotes a value for a libpq keyword string.
func keywordValue(v string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}
