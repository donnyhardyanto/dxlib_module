package user_management

// Runs against a real MariaDB, as tools/test-mariadb.sh starts one; skipped without it.

import (
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
)

// BUG-046 on MariaDB, as TestFragmentsLeaveOutWhatWasTakenAway on PostgreSQL.
func TestMariaDBFragmentsLeaveOutWhatWasTakenAway(t *testing.T) {
	addr := os.Getenv("DXLIB_MODULE_TEST_MARIADB")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_MARIADB is not set; run tools/test-mariadb.sh")
	}
	d := databases.Manager.NewDatabase(fmt.Sprintf("user-management-fragments-test-%d", time.Now().UnixNano()), false, false)
	d.DatabaseType = base.DXDatabaseTypeMariaDB
	d.Address, d.UserName, d.UserPassword = addr, "root", os.Getenv("DXLIB_MODULE_TEST_MARIADB_ROOT_PASSWORD")
	d.DatabaseName = "form_number_management" // the database the script makes; the test makes its own beside it
	d.IsConfigured = true
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString, d.NonSensitiveConnectionString = cs, "test"
	if err := d.Connect(); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() {
		_, _ = d.Connection.Exec("DROP DATABASE IF EXISTS user_management")
		_ = d.Disconnect()
	})
	exec("CREATE DATABASE user_management")
	for _, q := range []string{
		"organization (id bigint, is_deleted boolean NOT NULL DEFAULT false)",
		"role (id bigint, nameid varchar(50), name varchar(50), is_deleted boolean NOT NULL DEFAULT false)",
		"user_organization_membership (user_id bigint, organization_id bigint, order_index bigint, is_deleted boolean NOT NULL DEFAULT false)",
		"user_role_membership (user_id bigint, role_id bigint, is_deleted boolean NOT NULL DEFAULT false)",
	} {
		exec("CREATE TABLE user_management." + q)
	}
	exec("INSERT INTO user_management.organization (id) VALUES (1), (2)")
	exec("INSERT INTO user_management.role (id, nameid, name) VALUES (1, 'ADMIN', 'Administrator'), (2, 'CLERK', 'Clerk')")
	exec("INSERT INTO user_management.user_organization_membership (user_id, organization_id, order_index) VALUES (7, 1, 2), (7, 2, 1)")
	exec("INSERT INTO user_management.user_role_membership (user_id, role_id) VALUES (7, 1), (7, 2)")

	check := func(when string, want ...string) {
		t.Helper()
		for i, fragment := range []string{
			OrganizationIdsFragment(base.DXDatabaseTypeMariaDB, "7"),
			RoleNamesTextFragment(base.DXDatabaseTypeMariaDB, "7"),
			RoleNameidsTextFragment(base.DXDatabaseTypeMariaDB, "7"),
		} {
			var got sql.NullString
			if err := d.Connection.QueryRow("SELECT " + fragment).Scan(&got); err != nil {
				t.Fatalf("%s: %v", fragment, err)
			}
			if got.String != want[i] {
				t.Errorf("%s: %q, want %q", when, got.String, want[i])
			}
		}
	}
	all, left := []string{"[2,1]", "Administrator, Clerk", "ADMIN, CLERK"}, []string{"[1]", "Administrator", "ADMIN"}
	check("nothing is deleted", all...)
	for _, c := range []struct{ when, organization, role string }{
		{"the memberships are deleted", "user_organization_membership SET is_deleted = %s WHERE organization_id = 2", "user_role_membership SET is_deleted = %s WHERE role_id = 2"},
		{"the organization and the role are deleted", "organization SET is_deleted = %s WHERE id = 2", "role SET is_deleted = %s WHERE id = 2"},
	} {
		for _, q := range []string{c.organization, c.role} {
			exec("UPDATE user_management." + fmt.Sprintf(q, "true"))
		}
		check(c.when, left...)
		for _, q := range []string{c.organization, c.role} {
			exec("UPDATE user_management." + fmt.Sprintf(q, "false"))
		}
	}
	exec("UPDATE user_management.user_organization_membership SET is_deleted = true")
	exec("UPDATE user_management.user_role_membership SET is_deleted = true")
	check("no membership is left", "[]", "", "")
}
