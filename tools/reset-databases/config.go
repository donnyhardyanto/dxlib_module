package resetdatabases

import (
	"io/fs"

	"github.com/donnyhardyanto/dxlib/base"
)

// Config holds all configuration for the database reset tool
type Config struct {
	// Project identification
	ProjectName        string
	ProjectDescription string

	// Confirmation settings
	ConfirmationKey1 string
	ConfirmationKey2 string

	// Databases to reset
	Databases []DatabaseConfig

	// Callbacks for project-specific logic
	OnDefineConfiguration func() error
	OnDefineSetVariables  func() error
	OnSeed                func() error

	// Environment variable customization
	EnvVarPrefix string // e.g., "MY_PROJECT" generates "MY_PROJECT_IS_DEV", "MY_PROJECT_RESET_DELETE_AND_CREATE_DB"

	// DDL output settings
	DDLOutputFolder string // default: "."

	// Redis configuration handling (optional)
	DisableRedisConnections bool // default: true

	// Framework turns on the generic reset framework (environment markers, the rules table, a plan before the
	// confirmation, migrations up and down, seed files in an object store). nil keeps the behaviour of the tool
	// before it, unchanged. With it set, the databases must be PostgreSQL and each needs Migrations.
	Framework *Framework
}

// DatabaseConfig represents a single database to reset
type DatabaseConfig struct {
	// Identification
	NameId      string // e.g., "config" (key in databases.Manager.Databases)
	DisplayName string // e.g., "Config Database" (for error messages)

	// Database model
	Model DatabaseModel

	// DDL generation
	CreateDDL func(dbType base.DXDatabaseType) (string, error)

	// SQL content provider
	GetSQLContent func(path string) (string, error)

	// DDL output file name
	DDLOutputFileName string // e.g., "db_my_project_config.sql"

	// Migrations holds the database's migrations (the project's go:embed of a folder of NNNN_name.up.sql and
	// NNNN_name.down.sql). Used only with Config.Framework, where it replaces CreateDDL and GetSQLContent.
	Migrations fs.FS
}

// DatabaseModel interface that all database models must implement
type DatabaseModel interface {
	Init() error
}
