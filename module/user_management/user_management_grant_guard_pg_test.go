package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it.

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
)

type handler = func(*api.DXAPIEndPointRequest) error

// guardStore has these users and roles. Privileges: 1 ORDER.READ, 2 ORDER.APPROVE, 3 EVERYTHING.
//
//	user 1 first   role 2 CLERK (ORDER.READ)
//	user 2 boss    role 1 ADMIN (EVERYTHING)
//	user 3 chief   role 3 APPROVER (ORDER.READ, ORDER.APPROVE)
//	user 4 target  no role
//
// Role 4 EMPTY has no privilege. Each role is one of organization 1.
func guardStore(t *testing.T) *schemaStore {
	t.Helper()
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	for _, q := range []string{
		`INSERT INTO user_management.role (nameid, name) VALUES ('APPROVER', 'Approver'), ('EMPTY', 'Empty')`,
		`INSERT INTO user_management.privilege (nameid, name) VALUES ('ORDER.APPROVE', 'Approve orders'), ('EVERYTHING', 'Everything')`,
		`INSERT INTO user_management.role_privilege (role_id, privilege_id) VALUES (2, 1), (1, 3), (3, 1), (3, 2)`,
		`INSERT INTO user_management.organization_role (organization_id, role_id) VALUES (1, 1), (1, 2), (1, 3), (1, 4), (2, 1)`,
		`INSERT INTO user_management.user (loginid) VALUES ('boss'), ('chief'), ('target')`,
		`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id) VALUES (1, 1, 2), (2, 1, 1), (3, 1, 3)`,
	} {
		s.exec(q)
	}
	return s
}

// as runs a handler as the user callerId (0: no user in the session) and gives its error and the status of its answer.
func (s *schemaStore) as(callerId int64, h handler, params map[string]any) (int, error) {
	aepr, rec := organizationRequest(rootOrganizationId, params)
	if callerId != 0 {
		aepr.LocalData["user_id"] = callerId
	}
	err := h(aepr)
	return rec.Code, err
}

func (s *schemaStore) allowed(what string, callerId int64, h handler, params map[string]any) {
	s.t.Helper()
	if status, err := s.as(callerId, h, params); err != nil || status != http.StatusOK {
		s.t.Errorf("%s: error %v, status %d, want 200", what, err, status)
	}
}

// guarded runs a handler that must be refused with the status and the reason, and gives the answer of the client.
func (s *schemaStore) guarded(what string, callerId int64, h handler, params map[string]any, status int, reason string) string {
	s.t.Helper()
	_, err := s.as(callerId, h, params)
	return wantRefusal(s.t, what, err, status, reason)
}

func wantRefusal(t *testing.T, what string, err error, status int, reason string) string {
	t.Helper()
	var apiErr *api.DXAPIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != status || apiErr.Code != reason || apiErr.Next == "" {
		t.Errorf("%s: error %v, want %d %s with a next step", what, err, status, reason)
		return ""
	}
	return apiErr.Error() + " " + apiErr.Next
}

func give(userId, roleId int64) map[string]any {
	return map[string]any{"user_id": userId, "role_id": roleId, "organization_id": int64(1)}
}

const countMemberships = `SELECT count(*) FROM user_management.user_role_membership WHERE user_id = 4 AND NOT is_deleted`

func TestPostgresCallerMustHoldThePrivilegesOfAGivenRole(t *testing.T) {
	s := guardStore(t)
	um := s.um
	refused := func(what string, callerId, roleId int64) string {
		t.Helper()
		text := s.guarded(what, callerId, um.UserRoleMembershipCreate, give(4, roleId), http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
		s.want("0", countMemberships)
		return text
	}
	allowed := func(what string, callerId, roleId int64) {
		t.Helper()
		s.allowed(what, callerId, um.UserRoleMembershipCreate, give(4, roleId))
		s.want("1", countMemberships)
		s.exec(`DELETE FROM user_management.user_role_membership WHERE user_id = 4`)
	}

	allowed("rule off", 1, 3)
	um.CallerMustHoldGivenPrivileges = true

	text := refused("a role with a privilege more than the caller", 1, 3)
	if !strings.Contains(text, "ORDER.APPROVE") || strings.Contains(text, "ORDER.READ") {
		t.Errorf("the answer must name only the missing privilege: %s", text)
	}
	refused("EVERYTHING by a caller without it", 3, 1)
	refused("no user in the session", 0, 3)
	allowed("the same privileges", 3, 3)
	allowed("fewer privileges", 3, 2)
	allowed("a role without privileges", 1, 4)
	allowed("a caller with EVERYTHING", 2, 3)
	allowed("EVERYTHING by a caller with it", 2, 1)

	// The rights are those in the database now
	for _, c := range []struct{ what, take, restore string }{
		{"the caller's membership is deleted",
			`UPDATE user_management.user_role_membership SET is_deleted = true WHERE user_id = 3`,
			`UPDATE user_management.user_role_membership SET is_deleted = false WHERE user_id = 3`},
		{"the caller's role is deleted",
			`UPDATE user_management.role SET is_deleted = true WHERE id = 3`,
			`UPDATE user_management.role SET is_deleted = false WHERE id = 3`},
		{"the caller is suspended",
			`UPDATE user_management.user SET status = 'SUSPENDED' WHERE id = 3`,
			`UPDATE user_management.user SET status = 'ACTIVE' WHERE id = 3`},
		{"the caller is deleted",
			`UPDATE user_management.user SET is_deleted = true WHERE id = 3`,
			`UPDATE user_management.user SET is_deleted = false WHERE id = 3`},
	} {
		s.exec(c.take)
		refused(c.what, 3, 2)
		s.exec(c.restore)
		allowed("again after: "+c.what, 3, 2)
	}

	// A role of the caller in another organization counts, as in a session
	s.exec(`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id) VALUES (1, 2, 3)`)
	allowed("a role in another organization", 1, 3)
}

func TestPostgresCallerMustHoldTheRoleOfANewUser(t *testing.T) {
	s := guardStore(t)
	s.um.CallerMustHoldGivenPrivileges = true
	const newUsers = `SELECT count(*) FROM user_management.user WHERE id > 4`

	params := func(roleId int64) map[string]any {
		return userParameters("viaV2", map[string]any{"organization_id": int64(1), "role_id": roleId})
	}
	s.guarded("UserCreateV2", 1, s.um.UserCreateV2, params(3), http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
	s.want("0", newUsers)
	s.allowed("UserCreateV2", 3, s.um.UserCreateV2, params(3))
	s.want("1", newUsers)

	_, more := newUserCreatePreKey(t, s.um)
	more["role_id"] = int64(3)
	s.guarded("UserCreate", 1, s.um.UserCreate, userParameters("viaCreate", more), http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
	s.want("1", newUsers)
	_, more = newUserCreatePreKey(t, s.um)
	more["role_id"] = int64(3)
	s.allowed("UserCreate", 3, s.um.UserCreate, userParameters("viaCreate", more))
	s.want("2", newUsers)
}

func TestPostgresCallerMustHoldTheRolesOfABulkFile(t *testing.T) {
	s := guardStore(t)
	const file = "loginid;email;fullname;phonenumber;organization_id;role_id\n" +
		"b1;b1@example.com;B One;0800;1;2\n" +
		"b2;b2@example.com;B Two;0800;1;3\n" +
		"b3;b3@example.com;B Three;0800;1;2\n"
	send := func(callerId int64) error {
		aepr, _ := organizationRequest(rootOrganizationId, nil)
		aepr.LocalData["user_id"] = callerId
		aepr.EffectiveRequestHeader = map[string]string{"Content-Type": "text/csv"}
		aepr.Request.Body = io.NopCloser(strings.NewReader(file))
		return s.um.UserCreateBulk(aepr)
	}
	s.um.CallerMustHoldGivenPrivileges = true
	text := wantRefusal(t, "bulk", send(1), http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
	if !strings.Contains(text, "line 3 of the file") {
		t.Errorf("the answer does not name the line: %s", text)
	}
	s.want("b1", `SELECT string_agg(loginid, ',' ORDER BY id) FROM user_management.user WHERE id > 4`)
	s.exec(`UPDATE user_management.user SET loginid = 'earlier' WHERE loginid = 'b1'`)
	if err := send(3); err != nil {
		t.Errorf("bulk by a caller with the privileges: %v", err)
	}
	s.want("earlier,b1,b2,b3", `SELECT string_agg(loginid, ',' ORDER BY id) FROM user_management.user WHERE id > 4`)
}

func TestPostgresCallerMustHoldAnAddedPrivilege(t *testing.T) {
	s := guardStore(t)
	add := func(privilegeId string) map[string]any {
		return map[string]any{"role_id": "4", "privilege_id": privilegeId}
	}
	const added = `SELECT count(*) FROM user_management.role_privilege WHERE role_id = 4`
	clear := func() { s.exec(`DELETE FROM user_management.role_privilege WHERE role_id = 4`) }

	off := s.call(s.um.RolePrivilegeCreate, add("2"))
	clear()
	s.um.CallerMustHoldGivenPrivileges = true
	s.guarded("not held", 1, s.um.RolePrivilegeCreate, add("2"), http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
	s.guarded("EVERYTHING", 3, s.um.RolePrivilegeCreate, add("3"), http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
	s.guarded("not a number", 2, s.um.RolePrivilegeCreate, add("x"), http.StatusUnprocessableEntity, "INVALID_ID")
	s.guarded("no such privilege", 2, s.um.RolePrivilegeCreate, add("99"), http.StatusUnprocessableEntity, "PRIVILEGE_NOT_FOUND")
	s.exec(`UPDATE user_management.privilege SET is_deleted = true WHERE id = 2`)
	s.guarded("a deleted privilege", 1, s.um.RolePrivilegeCreate, add("2"), http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
	s.exec(`UPDATE user_management.privilege SET is_deleted = false WHERE id = 2`)
	s.want("0", added)

	aepr, rec := organizationRequest(rootOrganizationId, add("2"))
	aepr.LocalData["user_id"] = int64(3)
	if err := s.um.RolePrivilegeCreate(aepr); err != nil {
		t.Fatal(err)
	}
	if a, b := answerShape(t, rec.Body.String()), answerShape(t, off); !reflect.DeepEqual(a, b) {
		t.Errorf("the answer is %s, with the rule off %s", rec.Body.String(), off)
	}
	s.want("1", added)

	// The database refuses it in the same way as with the rule off
	for _, params := range []map[string]any{add("2"), {"role_id": "99", "privilege_id": "2"}} {
		var got [2]*tables.ErrInsertRefused
		for i, on := range []bool{true, false} {
			s.um.CallerMustHoldGivenPrivileges = on
			if _, err := s.as(3, s.um.RolePrivilegeCreate, params); !errors.As(err, &got[i]) {
				t.Fatalf("%v, rule %v: error %v, want a refused insert", params, on, err)
			}
		}
		if got[0].StatusCode != got[1].StatusCode || got[0].Reason != got[1].Reason {
			t.Errorf("%v: %d %s, with the rule off %d %s", params, got[0].StatusCode, got[0].Reason, got[1].StatusCode, got[1].Reason)
		}
	}
}

// lossOfRole is a change that takes ADMIN away from user 2, whose membership has the id 2.
type lossOfRole struct {
	name    string
	handler func(*DxmUserManagement) handler
	params  func(s *schemaStore) map[string]any
}

var lossesOfRole = []lossOfRole{
	{"UserRoleMembershipSoftDelete", func(um *DxmUserManagement) handler { return um.UserRoleMembershipSoftDelete }, idParam(2)},
	{"UserRoleMembershipHardDelete", func(um *DxmUserManagement) handler { return um.UserRoleMembershipHardDelete }, idParam(2)},
	{"UserSuspend", func(um *DxmUserManagement) handler { return um.UserSuspend }, idParam(2)},
	{"UserDelete", func(um *DxmUserManagement) handler { return um.UserDelete }, idParam(2)},
	{"UserDeleteByUid", func(um *DxmUserManagement) handler { return um.UserDeleteByUid }, uidParam("user", 2)},
	{"UserEdit", func(um *DxmUserManagement) handler { return um.UserEdit }, editParam("status")},
	{"UserEdit STATUS", func(um *DxmUserManagement) handler { return um.UserEdit }, editParam("STATUS")},
	{"RoleDelete", func(um *DxmUserManagement) handler { return um.RoleDelete }, idParam(1)},
	{"RoleDeleteByUid", func(um *DxmUserManagement) handler { return um.RoleDeleteByUid }, uidParam("role", 1)},
}

func idParam(id int64) func(*schemaStore) map[string]any {
	return func(*schemaStore) map[string]any { return map[string]any{"id": id} }
}

func uidParam(table string, id int64) func(*schemaStore) map[string]any {
	return func(s *schemaStore) map[string]any {
		return map[string]any{"uid": s.text(`SELECT uid FROM user_management.`+table+` WHERE id = $1`, id)}
	}
}

func editParam(column string) func(*schemaStore) map[string]any {
	return func(*schemaStore) map[string]any {
		return map[string]any{"id": int64(2), "new": utils.JSON{column: UserStatusSuspended}}
	}
}

// state is every row that a loss could change.
func (s *schemaStore) state() string {
	return s.text(`SELECT (SELECT string_agg(u::text, E'\n' ORDER BY id) FROM user_management.user u)
		|| (SELECT string_agg(r::text, E'\n' ORDER BY id) FROM user_management.role r)
		|| (SELECT string_agg(m::text, E'\n' ORDER BY id) FROM user_management.user_role_membership m)`)
}

func TestPostgresTheLastHolderOfAProtectedRoleStays(t *testing.T) {
	for _, c := range lossesOfRole {
		t.Run(c.name, func(t *testing.T) {
			s := guardStore(t)
			h, params := c.handler(s.um), c.params(s)
			s.um.ProtectedRoleNameIds = []string{"APPROVER", "ADMIN"}
			next := nextGiveRole
			if strings.HasPrefix(c.name, "RoleDelete") {
				next = nextUnprotect
			}
			refused := func(what string) {
				t.Helper()
				before := s.state()
				if text := s.guarded(what, 1, h, params, http.StatusConflict, ReasonLastProtectedRoleHolder); !strings.Contains(text, "ADMIN") || !strings.HasSuffix(text, next) {
					t.Errorf("%s: the answer does not name the role or the right next step: %s", what, text)
				}
				if after := s.state(); after != before {
					t.Errorf("%s: the refused change is in the database:\nbefore %s\nafter  %s", what, before, after)
				}
			}
			refused("the only holder")

			// Holders who do not count
			s.exec(`INSERT INTO user_management.user (loginid, status, is_deleted) VALUES ('suspended', 'SUSPENDED', false), ('deleted', 'ACTIVE', true)`)
			s.exec(`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id, is_deleted) VALUES (5, 1, 1, false), (6, 1, 1, false), (4, 1, 1, true)`)
			refused("others are suspended, deleted or had the role")

			// Another active user, in another organization
			s.exec(`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id) VALUES (4, 2, 1)`)
			if strings.HasPrefix(c.name, "RoleDelete") {
				refused("two holders")
				s.exec(`UPDATE user_management.user SET status = 'SUSPENDED' WHERE id IN (2, 4)`)
				s.allowed("no active holder", 1, h, params)
				s.want("true", `SELECT is_deleted::text FROM user_management.role WHERE id = 1`)
				return
			}
			s.allowed("another active holder", 1, h, params)
		})
	}
}

func TestPostgresProtectedRolesLeaveOtherChangesAlone(t *testing.T) {
	s := guardStore(t)
	um := s.um
	um.ProtectedRoleNameIds = []string{"ADMIN", "NO.SUCH.ROLE"}

	// Another membership of the same user keeps the role
	s.exec(`INSERT INTO user_management.user_role_membership (id, user_id, organization_id, role_id) OVERRIDING SYSTEM VALUE VALUES (50, 2, 2, 1)`)
	s.allowed("one of two memberships", 1, um.UserRoleMembershipSoftDelete, map[string]any{"id": int64(50)})
	s.guarded("the other one", 1, um.UserRoleMembershipSoftDelete, map[string]any{"id": int64(2)}, http.StatusConflict, ReasonLastProtectedRoleHolder)

	s.allowed("a membership that is deleted already", 1, um.UserRoleMembershipHardDelete, map[string]any{"id": int64(50)})
	s.allowed("a user without the role", 1, um.UserSuspend, map[string]any{"id": int64(4)})
	s.allowed("a role that is not protected", 1, um.RoleDelete, map[string]any{"id": int64(3)})
	s.allowed("an edit that keeps the user active", 1, um.UserEdit, map[string]any{"id": int64(2), "new": utils.JSON{"status": UserStatusActive, "fullname": "The Boss"}})

	// A user who is suspended already is no holder, so the role has none to lose
	s.exec(`UPDATE user_management.user SET status = 'SUSPENDED' WHERE id = 2`)
	s.allowed("the membership of a suspended user", 1, um.UserRoleMembershipSoftDelete, map[string]any{"id": int64(2)})
}

func TestPostgresTheNameIdOfAProtectedRoleStays(t *testing.T) {
	s := guardStore(t)
	uid := s.text(`SELECT uid FROM user_management.role WHERE id = 1`)
	edits := []struct {
		name   string
		h      handler
		params func(utils.JSON) map[string]any
	}{
		{"RoleEdit", s.um.RoleEdit, func(v utils.JSON) map[string]any { return map[string]any{"id": int64(1), "new": v} }},
		{"RoleEditByUid", s.um.RoleEditByUid, func(v utils.JSON) map[string]any { return map[string]any{"uid": uid, "new": v} }},
	}
	for _, e := range edits {
		s.um.ProtectedRoleNameIds = []string{"ADMIN"}
		s.guarded(e.name, 1, e.h, e.params(utils.JSON{"nameid": "OTHER"}), http.StatusConflict, ReasonProtectedRoleNameId)
		s.want("ADMIN", `SELECT nameid FROM user_management.role WHERE id = 1`)
		s.allowed(e.name+" with the same nameid", 1, e.h, e.params(utils.JSON{"nameid": "ADMIN", "name": "Chief " + e.name}))
		s.um.ProtectedRoleNameIds = nil
		s.allowed(e.name+", rule off", 1, e.h, e.params(utils.JSON{"nameid": "OTHER"}))
		s.exec(`UPDATE user_management.role SET nameid = 'ADMIN' WHERE id = 1`)
	}
}

// Two changes at the same time would each take the role away from one of the last two holders, users 2 and 4. The first
// is stopped after its check. The second must wait for it, and is then refused.
func TestPostgresTwoChangesCannotTakeTheLastTwoHolders(t *testing.T) {
	type change struct {
		name   string
		h      func(*DxmUserManagement) handler
		params map[string]any
	}
	id := func(id int64) map[string]any { return map[string]any{"id": id} }
	firsts := []change{
		{"UserRoleMembershipSoftDelete", func(um *DxmUserManagement) handler { return um.UserRoleMembershipSoftDelete }, id(2)},
		{"UserRoleMembershipHardDelete", func(um *DxmUserManagement) handler { return um.UserRoleMembershipHardDelete }, id(2)},
		{"UserDelete", func(um *DxmUserManagement) handler { return um.UserDelete }, id(2)},
	}
	seconds := []change{
		{"UserRoleMembershipSoftDelete", func(um *DxmUserManagement) handler { return um.UserRoleMembershipSoftDelete }, id(40)},
		{"UserSuspend", func(um *DxmUserManagement) handler { return um.UserSuspend }, id(4)},
	}
	for _, first := range firsts {
		for _, second := range seconds {
			t.Run(first.name+" and "+second.name, func(t *testing.T) {
				s := guardStore(t)
				s.exec(`INSERT INTO user_management.user_role_membership (id, user_id, organization_id, role_id) OVERRIDING SYSTEM VALUE VALUES (40, 4, 1, 1)`)
				s.um.ProtectedRoleNameIds = []string{"ADMIN"}
				reached, release := make(chan struct{}), make(chan struct{})
				stop := func() { close(reached); <-release }
				// Only the first change has a callback that stops: it runs on a copy of the module
				slow := *s.um
				slow.OnUserRoleMembershipBeforeSoftDelete = func(*api.DXAPIEndPointRequest, *databases.DXDatabaseTx, utils.JSON) error { stop(); return nil }
				slow.OnUserRoleMembershipBeforeHardDelete = slow.OnUserRoleMembershipBeforeSoftDelete
				slow.OnUserBeforeDelete = func(*api.DXAPIEndPointRequest, *databases.DXDatabaseTx, int64) error { stop(); return nil }

				firstDone, secondDone := make(chan error, 1), make(chan error, 1)
				go func() { _, err := s.as(1, first.h(&slow), first.params); firstDone <- err }()
				select {
				case <-reached:
				case err := <-firstDone:
					t.Fatalf("the first change ended before its callback: %v", err)
				}
				go func() { _, err := s.as(1, second.h(s.um), second.params); secondDone <- err }()
				deadline := time.Now().Add(20 * time.Second)
				for s.text(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == "0" {
					select {
					case err := <-secondDone:
						close(release)
						t.Fatalf("the second change did not wait for the first: %v", err)
					default:
					}
					if time.Now().After(deadline) {
						close(release)
						t.Fatal("the second change neither waited nor ended in 20 s")
					}
					time.Sleep(5 * time.Millisecond)
				}
				close(release)
				if err := <-firstDone; err != nil {
					t.Errorf("the first change: %v", err)
				}
				wantRefusal(t, "the second change", <-secondDone, http.StatusConflict, ReasonLastProtectedRoleHolder)
				s.want("1", `SELECT count(*) FROM user_management.user_role_membership m JOIN user_management.user u ON u.id = m.user_id
					WHERE m.role_id = 1 AND NOT m.is_deleted AND u.status = 'ACTIVE' AND NOT u.is_deleted`)
			})
		}
	}
}

// RoleDelete is a delete by the caller, and makes the sessions of the users of the role reload around the commit.
func TestPostgresRoleDelete(t *testing.T) {
	s := guardStore(t)
	const deleted = `SELECT is_deleted::text FROM user_management.role WHERE id = 2`
	store := &raiseStore{committed: func() string { return s.text(deleted) }}
	s.um.SessionRedis = &redis.DXRedis{NameId: "session", Connection: store, Connected: true}

	store.failing = []int{1}
	_, err := s.as(1, s.um.RoleDelete, map[string]any{"id": int64(2)})
	wantRefusal(t, "no session store before the commit", err, http.StatusServiceUnavailable, "ACCESS_CHANGE_NOT_SAVED")
	s.want("false", deleted)

	store.failing, store.keys, store.seen = nil, nil, nil
	s.allowed("RoleDelete", 1, s.um.RoleDelete, map[string]any{"id": int64(2)})
	if want := []string{"false", "true"}; !slices.Equal(store.seen, want) || store.keys[0] != privilegeVersionKey(1) {
		t.Errorf("raises of %q, committed values %q, want user 1 and %q", store.keys, store.seen, want)
	}

	for _, id := range []int64{2, 99} {
		s.notFound(s.um.RoleDelete, map[string]any{"id": id})
	}
	s.notFound(s.um.RoleDeleteByUid, map[string]any{"uid": s.text(`SELECT uid FROM user_management.role WHERE id = 2`)})

	store.failing, store.keys = []int{2}, nil
	_, err = s.as(1, s.um.RoleDelete, map[string]any{"id": int64(3)})
	if text := wantRefusal(t, "no session store after the commit", err, http.StatusServiceUnavailable, "ACCESS_CHANGE_SAVED_SESSIONS_NOT_ENDED"); !strings.Contains(text, reloadByRoleUsers) {
		t.Errorf("the answer does not say what to do: %s", text)
	}
	s.want("true", `SELECT is_deleted::text FROM user_management.role WHERE id = 3`)
}
