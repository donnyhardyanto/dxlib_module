// Package enginetest helps the tests that run on every database engine. tools/test-activity-record.sh starts the
// engines and sets the variables. The tests of an engine without its variable are skipped.
package enginetest

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/models"
	"github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

const variable = "DXLIB_MODULE_TEST_ACTIVITY_"

// Engine is one database engine of the tests.
type Engine struct {
	Name string
	Type base.DXDatabaseType
	// admin is the account, and its database for the first connection.
	admin, adminDatabase string
	// options are the ConnectionOptions. The session is not in UTC where the engine has a time zone for a session.
	options string
}

// Engines are all engines that dxlib_module supports.
var Engines = []Engine{
	{"POSTGRES", base.DXDatabaseTypePostgreSQL, "postgres", "postgres", "sslmode=disable timezone=Asia/Jakarta"},
	{"MARIADB", base.DXDatabaseTypeMariaDB, "root", "mysql", "time_zone=%27%2B07%3A00%27"},
	{"SQLSERVER", base.DXDatabaseTypeSQLServer, "sa", "master", "encrypt=disable"},
	{"ORACLE", base.DXDatabaseTypeOracle, "system", "FREEPDB1", ""},
}

var count atomic.Int64

func (e Engine) connect(t *testing.T, database string) *databases.DXDatabase {
	t.Helper()
	d := databases.Manager.NewDatabase(fmt.Sprintf("engine-test-%s-%d-%d", strings.ToLower(e.Name), time.Now().UnixNano(), count.Add(1)), false, false)
	d.DatabaseType = e.Type
	d.Address = os.Getenv(variable + e.Name)
	d.UserName = e.admin
	d.UserPassword = os.Getenv(variable + "PASSWORD")
	d.DatabaseName = database
	d.ConnectionOptions = e.options
	d.IsConfigured = true
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString = cs
	d.NonSensitiveConnectionString = "test"
	if err = d.Connect(); err != nil {
		t.Fatalf("%s: %v", e.Name, err)
	}
	t.Cleanup(func() { _ = d.Disconnect() })
	return d
}

// Each runs f on every engine that is started, each time with an empty database. On Oracle the schemas are users, and
// they are made again.
func Each(t *testing.T, oracleSchemas []string, f func(t *testing.T, d *databases.DXDatabase)) {
	t.Helper()
	for _, e := range Engines {
		t.Run(e.Name, func(t *testing.T) {
			if os.Getenv(variable+e.Name) == "" {
				t.Skipf("%s%s is not set; run tools/test-activity-record.sh", variable, e.Name)
			}
			admin := e.connect(t, e.adminDatabase)
			if e.Type == base.DXDatabaseTypeOracle {
				Run(t, admin, "CREATE OR REPLACE TRIGGER system.session_not_in_utc AFTER LOGON ON DATABASE BEGIN EXECUTE IMMEDIATE 'ALTER SESSION SET TIME_ZONE = ''+07:00'''; END;")
				for _, s := range oracleSchemas {
					Run(t, admin, "DROP USER IF EXISTS "+s+" CASCADE", "CREATE USER "+s+" NO AUTHENTICATION QUOTA UNLIMITED ON users")
				}
				f(t, e.connect(t, e.adminDatabase))
				return
			}
			name := fmt.Sprintf("engine_test_%d_%d", time.Now().UnixNano(), count.Add(1))
			create := "CREATE DATABASE " + name
			switch e.Type {
			case base.DXDatabaseTypeSQLServer:
				create += " COLLATE Latin1_General_100_CI_AS_SC_UTF8"
			case base.DXDatabaseTypeMariaDB:
				create += " CHARACTER SET utf8mb4"
			}
			Run(t, admin, create)
			f(t, e.connect(t, name))
		})
	}
}

// Run runs statements without parameters.
func Run(t *testing.T, d *databases.DXDatabase, statements ...string) {
	t.Helper()
	for _, s := range statements {
		if _, err := d.Connection.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// Exec runs a statement with parameters that must change n rows.
func Exec(t *testing.T, d *databases.DXDatabase, n int64, statement string, args utils.JSON) {
	t.Helper()
	changed, err := enginesql.OnDatabase(d).Exec(context.Background(), statement, args)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	if changed != n {
		t.Fatalf("%s: changed %d rows, want %d", statement, changed, n)
	}
}

// Column is a column of a table that dxlib's models describe.
type Column struct {
	Name  string
	Type  types.DataType
	Flags string // "pk", "nn" for NOT NULL, "u" for UNIQUE, "d" for the default of the type
}

func withDefault(t types.DataType, defaults map[base.DXDatabaseType]string) types.DataType {
	t.DefaultValueByDatabaseType = defaults
	return t
}

// The types of the columns with a default.
var (
	UID = withDefault(types.DataTypeString255, types.DataTypeUID.DefaultValueByDatabaseType)
	Now = withDefault(types.DataTypeISO8601, map[base.DXDatabaseType]string{
		base.DXDatabaseTypePostgreSQL: "CURRENT_TIMESTAMP",
		base.DXDatabaseTypeSQLServer:  "SYSDATETIMEOFFSET()",
		base.DXDatabaseTypeOracle:     "SYSTIMESTAMP",
		base.DXDatabaseTypeMariaDB:    "DATE_FORMAT(UTC_TIMESTAMP(6), '%Y-%m-%dT%H:%i:%s.%f000Z')",
	})
	False = withDefault(types.DataTypeBool, map[base.DXDatabaseType]string{
		base.DXDatabaseTypePostgreSQL: "false", base.DXDatabaseTypeMariaDB: "false",
		base.DXDatabaseTypeSQLServer: "0", base.DXDatabaseTypeOracle: "0",
	})
)

// Table gives the model of a table with the name schema.table.
func Table(name string, columns []Column) *models.ModelDBTable {
	schema, table, _ := strings.Cut(name, ".")
	fields := map[string]*models.ModelDBField{}
	for i, c := range columns {
		has := func(flag string) bool { return slices.Contains(strings.Fields(c.Flags), flag) }
		// IsAutoIncrement makes the model write the default of the type.
		fields[c.Name] = &models.ModelDBField{Order: i, Type: c.Type, IsPrimaryKey: has("pk"), IsNotNull: has("nn"), IsUnique: has("u"), IsAutoIncrement: has("d")}
	}
	return models.NewModelDBTable(&models.ModelDBSchema{Name: schema}, table, 1, fields, models.ModelDBTDEConfig{})
}

// Index gives the model of an index.
func Index(table *models.ModelDBTable, name string, unique bool, columns ...string) *models.ModelDBIndex {
	list := make([]models.ModelDBIndexColumn, 0, len(columns))
	for _, c := range columns {
		list = append(list, models.ModelDBIndexColumn{Name: c})
	}
	return models.NewModelDBIndexForTable(table, name, 1, list, unique)
}

// Model is a table or an index of dxlib's models.
type Model interface {
	CreateDDL(base.DXDatabaseType) (string, error)
}

// CheckStatements checks that the statements have each statement of the models, that each other statement is one of
// others, and that nothing is missing or double.
func CheckStatements(t *testing.T, databaseType base.DXDatabaseType, statements []string, modelsWanted []Model, others ...string) {
	t.Helper()
	wanted := slices.Clone(others)
	for _, m := range modelsWanted {
		text, err := m.CreateDDL(databaseType)
		if err != nil {
			t.Fatal(err)
		}
		wanted = append(wanted, enginesql.Statements(text)...)
	}
	for _, w := range wanted {
		if !slices.Contains(statements, w) {
			t.Errorf("the file has no statement\n%s", w)
		}
	}
	for _, s := range statements {
		if !slices.Contains(wanted, s) {
			t.Errorf("the file has a statement that the models do not give\n%s", s)
		}
	}
	if len(statements) != len(wanted) {
		t.Errorf("the file has %d statements, want %d", len(statements), len(wanted))
	}
}

// Quote gives a name as the models write it.
func Quote(databaseType base.DXDatabaseType, name string) string {
	return enginesql.Queries{Type: databaseType}.Column(name)
}

// QuoteTable gives the name schema.table as the models write it.
func QuoteTable(databaseType base.DXDatabaseType, name string) string {
	if databaseType == base.DXDatabaseTypeMariaDB {
		return Quote(databaseType, name)
	}
	schema, table, _ := strings.Cut(name, ".")
	return Quote(databaseType, schema) + "." + Quote(databaseType, table)
}

// SchemaStatement gives the statement that makes a schema, or nothing on an engine without one.
func SchemaStatement(databaseType base.DXDatabaseType, schema string) []string {
	switch databaseType {
	case base.DXDatabaseTypePostgreSQL:
		return []string{`CREATE SCHEMA IF NOT EXISTS "` + schema + `"`}
	case base.DXDatabaseTypeSQLServer:
		return []string{"IF SCHEMA_ID('" + schema + "') IS NULL EXEC('CREATE SCHEMA [" + schema + "]')"}
	}
	return nil
}

// CheckStatement gives the statement for a column that takes only these values.
func CheckStatement(databaseType base.DXDatabaseType, table, column string, values ...string) string {
	_, name, _ := strings.Cut(table, ".")
	return "ALTER TABLE " + QuoteTable(databaseType, table) + " ADD CONSTRAINT " + Quote(databaseType, name+"_"+column+"_check") +
		" CHECK (" + Quote(databaseType, column) + " IN ('" + strings.Join(values, "', '") + "'))"
}
