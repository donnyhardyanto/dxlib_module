package resetdatabases

import (
	"context"
	"errors"
	"fmt"
	stdos "os"
	"strings"

	"github.com/donnyhardyanto/dxlib/app"
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/configuration"
	"github.com/donnyhardyanto/dxlib/databases"
	databaseUtils "github.com/donnyhardyanto/dxlib/databases/utils"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	osUtils "github.com/donnyhardyanto/dxlib/utils/os"
	"github.com/donnyhardyanto/dxlib/vault"
)

var (
	bypassConfirmation = false
	deleteAndCreateDb  = false
	isDev              = false
)

// Run executes the database reset tool with the provided configuration
func Run(config *Config) {
	// Set default values
	if config.DDLOutputFolder == "" {
		config.DDLOutputFolder = "."
	}

	if config.Framework != nil {
		runFramework(config, true)
		return
	}

	log.SetFormatSimple()
	setupVaults()

	app.Set(config.ProjectName,
		config.ProjectDescription,
		config.ProjectDescription,
		false,
		config.ProjectName+"-debug",
		"abc",
	)

	// Setup lifecycle hooks
	app.App.OnDefineConfiguration = func() error {
		return defineConfiguration(config)
	}
	app.App.OnAfterConfigurationStartAll = func() error {
		return executeReset(config)
	}
	app.App.OnDefineSetVariables = config.OnDefineSetVariables
	app.App.OnExecute = func() error {
		return executeSeed(config)
	}
	app.App.OnStartStorageReady = nil

	err := app.App.Run()
	if err != nil {
		stdos.Exit(1)
	}
}

// setupVaults sets the init vault and the encryption vault from the environment; it ends the process when the
// encryption vault is not named.
func setupVaults() {
	app.App.InitVault = vault.NewHashiCorpVault(
		osUtils.GetEnvDefaultValue("VAULT_ADDRESS", "http://127.0.0.1:8200/"),
		osUtils.GetEnvDefaultValue("VAULT_TOKEN", " dev-vault-token"),
		"__VAULT__",
		osUtils.GetEnvDefaultValue("VAULT_PATH", "kv/data/dev"),
	)

	// Encryption vault configuration - MUST be explicitly set, no defaults
	encryptionVaultAddress := osUtils.GetEnvDefaultWithFallback([]string{"ENCRYPTION_VAULT_ADDRESS", "VAULT_ADDRESS"}, "")
	encryptionVaultToken := osUtils.GetEnvDefaultWithFallback([]string{"ENCRYPTION_VAULT_TOKEN", "VAULT_TOKEN"}, "")
	encryptionVaultPath := osUtils.GetEnvDefaultWithFallback([]string{"ENCRYPTION_VAULT_PATH", "VAULT_PATH"}, "")

	if encryptionVaultPath == "" {
		log.Log.Fatal("ENCRYPTION_VAULT_PATH or VAULT_PATH environment variable must be set")
		stdos.Exit(1)
	}
	if encryptionVaultAddress == "" {
		log.Log.Fatal("ENCRYPTION_VAULT_ADDRESS or VAULT_ADDRESS environment variable must be set")
		stdos.Exit(1)
	}
	if encryptionVaultToken == "" {
		log.Log.Fatal("ENCRYPTION_VAULT_TOKEN or VAULT_TOKEN environment variable must be set")
		stdos.Exit(1)
	}

	app.App.EncryptionVault = vault.NewHashiCorpVault(
		encryptionVaultAddress,
		encryptionVaultToken,
		"__VAULT__",
		encryptionVaultPath,
	)

}

// defineConfiguration sets up the configuration phase (extracted from doOnDefineConfiguration)
func defineConfiguration(config *Config) error {
	// Read the <EnvVarPrefix>_IS_DEV environment variable to determine if running in local/dev environment
	isDev = osUtils.GetEnvDefaultValueAsBool(config.EnvVarPrefix+"_IS_DEV", false)

	// IS_DEV=true (Development): Allow a DB drop and bypass confirmation (both can be overridden)
	// IS_DEV=false (Staging/Production): Block a DB drop and require confirmation (CANNOT be overridden)

	deleteAndCreateDBEnvVar := config.EnvVarPrefix + "_RESET_DELETE_AND_CREATE_DB"
	bypassConfirmationEnvVar := config.EnvVarPrefix + "_RESET_BYPASS_CONFIRMATION"

	if isDev {
		t1 := osUtils.GetEnvDefaultValueAsBool(deleteAndCreateDBEnvVar, false)
		if t1 {
			deleteAndCreateDb = true
		}

		// DEVELOPMENT MODE: Bypass confirmation (default: false, can override to true)
		bypassConfirmation = osUtils.GetEnvDefaultValueAsBool(bypassConfirmationEnvVar, false)
	} else {
		// STAGING/PRODUCTION MODE: Force safe behavior (CANNOT be overridden)
		deleteAndCreateDb = false  // HARD BLOCK: Never drop databases in staging/production
		bypassConfirmation = false // HARD BLOCK: Always require confirmation in staging/production

		fmt.Println()
		fmt.Println("╔════════════════════════════════════════════════════════════════╗")
		fmt.Println("║  STAGING/PRODUCTION MODE DETECTED (IS_DEV=false)              ║")
		fmt.Println("║  - Database DROP is BLOCKED (cannot be overridden)            ║")
		fmt.Println("║  - Confirmation is REQUIRED (cannot be overridden)            ║")
		fmt.Println("╚════════════════════════════════════════════════════════════════╝")
		fmt.Println()
	}

	// Call project-specific configuration
	if config.OnDefineConfiguration != nil {
		err := config.OnDefineConfiguration()
		if err != nil {
			return err
		}
	}

	configStorage, err := storageConfigurations()
	if err != nil {
		return err
	}

	// Disable auto-connect for all project databases
	for _, dbConfig := range config.Databases {
		if storageConfig, ok := configStorage[dbConfig.NameId].(utils.JSON); ok {
			storageConfig["is_connect_at_start"] = false
			storageConfig["must_connected"] = false
		}
	}

	// Disable auto-connect for task-dispatcher-report if exists
	if configStorageDbTaskDispatcherReport, ok := configStorage["task-dispatcher-report"].(utils.JSON); ok {
		configStorageDbTaskDispatcherReport["is_connect_at_start"] = false
		configStorageDbTaskDispatcherReport["must_connected"] = false
	}

	// Setup admin database configuration if deleteAndCreateDb is enabled
	if deleteAndCreateDb && len(config.Databases) > 0 {
		// Detect database type from the first database configuration
		configDatabaseTypeStr, err := databaseTypeOf(configStorage, config.Databases[0].NameId)
		if err != nil {
			return err
		}
		configDatabaseType := base.StringToDXDatabaseType(configDatabaseTypeStr)

		if configDatabaseType == base.UnknownDatabaseType {
			PrintErrorBanner(
				"❌ ERROR:",
				"Unknown Database Type",
				fmt.Sprintf("Database type '%s' is not recognized", configDatabaseTypeStr),
				"",
				"Check database type configuration",
			)
			return fmt.Errorf("unknown database type: %s", configDatabaseTypeStr)
		}

		adminDBName, err := GetAdminDatabaseName(configDatabaseType)
		if err != nil {
			PrintErrorBanner(
				"❌ ERROR:",
				"Unsupported Database Type",
				fmt.Sprintf("Error: %s", err.Error()),
				"",
				"This tool supports: PostgreSQL, MariaDB/MySQL, SQL Server, Oracle",
			)
			return err
		}

		envPrefix := GetAdminDatabaseEnvPrefix(configDatabaseType)
		adminDBNameId := strings.ToLower(adminDBName)

		// On Oracle the connectable admin "database" is the shared service/PDB
		// (DB_ORACLE_DATABASE_NAME, default FREEPDB1) — "system" is the admin USER
		// and this entry's nameid, not a database. Every other engine connects to
		// the admin database by its own name.
		adminDatabaseName := adminDBName
		if configDatabaseType == base.DXDatabaseTypeOracle {
			adminDatabaseName = app.App.InitVault.GetStringOrEnvOrDefault(context.Background(), envPrefix+"_DATABASE_NAME", "FREEPDB1")
		}

		// Create admin database configuration dynamically based on detected database type
		configuration.Manager.NewIfNotExistConfiguration("storage", "storage.json", "json", false, false, map[string]any{
			adminDBNameId: map[string]any{
				"nameid":        adminDBNameId,
				"database_type": configDatabaseTypeStr,
				// Admin DB connection is INFRA: Vault -> env (e.g. DB_POSTGRES_ADDRESS from
				// run.env/key.env) -> default. Lets the maintenance DB address live with the
				// deploy instead of Vault. Requires dxlib >= the Get*OrEnvOrDefault release.
				"address":             app.App.InitVault.GetStringOrEnvOrDefault(context.Background(), envPrefix+"_ADDRESS", ""),
				"user_name":           app.App.InitVault.GetStringOrEnvOrDefault(context.Background(), envPrefix+"_USER_NAME", ""),
				"user_password":       app.App.InitVault.GetStringOrEnvOrDefault(context.Background(), envPrefix+"_USER_PASSWORD", ""),
				"database_name":       adminDatabaseName,
				"connection_options":  app.App.InitVault.GetStringOrEnvOrDefault(context.Background(), envPrefix+"_CONNECTION_OPTIONS", "sslmode=disable"),
				"must_connected":      true,
				"is_connect_at_start": true,
			}}, []string{adminDBNameId + ".user_name", adminDBNameId + ".user_password"})

		fmt.Printf("Detected database type: %s (admin database: %s)\n", configDatabaseTypeStr, adminDBName)
	}

	// Disable Redis connections if requested
	if config.DisableRedisConnections {
		if err := disableRedisConnections(); err != nil {
			return err
		}
	}

	// Initialize all database models
	for _, dbConfig := range config.Databases {
		err := dbConfig.Model.Init()
		if err != nil {
			PrintErrorBanner(
				"❌ ERROR:",
				fmt.Sprintf("%s Initialization Failed", dbConfig.DisplayName),
				fmt.Sprintf("Error: %s", err.Error()),
				"",
				"Check database configuration and connection settings",
			)
			return err
		}
	}

	return nil
}

// executeReset performs the drop/create/execute phase (extracted from doOnAfterConfigurationStartAll)
func executeReset(config *Config) error {
	// Save and disable database error logging during the DB creation phase
	// because the error_log table doesn't exist yet
	originalOnError := log.OnError
	log.OnError = nil
	defer func() {
		// Restore database error logging after DB is ready
		log.OnError = originalOnError
	}()

	// Prompt for confirmation if not bypassed
	if !bypassConfirmation {
		err := PromptForConfirmation(config.ConfirmationKey1, config.ConfirmationKey2)
		if err != nil {
			return err
		}
	}

	fmt.Println("Executing wipe... START")

	// Double-check: NEVER allow database DROP in staging/production (IS_DEV=false)
	if deleteAndCreateDb && !isDev {
		PrintErrorBanner(
			"⛔ CRITICAL SAFETY VIOLATION:",
			"Database DROP Blocked in Production",
			"Attempted to DROP databases with IS_DEV=false - this is wrong",
			"",
			"This safeguard CANNOT be overridden. Use dev environment.",
		)
		return errors.New("CRITICAL SAFETY VIOLATION: database DROP blocked in production")
	}

	// Drop and create databases if enabled
	if deleteAndCreateDb && len(config.Databases) > 0 {
		// Get admin database by its config nameid (postgres/mysql/master/system —
		// set up during configuration). Lookup by nameid, NOT by DatabaseName: on
		// Oracle the admin entry's database_name is the SERVICE (e.g. FREEPDB1),
		// not "system" ("system" is the admin USER there).
		firstDB := databases.Manager.Databases[config.Databases[0].NameId]
		if firstDB == nil {
			return errors.New("first project database configuration not found")
		}
		adminDBName, err := GetAdminDatabaseName(firstDB.DatabaseType)
		if err != nil {
			return err
		}
		dbAdmin, adminDBFound := databases.Manager.Databases[strings.ToLower(adminDBName)]

		if !adminDBFound {
			PrintErrorBanner(
				"❌ ERROR:",
				"Admin Database Configuration Not Found",
				"Could not find admin database configuration (postgres/mysql/master/system)",
				"",
				"Check if deleteAndCreateDb configuration is set correctly",
			)
			return errors.New("admin database configuration not found")
		}

		err = dbAdmin.Connect()
		if err != nil {
			PrintErrorBanner(
				"❌ ERROR:",
				"Admin Database Connection Failed",
				fmt.Sprintf("Database: %s, Error: %s", dbAdmin.DatabaseName, err.Error()),
				"",
				fmt.Sprintf("Check %s_ADDRESS, credentials, and network", GetAdminDatabaseEnvPrefix(dbAdmin.DatabaseType)),
			)
			return err
		}

		if dbAdmin.DatabaseType == base.DXDatabaseTypeOracle {
			// Oracle has no CREATE DATABASE: each logical database is a schema USER
			// inside the shared service (PDB). Multiple logical DBs may map to the
			// SAME user (e.g. the app DB and the audit DB sharing one schema), so
			// provision each distinct user once — and reject configs where two
			// logical DBs share a user but disagree on its password (that would
			// otherwise surface later as a confusing ORA-01017 at connect time).
			provisionedUserPasswords := map[string]string{}
			for _, dbConfig := range config.Databases {
				db := databases.Manager.Databases[dbConfig.NameId]
				userKey := strings.ToUpper(db.UserName)
				if prevPassword, done := provisionedUserPasswords[userKey]; done {
					if prevPassword != db.UserPassword {
						return fmt.Errorf("oracle: databases %q shares user %q with another database but with a DIFFERENT password", dbConfig.NameId, db.UserName)
					}
					continue
				}
				provisionedUserPasswords[userKey] = db.UserPassword

				// Drop errors intentionally discarded: the user may not exist on first run
				_ = databaseUtils.DropOracleUser(dbAdmin.Connection, db.UserName)

				err = databaseUtils.CreateOracleUser(dbAdmin.Connection, db.UserName, db.UserPassword)
				if err != nil {
					PrintErrorBanner(
						"❌ ERROR:",
						fmt.Sprintf("Oracle User Creation Failed: %s", dbConfig.DisplayName),
						fmt.Sprintf("User: %s, Error: %s", db.UserName, err.Error()),
						"",
						"Check admin (SYSTEM) privileges and the user name",
					)
					return err
				}
			}
		} else {
			// Drop all databases (errors intentionally discarded: DB may not exist on first run)
			for _, dbConfig := range config.Databases {
				db := databases.Manager.Databases[dbConfig.NameId]
				_ = databaseUtils.DropDatabase(dbAdmin.Connection, db.DatabaseName)
			}

			// Create all databases
			for _, dbConfig := range config.Databases {
				db := databases.Manager.Databases[dbConfig.NameId]
				err = databaseUtils.CreateDatabase(dbAdmin.Connection, db.DatabaseName)
				if err != nil {
					PrintErrorBanner(
						"❌ ERROR:",
						fmt.Sprintf("Database Creation Failed: %s", dbConfig.DisplayName),
						fmt.Sprintf("Database: %s, Error: %s", db.DatabaseName, err.Error()),
						"",
						"Check if database already exists or permission issues",
					)
					return err
				}
			}
		}
	}

	// Generate DDL and execute SQL scripts for all databases
	for _, dbConfig := range config.Databases {
		db := databases.Manager.Databases[dbConfig.NameId]

		// Generate DDL
		s, err := dbConfig.CreateDDL(db.DatabaseType)
		if err != nil {
			return err
		}

		// Write DDL to file
		f := config.DDLOutputFolder + "/" + dbConfig.DDLOutputFileName
		err = stdos.WriteFile(f, []byte(s), 0644)
		if err != nil {
			return err
		}

		// Execute SQL scripts from embedded assets
		_, err = db.ExecuteCreateScriptsFromEmbedded(dbConfig.GetSQLContent)
		if err != nil {
			PrintErrorBanner(
				"❌ ERROR:",
				fmt.Sprintf("SQL Schema Creation Failed: %s", dbConfig.DisplayName),
				fmt.Sprintf("Database: %s, Error: %s", db.DatabaseName, err.Error()),
				"",
				"Check if tables already exist or SQL syntax errors",
			)
			return err
		}
	}

	fmt.Println("Executing wipe... DONE")
	return nil
}

// executeSeed performs the seed phase (extracted from doOnExecute)
func executeSeed(config *Config) error {
	if config.OnSeed == nil {
		log.Log.Warn("No seed function provided, skipping seed phase")
		return nil
	}

	log.Log.Warn("Executing seed... START")

	err := config.OnSeed()
	if err != nil {
		PrintErrorBanner(
			"❌ ERROR:",
			"Database Seeding Failed",
			fmt.Sprintf("Error: %s", err.Error()),
			"",
			"Check error details above for specific seed operation",
		)
		return err
	}

	log.Log.Warn("Executing seed... DONE")
	return nil
}

// storageConfigurations returns the "storage" configuration, which the project's OnDefineConfiguration defines.
func storageConfigurations() (utils.JSON, error) {
	c, ok := configuration.Manager.Configurations["storage"]
	if !ok || c == nil || c.Data == nil {
		return nil, errors.New(`reset: no "storage" configuration is defined; the project's OnDefineConfiguration must define it with an entry per database`)
	}
	return *c.Data, nil
}

// databaseTypeOf returns the database_type of the storage entry nameId.
func databaseTypeOf(storage utils.JSON, nameId string) (string, error) {
	entry, ok := storage[nameId].(utils.JSON)
	if !ok {
		return "", fmt.Errorf("reset: the storage configuration has no entry %q (it holds %T there); Config.Databases names it", nameId, storage[nameId])
	}
	t, ok := entry["database_type"].(string)
	if !ok {
		return "", fmt.Errorf("reset: storage entry %q: database_type is %T (%v), want a string such as postgresql", nameId, entry["database_type"], entry["database_type"])
	}
	return t, nil
}

// disableRedisConnections turns off connecting at start for every entry of the "redis" configuration; with no such
// configuration there is nothing to turn off.
func disableRedisConnections() error {
	c, ok := configuration.Manager.Configurations["redis"]
	if !ok || c == nil || c.Data == nil {
		return nil
	}
	for k, v := range *c.Data {
		entry, ok := v.(utils.JSON)
		if !ok {
			return fmt.Errorf("reset: redis configuration entry %q is %T, want an object", k, v)
		}
		entry["must_connected"] = false
		entry["is_connect_at_start"] = false
	}
	return nil
}
