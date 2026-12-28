package user_management

func getMariaDBOrganizationIdsFragment(userIdRef string) string {
	return `(SELECT CONCAT('[', IFNULL(GROUP_CONCAT(uom2.organization_id ORDER BY uom2.order_index SEPARATOR ','), ''), ']')
        FROM user_management.user_organization_membership uom2
                 JOIN user_management.organization uom2o ON uom2.organization_id = uom2o.id
        WHERE uom2.user_id = ` + userIdRef + ` AND uom2.is_deleted = 0 AND uom2o.is_deleted = 0)`
}

func getMariaDBRoleNamesTextFragment(userIdRef string) string {
	return `(SELECT GROUP_CONCAT(DISTINCT r.name ORDER BY r.name SEPARATOR ', ')
        FROM user_management.user_role_membership urm2
                 JOIN user_management.role r ON urm2.role_id = r.id
        WHERE urm2.user_id = ` + userIdRef + ` AND urm2.is_deleted = 0 AND r.is_deleted = 0)`
}

func getMariaDBRoleNameidsTextFragment(userIdRef string) string {
	return `(SELECT GROUP_CONCAT(DISTINCT r.nameid ORDER BY r.nameid SEPARATOR ', ')
        FROM user_management.user_role_membership urm2
                 JOIN user_management.role r ON urm2.role_id = r.id
        WHERE urm2.user_id = ` + userIdRef + ` AND urm2.is_deleted = 0 AND r.is_deleted = 0)`
}
