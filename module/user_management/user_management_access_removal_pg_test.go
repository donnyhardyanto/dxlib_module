package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it (see
// user_management_rehash_pg_test.go).

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
	goredis "github.com/go-redis/redis/v8"
)

const storeFault = "dial tcp 192.0.2.7:6379: connection refused"

// raiseStore answers INCR. It notes what other connections see in the database at each one, and fails the calls whose
// number (from 1) is in failing. Any other command panics on the nil client inside.
type raiseStore struct {
	goredis.UniversalClient
	committed func() string
	failing   []int
	seen      []string
	keys      []string
}

func (s *raiseStore) Incr(ctx context.Context, key string) *goredis.IntCmd {
	s.keys = append(s.keys, key)
	s.seen = append(s.seen, s.committed())
	if err := ctx.Err(); err != nil {
		return goredis.NewIntResult(0, err)
	}
	if slices.Contains(s.failing, len(s.keys)) {
		return goredis.NewIntResult(0, errors.New(storeFault))
	}
	return goredis.NewIntResult(int64(len(s.keys)), nil)
}

// newAccessRemovalStore holds user 7, member of organization 3 with role membership 21.
func newAccessRemovalStore(t *testing.T) (*DxmUserManagement, *databases.DXDatabase, string, *raiseStore) {
	t.Helper()
	nameId, d, schema := newPGTestDatabase(t, "access-removal")
	const audit = `is_deleted boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL DEFAULT now(),
		last_modified_at timestamptz, last_modified_by_user_id text, last_modified_by_user_nameid text)`
	for _, q := range []string{
		"CREATE TABLE " + schema + ".user (id bigint, uid text, loginid text, fullname text, status text, " + audit,
		"CREATE TABLE " + schema + ".organization (id bigint, uid text, name text, parent_id bigint, status text, " + audit,
		"CREATE TABLE " + schema + ".user_organization_membership (id bigint, uid text, user_id bigint, organization_id bigint, " + audit,
		"CREATE TABLE " + schema + ".user_role_membership (id bigint, uid text, user_id bigint, organization_id bigint, role_id bigint, " + audit,
		"INSERT INTO " + schema + ".user VALUES (7, 'uid-7', 'someone', 'Some One', 'ACTIVE')",
		"INSERT INTO " + schema + ".organization VALUES (3, 'uid-3', 'Some Organization', NULL, 'ACTIVE')",
		"INSERT INTO " + schema + ".user_organization_membership VALUES (1, 'uid-1', 7, 3)",
		"INSERT INTO " + schema + ".user_role_membership VALUES (21, 'uid-21', 7, 3, 5)",
	} {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	um := &DxmUserManagement{}
	um.DatabaseNameId = nameId
	for name, table := range map[string]**tables.DXTable{
		"user": &um.User, "organization": &um.Organization,
		"user_organization_membership": &um.UserOrganizationMembership, "user_role_membership": &um.UserRoleMembership,
	} {
		full := schema + "." + name
		*table = tables.NewDXTableSimple(nameId, full, full, full, "id", "uid", "", "data", nil, nil, nil, nil, nil)
	}
	store := &raiseStore{}
	um.SessionRedis = &redis.DXRedis{NameId: "session", Connection: store, Connected: true}
	return um, d, schema, store
}

type accessRemoval struct {
	name   string
	call   func(um *DxmUserManagement, aepr *api.DXAPIEndPointRequest) error
	params map[string]any
	// column reads, as text, what the change writes.
	column string
	// before and after are its values.
	before, after string
	// answered: the change is not in a transaction of this module and its answer is written before the last raise.
	answered bool
}

var accessRemovals = []accessRemoval{
	{"UserSuspend", (*DxmUserManagement).UserSuspend, map[string]any{"id": int64(7)},
		"SELECT status FROM %s.user", "ACTIVE", "SUSPENDED", false},
	{"UserDelete", (*DxmUserManagement).UserDelete, map[string]any{"id": int64(7)},
		"SELECT status FROM %s.user", "ACTIVE", "DELETED", false},
	{"UserEdit", (*DxmUserManagement).UserEdit, map[string]any{"id": int64(7), "new": utils.JSON{"status": "SUSPENDED"}},
		"SELECT status FROM %s.user", "ACTIVE", "SUSPENDED", false},
	{"UserRoleMembershipSoftDelete", (*DxmUserManagement).UserRoleMembershipSoftDelete, map[string]any{"id": int64(21)},
		"SELECT is_deleted::text FROM %s.user_role_membership", "false", "true", false},
	{"UserRoleMembershipHardDelete", (*DxmUserManagement).UserRoleMembershipHardDelete, map[string]any{"id": int64(21)},
		"SELECT count(*)::text FROM %s.user_role_membership", "1", "0", false},
	{"OrganizationEdit", (*DxmUserManagement).OrganizationEdit, map[string]any{"id": int64(3), "new": utils.JSON{"status": "SUSPENDED"}},
		"SELECT status FROM %s.organization", "ACTIVE", "SUSPENDED", true},
	{"OrganizationDelete", (*DxmUserManagement).OrganizationDelete, map[string]any{"id": int64(3)},
		"SELECT is_deleted::text FROM %s.organization", "false", "true", true},
}

func (c accessRemoval) run(t *testing.T, failing ...int) (store *raiseStore, committed func() string, rec *httptest.ResponseRecorder, err error) {
	t.Helper()
	um, d, schema, store := newAccessRemovalStore(t)
	committed = func() string {
		var v string
		if err := d.Connection.QueryRow(strings.ReplaceAll(c.column, "%s", schema)).Scan(&v); err != nil {
			t.Errorf("%s: %v", c.column, err)
		}
		return v
	}
	store.committed = committed
	store.failing = failing
	aepr, rec := organizationRequest(3, c.params)
	err = c.call(um, aepr)
	return store, committed, rec, err
}

// BUG-041: a change that takes access away raises the version of the user's rights before it is committed and after it.
// The one before makes sure that the version moves; the one after makes stale a session reloaded in between.
func TestAccessRemovalRaisesTheVersionAroundTheCommit(t *testing.T) {
	for _, c := range accessRemovals {
		t.Run(c.name, func(t *testing.T) {
			store, committed, rec, err := c.run(t)
			if err != nil || rec.Code != http.StatusOK {
				t.Fatalf("error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
			}
			if got := committed(); got != c.after {
				t.Errorf("the database holds %q, want %q", got, c.after)
			}
			if want := []string{c.before, c.after}; !slices.Equal(store.seen, want) {
				t.Errorf("committed values at the raises %q, want %q", store.seen, want)
			}
			for _, key := range store.keys {
				if key != testVersionKey {
					t.Errorf("raised %s, want %s", key, testVersionKey)
				}
			}
		})
	}
}

// BUG-041: when the session store does not answer, access is not taken away in the database only: the change is refused.
func TestAccessRemovalIsRefusedWhenTheVersionCannotBeRaised(t *testing.T) {
	for _, c := range accessRemovals {
		t.Run(c.name, func(t *testing.T) {
			_, committed, rec, err := c.run(t, 1, 2)
			if got := committed(); got != c.before {
				t.Errorf("the database holds %q, want it unchanged at %q", got, c.before)
			}
			if rec.Body.Len() != 0 {
				t.Errorf("an answer is written already: %s", rec.Body.String())
			}
			checkAccessRemovalError(t, err, "ACCESS_CHANGE_NOT_SAVED", "nothing was changed")
		})
	}
}

// BUG-041: when the store stops answering between the two raises, the caller learns that the change is saved and that a
// live session may keep the old access.
func TestAccessRemovalSaysWhenOnlyTheSecondRaiseFails(t *testing.T) {
	for _, c := range accessRemovals {
		t.Run(c.name, func(t *testing.T) {
			_, committed, _, err := c.run(t, 2)
			if got := committed(); got != c.after {
				t.Errorf("the database holds %q, want %q", got, c.after)
			}
			if c.answered {
				if err != nil {
					t.Errorf("error %v after the answer was written", err)
				}
				return
			}
			next := "edit the user in a moment"
			if c.name == "UserDelete" {
				next = "delete the user again in a moment" // a deleted user cannot be edited
			}
			checkAccessRemovalError(t, err, "ACCESS_CHANGE_SAVED_SESSIONS_NOT_ENDED", next)
		})
	}
}

// BUG-041: a service that takes a right away from a role raises the version of each user who has the role, or gets an error.
func TestAccessRemovalFromARoleRaisesTheVersionOfItsUsers(t *testing.T) {
	um, _, _, store := newAccessRemovalStore(t)
	store.committed = func() string { return "" }
	aepr, _ := organizationRequest(3, nil)
	if err := um.RaisePrivilegeVersionForRole(aepr.Context, &aepr.Log, 5); err != nil || !slices.Equal(store.keys, []string{testVersionKey}) {
		t.Errorf("error %v, raised %q, want none and %q", err, store.keys, testVersionKey)
	}
	store.failing = []int{2}
	if err := um.RaisePrivilegeVersionForRole(aepr.Context, &aepr.Log, 5); err == nil || !strings.Contains(err.Error(), storeFault) {
		t.Errorf("error %v, want one with %q", err, storeFault)
	}
}

// BUG-041: a client that goes away after the commit does not stop the last raise.
func TestAccessRemovalRaisesTheVersionAfterTheClientLeft(t *testing.T) {
	um, d, schema, store := newAccessRemovalStore(t)
	aepr, _ := organizationRequest(3, map[string]any{"id": int64(7)})
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	aepr.Context = ctx
	var failed []error
	store.committed = func() string {
		var v string
		_ = d.Connection.QueryRow("SELECT status FROM " + schema + ".user").Scan(&v)
		return v
	}
	um.SessionRedis.Connection = &leavingStore{raiseStore: store, leave: leave, failed: &failed}
	if err := um.UserSuspend(aepr); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if len(failed) != 0 {
		t.Errorf("a raise after the commit failed: %v", failed)
	}
}

// leavingStore cancels the request's context as soon as the change is committed, just before that raise is sent.
type leavingStore struct {
	*raiseStore
	leave  func()
	failed *[]error
}

func (s *leavingStore) Incr(ctx context.Context, key string) *goredis.IntCmd {
	if s.committed() == "SUSPENDED" {
		s.leave()
	}
	cmd := s.raiseStore.Incr(ctx, key)
	if err := cmd.Err(); err != nil {
		*s.failed = append(*s.failed, err)
	}
	return cmd
}

func checkAccessRemovalError(t *testing.T, err error, code string, next string) {
	t.Helper()
	var answer *api.DXAPIError
	if !errors.As(err, &answer) {
		t.Errorf("error %v, want one that holds an api.DXAPIError", err)
		return
	}
	if answer.StatusCode != http.StatusServiceUnavailable || answer.Code != code || !strings.Contains(answer.Next, next) {
		t.Errorf("answer %d %s, next %q, want 503 %s with %q", answer.StatusCode, answer.Code, answer.Next, code, next)
	}
	// The route handler answers a returned error with this call.
	aepr, rec := organizationRequest(3, nil)
	aepr.WriteResponseAsInternalServerError("EXECUTE_ERROR", err)
	if body := rec.Body.String(); rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, code) || strings.Contains(body, storeFault) {
		t.Errorf("the client gets %d %s, want 503 with %s and without the cause", rec.Code, body, code)
	}
	if !strings.Contains(err.Error(), storeFault) {
		t.Errorf("the error, which goes to the log, does not hold the cause: %v", err)
	}
}
