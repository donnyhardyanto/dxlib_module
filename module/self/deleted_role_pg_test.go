package self

// These tests run against a real PostgreSQL, see privilege_refresh_pg_test.go. Without it they are skipped.

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib/utils/lv"
	"github.com/donnyhardyanto/dxlib_module/v2/module/permission_table"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
)

// deleteTestRole marks the role of the test user as deleted, as Role.SoftDelete of a service does. The membership and
// the privileges of the role stay as they are.
func deleteTestRole(t *testing.T) {
	t.Helper()
	aepr, _ := signedInRequest()
	if _, err := user_management.ModuleUserManagement.Role.SoftDelete(aepr.Context, &aepr.Log, utils.JSON{"id": int64(5)}); err != nil {
		t.Fatalf("soft delete of the role: %v", err)
	}
}

// BUG-047: a role that is marked as deleted gives no privilege, in none of the six handlers that make a session.
func TestSignInGivesNoPrivilegeOfADeletedRole(t *testing.T) {
	savedPack := api.OnE2EEPrekeyPack
	t.Cleanup(func() { api.OnE2EEPrekeyPack = savedPack })
	api.OnE2EEPrekeyPack = func(*api.DXAPIEndPointRequest, string, []byte, []byte, ...*lv.LV) (string, error) {
		return "00", nil
	}
	for _, handler := range signInHandlers() {
		for _, deleted := range []bool{false, true} {
			name := handler.name + " with the role"
			if deleted {
				name = handler.name + " with the role deleted"
			}
			t.Run(name, func(t *testing.T) {
				s, store := newPrivilegeRefresh(t, "'en'")
				s.OnAuthenticateUser = authenticateTestUser
				if deleted {
					deleteTestRole(t)
				}
				rec, err := handler.call(t, s)
				if err != nil || rec.Code != http.StatusOK {
					t.Fatalf("sign-in: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
				}
				var session utils.JSON
				if err := json.Unmarshal([]byte(store.values[store.lastWritten]), &session); err != nil || session["session_key"] != store.lastWritten {
					t.Fatalf("the last write, %s, is no session: %v", store.lastWritten, err)
				}
				privileges, _ := session["user_effective_privilege_ids"].(map[string]any)
				roles, _ := session["user_role_memberships"].([]any)
				if _, has := privileges[refreshTestKept]; has == deleted || (len(roles) == 0) != deleted {
					t.Errorf("the session holds the privileges %v and the role memberships %v", privileges, roles)
				}
			})
		}
	}
}

// BUG-047: a live session loses the privileges of a deleted role when it is reloaded.
func TestPrivilegeRefreshRefusesThePrivilegeOfADeletedRole(t *testing.T) {
	s, _ := newPrivilegeRefresh(t, "'en'")
	deleteTestRole(t)
	aepr, rec := signedInRequest(refreshTestKept)
	if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); err == nil || rec.Code != http.StatusForbidden {
		t.Errorf("a request with the privilege of the deleted role: error %v, status %d, want 403", err, rec.Code)
	}
}

// BUG-047: a user keeps the privileges of a second role when the first is deleted, and a restored role gives its own again.
func TestADeletedRoleTakesOnlyItsOwnPrivileges(t *testing.T) {
	s, store := newPrivilegeRefresh(t, "'en'")
	execSQL(t, "INSERT INTO %s.role VALUES (6, 'uid-6', 'CLEANER')")
	execSQL(t, "INSERT INTO %s.user_role_membership VALUES (2, 'uid-2', 7, 6)")
	execSQL(t, "INSERT INTO %s.role_privilege VALUES (2, 'uid-2', 6, 12, '"+refreshTestRemoved+"')")
	check := func(version, when string, wantOfRole5 int) {
		t.Helper()
		store.values[refreshTestVersionKey] = version // the raise after a change of rights
		for privilege, want := range map[string]int{refreshTestKept: wantOfRole5, refreshTestRemoved: http.StatusOK} {
			aepr, rec := signedInRequest(privilege)
			if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); rec.Code != want || (err == nil) != (want == http.StatusOK) {
				t.Errorf("%s, %s: error %v, status %d, want %d", when, privilege, err, rec.Code, want)
			}
		}
	}
	deleteTestRole(t)
	check("3", "the role is deleted", http.StatusForbidden)
	execSQL(t, "UPDATE %s.role SET is_deleted = false WHERE id = 5")
	check("4", "the role is restored", http.StatusOK)
}

// BUG-047: the permission table leaves out a deleted role, as the sign-in does, and still refuses a grant to a role that
// does not exist.
func TestPermissionTableLeavesOutADeletedRole(t *testing.T) {
	newPrivilegeRefresh(t, "'en'")
	execSQL(t, "INSERT INTO %s.role VALUES (6, 'uid-6', 'CLEANER')")
	execSQL(t, "INSERT INTO %s.role_privilege VALUES (2, 'uid-2', 6, 12, '"+refreshTestRemoved+"')")
	check := func(want ...permission_table.Grant) {
		t.Helper()
		aepr, _ := signedInRequest()
		if got, err := permission_table.ReadGrants(aepr.Context, &aepr.Log); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("grants %v, error %v, want %v", got, err, want)
		}
	}
	cleaner := permission_table.Grant{Role: "CLEANER", Permission: refreshTestRemoved}
	check(permission_table.Grant{Role: "REPORTER", Permission: refreshTestKept}, cleaner)
	deleteTestRole(t)
	check(cleaner)

	execSQL(t, "INSERT INTO %s.role_privilege VALUES (3, 'uid-3', 9, 12, '"+refreshTestRemoved+"')")
	aepr, _ := signedInRequest()
	if _, err := permission_table.ReadGrants(aepr.Context, &aepr.Log); err == nil || !strings.Contains(err.Error(), "role 9") {
		t.Errorf("a grant to a role that does not exist: error %v, want one that names role 9", err)
	}
}
