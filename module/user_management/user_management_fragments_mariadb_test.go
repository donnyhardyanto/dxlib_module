package user_management

// Runs against a real MariaDB, as tools/test-mariadb.sh starts one; skipped without it.

import (
	"context"
	"fmt"
	"testing"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
)

// BUG-046 on MariaDB, as TestFragmentsLeaveOutWhatWasTakenAway on PostgreSQL. The tables have the names that dxlib gives
// them, and dxlib reads the fragments through the view of the users, so one set of tables serves both (BUG-086).
func TestMariaDBFragmentsLeaveOutWhatWasTakenAway(t *testing.T) {
	nameId, d := newMariaDBTestDatabase(t)
	um := &DxmUserManagement{}
	um.Init(nameId, nil)
	exec := (&schemaStore{t, um, d}).exec
	tables := []struct{ name, columns string }{
		{"user", "id bigint, is_deleted boolean NOT NULL DEFAULT false"},
		{"organization", "id bigint, is_deleted boolean NOT NULL DEFAULT false"},
		{"role", "id bigint, nameid varchar(50), name varchar(50), is_deleted boolean NOT NULL DEFAULT false"},
		{"user_organization_membership", "user_id bigint, organization_id bigint, order_index bigint, is_deleted boolean NOT NULL DEFAULT false"},
		{"user_role_membership", "user_id bigint, role_id bigint, is_deleted boolean NOT NULL DEFAULT false"},
	}
	t.Cleanup(func() {
		_, _ = d.Connection.Exec("DROP VIEW IF EXISTS `user_management.v_user`")
		for _, table := range tables {
			_, _ = d.Connection.Exec("DROP TABLE IF EXISTS `user_management." + table.name + "`")
		}
	})
	for _, table := range tables {
		exec("CREATE TABLE `user_management." + table.name + "` (" + table.columns + ")")
	}
	exec("CREATE VIEW `user_management.v_user` AS SELECT u.id, u.is_deleted, " +
		OrganizationIdsFragment(base.DXDatabaseTypeMariaDB, "u.id") + " AS organization_ids, " +
		RoleNamesTextFragment(base.DXDatabaseTypeMariaDB, "u.id") + " AS role_names_text, " +
		RoleNameidsTextFragment(base.DXDatabaseTypeMariaDB, "u.id") + " AS role_nameids_text FROM `user_management.user` u")
	exec("INSERT INTO `user_management.user` (id) VALUES (7)")
	exec("INSERT INTO `user_management.organization` (id) VALUES (1), (2)")
	exec("INSERT INTO `user_management.role` (id, nameid, name) VALUES (1, 'ADMIN', 'Administrator'), (2, 'CLERK', 'Clerk')")
	exec("INSERT INTO `user_management.user_organization_membership` (user_id, organization_id, order_index) VALUES (7, 1, 2), (7, 2, 1)")
	exec("INSERT INTO `user_management.user_role_membership` (user_id, role_id) VALUES (7, 1), (7, 2)")

	check := func(when string, want ...string) {
		t.Helper()
		columns := []string{"organization_ids", "role_names_text", "role_nameids_text"}
		_, user, err := um.User.SelectOne(context.Background(), &log.Log, columns, utils.JSON{"id": int64(7)}, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if user == nil {
			t.Fatalf("%s: the view has no user 7", when)
		}
		for i, column := range columns {
			got := ""
			switch v := user[column].(type) {
			case nil:
			case []byte:
				got = string(v)
			default:
				got = fmt.Sprint(v)
			}
			if got != want[i] {
				t.Errorf("%s, %s: %q, want %q", when, column, got, want[i])
			}
		}
	}
	all, left := []string{"[2,1]", "Administrator, Clerk", "ADMIN, CLERK"}, []string{"[1]", "Administrator", "ADMIN"}
	check("nothing is deleted", all...)
	for _, c := range []struct{ when, organization, role string }{
		{"the memberships are deleted", "`user_management.user_organization_membership` SET is_deleted = %s WHERE organization_id = 2", "`user_management.user_role_membership` SET is_deleted = %s WHERE role_id = 2"},
		{"the organization and the role are deleted", "`user_management.organization` SET is_deleted = %s WHERE id = 2", "`user_management.role` SET is_deleted = %s WHERE id = 2"},
	} {
		for _, q := range []string{c.organization, c.role} {
			exec("UPDATE " + fmt.Sprintf(q, "true"))
		}
		check(c.when, left...)
		for _, q := range []string{c.organization, c.role} {
			exec("UPDATE " + fmt.Sprintf(q, "false"))
		}
	}
	exec("UPDATE `user_management.user_organization_membership` SET is_deleted = true")
	exec("UPDATE `user_management.user_role_membership` SET is_deleted = true")
	check("no membership is left", "[]", "", "")
}
