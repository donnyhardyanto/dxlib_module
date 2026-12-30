package user_management

// Runs against a real MariaDB, as tools/test-mariadb.sh starts one; skipped without it.

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
)

// newMariaDBTestDatabase connects to the database that the script makes. dxlib names a table of a schema there with one
// name that has the dot in it, `user_management.user`, so a test puts the whole name in backticks.
func newMariaDBTestDatabase(t *testing.T) (nameId string, d *databases.DXDatabase) {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_MARIADB")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_MARIADB is not set; run tools/test-mariadb.sh")
	}
	nameId = fmt.Sprintf("user-management-mariadb-test-%d", time.Now().UnixNano())
	d = databases.Manager.NewDatabase(nameId, false, false)
	d.DatabaseType = base.DXDatabaseTypeMariaDB
	d.Address, d.UserName, d.UserPassword = addr, "root", os.Getenv("DXLIB_MODULE_TEST_MARIADB_ROOT_PASSWORD")
	d.DatabaseName = "form_number_management"
	d.IsConfigured = true
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString, d.NonSensitiveConnectionString = cs, "test"
	if err := d.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Disconnect() })
	return nameId, d
}

// BUG-085: MariaDB gives is_deleted as a number, and the four handlers of a user's state refused every user.
func TestMariaDBUserStateHandlers(t *testing.T) {
	nameId, d := newMariaDBTestDatabase(t)
	um := &DxmUserManagement{}
	um.Init(nameId, nil)
	s := &schemaStore{t, um, d}
	t.Cleanup(func() {
		_, _ = d.Connection.Exec("DROP VIEW IF EXISTS `user_management.v_user`")
		_, _ = d.Connection.Exec("DROP TABLE IF EXISTS `user_management.user`")
	})
	s.exec("CREATE TABLE `user_management.user` (id bigint AUTO_INCREMENT PRIMARY KEY, uid varchar(50), loginid varchar(50), status varchar(20)," +
		" is_deleted boolean NOT NULL DEFAULT false, created_at datetime(6), created_by_user_id varchar(50), created_by_user_nameid varchar(50)," +
		" last_modified_at datetime(6), last_modified_by_user_id varchar(50), last_modified_by_user_nameid varchar(50))")
	s.exec("CREATE VIEW `user_management.v_user` AS SELECT * FROM `user_management.user`")
	s.exec("INSERT INTO `user_management.user` (uid, loginid, status) VALUES ('uid-1', 'first', 'ACTIVE')")

	const live, suspended, deleted = "ACTIVE 0", "SUSPENDED 0", "DELETED 1"
	for _, c := range []struct {
		name         string
		do           handler
		before, want string
		refusal      string // a part of the error, "" when the handler answers 200
	}{
		{"UserSuspend", um.UserSuspend, live, suspended, ""},
		{"UserActivate", um.UserActivate, suspended, live, ""},
		{"UserDelete", um.UserDelete, live, deleted, ""},
		{"UserUndelete", um.UserUndelete, deleted, live, ""},
		{"UserSuspend of a deleted user", um.UserSuspend, deleted, deleted, "USER_NOT_FOUND"},
		{"UserActivate of a deleted user", um.UserActivate, deleted, deleted, "USER_NOT_FOUND"},
		{"UserDelete of a deleted user", um.UserDelete, deleted, deleted, "USER_NOT_FOUND"},
		{"UserUndelete of a user that is not deleted", um.UserUndelete, live, live, "USER_IS_NOT_DELETED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &schemaStore{t, um, d}
			status, isDeleted, _ := strings.Cut(c.before, " ")
			s.exec("UPDATE `user_management.user` SET status = ?, is_deleted = "+isDeleted, status)
			code, body, err := s.send(c.do, map[string]any{"id": int64(1)})
			switch {
			case c.refusal == "" && (err != nil || code != 200):
				t.Errorf("error %v, answer %d %s, want 200", err, code, body)
			case c.refusal != "" && (err == nil || !strings.Contains(err.Error(), c.refusal)):
				t.Errorf("error %v, want %s", err, c.refusal)
			}
			s.want(c.want, "SELECT concat(status, ' ', is_deleted) FROM `user_management.user` WHERE id = 1")
		})
	}
}
