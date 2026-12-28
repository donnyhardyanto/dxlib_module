package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it (see
// user_management_rehash_pg_test.go).

import (
	"testing"

	"github.com/donnyhardyanto/dxlib/base"
)

// BUG-046: an organization or a role that was taken away from the user is in none of the three fragments, whether the
// membership is marked as deleted or the organization or the role itself. The columns of v_user give the same.
func TestFragmentsLeaveOutWhatWasTakenAway(t *testing.T) {
	const organizations, names, nameids = "organizations", "names", "nameids"
	columns := map[string]string{organizations: "organization_ids", names: "role_names_text", nameids: "role_nameids_text"}
	for _, c := range []struct {
		name    string
		removal string
		want    map[string]string
	}{
		{"nothing", "", map[string]string{organizations: "{2,1}", names: "Administrator, Clerk", nameids: "ADMIN, CLERK"}},
		{"organization membership", `UPDATE user_management.user_organization_membership SET is_deleted = true WHERE organization_id = 2`,
			map[string]string{organizations: "{1}", names: "Administrator, Clerk", nameids: "ADMIN, CLERK"}},
		{"organization", `UPDATE user_management.organization SET is_deleted = true WHERE id = 2`,
			map[string]string{organizations: "{1}", names: "Administrator, Clerk", nameids: "ADMIN, CLERK"}},
		{"role membership", `UPDATE user_management.user_role_membership SET is_deleted = true WHERE role_id = 2`,
			map[string]string{organizations: "{2,1}", names: "Administrator", nameids: "ADMIN"}},
		{"role", `UPDATE user_management.role SET is_deleted = true WHERE id = 2`,
			map[string]string{organizations: "{2,1}", names: "Administrator", nameids: "ADMIN"}},
		{"all memberships", `UPDATE user_management.user_organization_membership SET is_deleted = true; UPDATE user_management.user_role_membership SET is_deleted = true`,
			map[string]string{organizations: "{}", names: "<null>", nameids: "<null>"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSchemaStore(t, nil, "")
			s.fill()
			s.exec(`INSERT INTO user_management.user_organization_membership (user_id, organization_id, order_index) VALUES (1, 1, 2), (1, 2, 1)`)
			s.exec(`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id) VALUES (1, 1, 1), (1, 1, 2)`)
			if c.removal != "" {
				s.exec(c.removal)
			}
			for fragment, sql := range map[string]string{
				organizations: OrganizationIdsFragment(base.DXDatabaseTypePostgreSQL, "u.id"),
				names:         RoleNamesTextFragment(base.DXDatabaseTypePostgreSQL, "u.id"),
				nameids:       RoleNameidsTextFragment(base.DXDatabaseTypePostgreSQL, "u.id"),
			} {
				if got := s.text(`SELECT (` + sql + `)::text FROM user_management.user u WHERE u.id = 1`); got != c.want[fragment] {
					t.Errorf("%s: %q, want %q", fragment, got, c.want[fragment])
				}
				s.want(c.want[fragment], `SELECT `+columns[fragment]+`::text FROM user_management.v_user WHERE id = 1`)
			}
		})
	}
}

// BUG-046: v_user names the first organization that is left, and v_organization lists no role that was taken away.
func TestViewsLeaveOutWhatWasTakenAway(t *testing.T) {
	s := newSchemaStore(t, nil, "")
	s.fill()
	s.exec(`INSERT INTO user_management.user_organization_membership (user_id, organization_id, order_index, membership_number) VALUES (1, 1, 2, 'M-1'), (1, 2, 1, 'M-2')`)
	s.exec(`INSERT INTO user_management.organization_role (organization_id, role_id) VALUES (1, 1), (1, 2)`)
	const first = `SELECT concat_ws(' ', membership_number, organization_name, organization_type) FROM user_management.v_user WHERE id = 1`
	const roles = `SELECT concat_ws('; ', role_names_text, role_nameids_text) FROM user_management.v_organization WHERE id = 1`
	s.want("M-2 North UNIT", first)
	s.want("Administrator, Clerk; ADMIN, CLERK", roles)
	s.exec(`UPDATE user_management.organization SET is_deleted = true WHERE id = 2`)
	s.exec(`UPDATE user_management.role SET is_deleted = true WHERE id = 2`)
	s.want("M-1 Root ROOT", first)
	s.want("Administrator; ADMIN", roles)
}
