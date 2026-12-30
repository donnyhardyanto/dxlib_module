package user_management

import (
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases/db"
)

// mariaDBTable names a table of the schema user_management as dxlib does on MariaDB, which has no schemas: one name with
// the dot in it, in the database of the connection. With user_management.role, MariaDB looks for a table role in a
// database user_management (BUG-086).
func mariaDBTable(name string) string {
	return db.QualifyTableNameForExec(base.DXDatabaseTypeMariaDB, "user_management."+name)
}

func getMariaDBOrganizationIdsFragment(userIdRef string) string {
	return `(SELECT CONCAT('[', IFNULL(GROUP_CONCAT(uom2.organization_id ORDER BY uom2.order_index SEPARATOR ','), ''), ']')
        FROM ` + mariaDBTable("user_organization_membership") + ` uom2
                 JOIN ` + mariaDBTable("organization") + ` uom2o ON uom2.organization_id = uom2o.id
        WHERE uom2.user_id = ` + userIdRef + ` AND uom2.is_deleted = 0 AND uom2o.is_deleted = 0)`
}

func getMariaDBRoleNamesTextFragment(userIdRef string) string {
	return `(SELECT GROUP_CONCAT(DISTINCT r.name ORDER BY r.name SEPARATOR ', ')
        FROM ` + mariaDBTable("user_role_membership") + ` urm2
                 JOIN ` + mariaDBTable("role") + ` r ON urm2.role_id = r.id
        WHERE urm2.user_id = ` + userIdRef + ` AND urm2.is_deleted = 0 AND r.is_deleted = 0)`
}

func getMariaDBRoleNameidsTextFragment(userIdRef string) string {
	return `(SELECT GROUP_CONCAT(DISTINCT r.nameid ORDER BY r.nameid SEPARATOR ', ')
        FROM ` + mariaDBTable("user_role_membership") + ` urm2
                 JOIN ` + mariaDBTable("role") + ` r ON urm2.role_id = r.id
        WHERE urm2.user_id = ` + userIdRef + ` AND urm2.is_deleted = 0 AND r.is_deleted = 0)`
}
