package user_management

import (
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/base"
)

// BUG-046: in each database the three fragments compare the mark of the membership and the mark of the organization or
// the role. PostgreSQL and MariaDB also run them (user_management_fragments_pg_test.go and
// user_management_fragments_mariadb_test.go); for SQL Server and Oracle this checks the text only.
func TestFragmentsCheckBothMarks(t *testing.T) {
	for _, dbType := range []base.DXDatabaseType{base.DXDatabaseTypePostgreSQL, base.DXDatabaseTypePostgresSQLV2,
		base.DXDatabaseTypeMariaDB, base.DXDatabaseTypeSQLServer, base.DXDatabaseTypeOracle} {
		mark := func(alias string) string { return " AND " + alias + ".is_deleted = 0" }
		role := "r"
		switch dbType {
		case base.DXDatabaseTypePostgreSQL, base.DXDatabaseTypePostgresSQLV2:
			mark = func(alias string) string { return " AND NOT " + alias + ".is_deleted" }
		case base.DXDatabaseTypeSQLServer:
			role = "r2"
		}
		for name, c := range map[string]struct{ sql, membership, target string }{
			"organization ids": {OrganizationIdsFragment(dbType, "u.id"), "uom2", "uom2o"},
			"role names":       {RoleNamesTextFragment(dbType, "u.id"), "urm2", role},
			"role nameids":     {RoleNameidsTextFragment(dbType, "u.id"), "urm2", role},
		} {
			if want := c.membership + ".user_id = u.id" + mark(c.membership) + mark(c.target) + ")"; !strings.Contains(c.sql, want) {
				t.Errorf("%v, %s: the text has no %q:\n%s", dbType, name, want, c.sql)
			}
		}
	}
}
