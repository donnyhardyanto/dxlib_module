package self

// These tests run against a real PostgreSQL, as tools/test-postgres.sh starts one:
//
//	DXLIB_MODULE_TEST_POSTGRES=127.0.0.1:<port> DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD=... go test ./module/self
//
// Without the variables they are skipped. The session store is kept in memory.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
	goredis "github.com/go-redis/redis/v8"
	"github.com/google/uuid"
)

const (
	refreshTestSessionKey = "refresh-test-session"
	refreshTestUserId     = int64(7)
	refreshTestVersionKey = "privilege_version:7"
	refreshTestKept       = "REPORT.READ"
	refreshTestRemoved    = "REPORT.DELETE"
)

// memoryStore answers the commands the sign-in check sends to the session store. Any other command panics on the
// nil client inside.
type memoryStore struct {
	goredis.UniversalClient
	values map[string]string
	// failing holds the keys that cannot be read, each with its error.
	failing map[string]error
	// beforeGet and afterGet, when set, run before the value of a key is read and after it.
	beforeGet, afterGet func(key string)
	// failWrites, when set, is the error of every Set and Del. lastWritten is the key of the last one.
	failWrites  error
	lastWritten string
}

func (m *memoryStore) Get(_ context.Context, key string) *goredis.StringCmd {
	if m.beforeGet != nil {
		m.beforeGet(key)
	}
	if m.afterGet != nil {
		defer m.afterGet(key)
	}
	if err := m.failing[key]; err != nil {
		return goredis.NewStringResult("", err)
	}
	v, ok := m.values[key]
	if !ok {
		return goredis.NewStringResult("", goredis.Nil)
	}
	return goredis.NewStringResult(v, nil)
}

func (m *memoryStore) GetEx(ctx context.Context, key string, _ time.Duration) *goredis.StringCmd {
	return m.Get(ctx, key)
}

func (m *memoryStore) Set(_ context.Context, key string, value any, _ time.Duration) *goredis.StatusCmd {
	m.lastWritten = key
	if m.failWrites != nil {
		return goredis.NewStatusResult("", m.failWrites)
	}
	if b, ok := value.([]byte); ok {
		m.values[key] = string(b)
	} else {
		m.values[key] = fmt.Sprint(value)
	}
	return goredis.NewStatusResult("OK", nil)
}

func (m *memoryStore) SetNX(ctx context.Context, key string, value any, expiration time.Duration) *goredis.BoolCmd {
	if _, ok := m.values[key]; ok {
		return goredis.NewBoolResult(false, nil)
	}
	m.Set(ctx, key, value, expiration)
	return goredis.NewBoolResult(true, nil)
}

func (m *memoryStore) Del(_ context.Context, keys ...string) *goredis.IntCmd {
	if m.failWrites != nil {
		return goredis.NewIntResult(0, m.failWrites)
	}
	var deleted int64
	for _, key := range keys {
		if _, ok := m.values[key]; ok {
			delete(m.values, key)
			deleted++
		}
	}
	return goredis.NewIntResult(deleted, nil)
}

func (m *memoryStore) session(t *testing.T) utils.JSON {
	t.Helper()
	var session utils.JSON
	if err := json.Unmarshal([]byte(m.values[refreshTestSessionKey]), &session); err != nil {
		t.Fatalf("stored session: %v", err)
	}
	return session
}

// newPrivilegeRefresh sets up a signed-in user whose session was made at privilege version 1 with the rights
// refreshTestKept and refreshTestRemoved and the service's own field, and whose role has lost refreshTestRemoved
// since (privilege version 2). language is an SQL literal.
func newPrivilegeRefresh(t *testing.T, language string) (*DxmSelf, *memoryStore) {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	tag := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	nameId := "self-privilege-refresh-test-" + tag
	d := databases.Manager.NewDatabase(nameId, false, false)
	d.DatabaseType = base.DXDatabaseTypePostgreSQL
	d.Address = addr
	d.UserName = "postgres"
	d.UserPassword = os.Getenv("DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD")
	d.DatabaseName = "postgres"
	d.ConnectionOptions = "sslmode=disable"
	d.IsConfigured = true
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString = cs
	d.NonSensitiveConnectionString = "test"
	if err := d.Connect(); err != nil {
		t.Fatal(err)
	}
	schema := "refresh_" + tag
	t.Cleanup(func() {
		_, _ = d.Connection.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		_ = d.Disconnect() // the server takes 100 connections, fewer than all tests together hold open
	})
	for _, q := range []string{
		"CREATE SCHEMA " + schema,
		"CREATE TABLE " + schema + ".user (id bigint, uid text, loginid text, fullname text, status text, language text, is_deleted boolean DEFAULT false)",
		"CREATE TABLE " + schema + ".organization (id bigint, uid text, name text, status text, is_deleted boolean DEFAULT false)",
		"CREATE TABLE " + schema + ".user_organization_membership (id bigint, uid text, user_id bigint, organization_id bigint, organization_uid text, order_index bigint, is_deleted boolean DEFAULT false)",
		"CREATE TABLE " + schema + ".user_role_membership (id bigint, uid text, user_id bigint, role_id bigint, is_deleted boolean DEFAULT false)",
		"CREATE TABLE " + schema + ".role (id bigint, uid text, nameid text, is_deleted boolean DEFAULT false, last_modified_at timestamptz, last_modified_by_user_id text, last_modified_by_user_nameid text)",
		"CREATE TABLE " + schema + ".role_privilege (id bigint, uid text, role_id bigint, privilege_id bigint, privilege_nameid text, is_deleted boolean DEFAULT false)",
		"CREATE TABLE " + schema + ".menu_item (id bigint, uid text, nameid text, item_index bigint, parent_id bigint, privilege_id bigint, is_deleted boolean DEFAULT false)",
		"INSERT INTO " + schema + ".user VALUES (7, 'uid-7', 'someone', 'Some One', 'ACTIVE', " + language + ")",
		"INSERT INTO " + schema + ".organization VALUES (3, 'uid-3', 'Some Organization', 'ACTIVE')",
		"INSERT INTO " + schema + ".user_organization_membership VALUES (1, 'uid-1', 7, 3, 'uid-3', 1)",
		"INSERT INTO " + schema + ".role VALUES (5, 'uid-5', 'REPORTER')",
		"INSERT INTO " + schema + ".user_role_membership VALUES (1, 'uid-1', 7, 5)",
		"INSERT INTO " + schema + ".role_privilege VALUES (1, 'uid-1', 5, 11, '" + refreshTestKept + "')",
	} {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	um := &user_management.ModuleUserManagement
	savedStore := um.SessionRedis
	t.Cleanup(func() { um.SessionRedis = savedStore })
	for name, table := range map[string]**tables.DXTable{
		"user": &um.User, "organization": &um.Organization,
		"user_organization_membership": &um.UserOrganizationMembership, "user_role_membership": &um.UserRoleMembership,
		"role": &um.Role, "role_privilege": &um.RolePrivilege, "menu_item": &um.MenuItem,
	} {
		saved := *table
		t.Cleanup(func() { *table = saved })
		fullName := schema + "." + name
		*table = tables.NewDXTableSimple(nameId, fullName, fullName, fullName, "id", "uid", "", "data", nil, nil, nil, nil, nil)
	}

	setSystemConfiguration(t, utils.JSON{"sessions": utils.JSON{"session_ttl_in_seconds": 600}})
	store := &memoryStore{values: map[string]string{refreshTestVersionKey: "2"}, failing: map[string]error{}}
	um.SessionRedis = &redis.DXRedis{NameId: "session", Connection: store, Connected: true}
	session, err := json.Marshal(utils.JSON{
		"session_key":                   refreshTestSessionKey,
		"user_id":                       refreshTestUserId,
		"user":                          utils.JSON{"id": refreshTestUserId, "uid": "uid-7", "loginid": "someone", "fullname": "Some One"},
		"organization":                  utils.JSON{"id": 3, "uid": "uid-3", "name": "Some Organization", "status": "ACTIVE"},
		"user_organization_memberships": []any{},
		"user_effective_privilege_ids":  utils.JSON{refreshTestKept: 11, refreshTestRemoved: 12},
		"privilege_version":             1,
		"service_field":                 "made at sign-in",
	})
	if err != nil {
		t.Fatal(err)
	}
	store.values[refreshTestSessionKey] = string(session)

	return &DxmSelf{
		GlobalStoreRedis: &redis.DXRedis{NameId: "global", Connection: store, Connected: true},
		OnCreateSessionObject: func(_ *api.DXAPIEndPointRequest, _ utils.JSON, _ utils.JSON, sessionObject utils.JSON) (utils.JSON, error) {
			sessionObject["service_field"] = "made at the refresh"
			return sessionObject, nil
		},
	}, store
}

// signedInRequest is a request with the test session to an endpoint that needs the given privileges.
func signedInRequest(privileges ...string) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(http.MethodPost, "/report", nil)
	rec := httptest.NewRecorder()
	var w http.ResponseWriter = rec
	return &api.DXAPIEndPointRequest{
		Context:                context.Background(),
		Request:                req,
		ResponseWriter:         &w,
		EndPoint:               &api.DXAPIEndPoint{Uri: "/report", EndPointType: api.EndPointTypeHTTPJSON, Privileges: privileges},
		ParameterValues:        map[string]*api.DXAPIEndPointRequestParameterValue{},
		EffectiveRequestHeader: map[string]string{"Authorization": "Bearer " + refreshTestSessionKey},
		LocalData:              utils.JSON{},
	}, rec
}

func forEachLanguage(t *testing.T, test func(t *testing.T, language string)) {
	for name, language := range map[string]string{"user with a language": "'en'", "user without a language": "NULL"} {
		t.Run(name, func(t *testing.T) { test(t, language) })
	}
}

// BUG-033: a right that was taken away is refused on the next request, with or without a language on the user row.
func TestPrivilegeRefreshRefusesARemovedPrivilege(t *testing.T) {
	forEachLanguage(t, func(t *testing.T, language string) {
		s, _ := newPrivilegeRefresh(t, language)
		for i := 1; i <= 2; i++ {
			aepr, rec := signedInRequest(refreshTestRemoved)
			if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); err == nil || rec.Code != http.StatusForbidden {
				t.Errorf("request %d with the removed privilege: error %v, status %d, want 403", i, err, rec.Code)
			}
		}
	})
}

// BUG-034: a refused request does not leave a session without the fields OnCreateSessionObject adds.
func TestPrivilegeRefreshKeepsTheServiceFieldsAfterARefusal(t *testing.T) {
	forEachLanguage(t, func(t *testing.T, language string) {
		s, store := newPrivilegeRefresh(t, language)
		aepr, _ := signedInRequest(refreshTestRemoved)
		_ = s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
		if got := store.session(t)["service_field"]; got == nil {
			t.Error("the session stored after the refused request has no service_field")
		}

		aepr, rec := signedInRequest(refreshTestKept)
		if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); err != nil {
			t.Fatalf("request with the kept privilege: %v (status %d)", err, rec.Code)
		}
		checkRefreshedSession(t, "in the request", aepr.LocalData["session_object"].(utils.JSON))
		checkRefreshedSession(t, "in the store", store.session(t))
	})
}

// execSQL runs one statement against the test database, on the schema of the test's tables (%s in q).
func execSQL(t *testing.T, q string) {
	t.Helper()
	table := user_management.ModuleUserManagement.RolePrivilege
	if err := table.EnsureDatabase(); err != nil {
		t.Fatal(err)
	}
	schema, _, _ := strings.Cut(table.GetFullTableName(), ".")
	q = fmt.Sprintf(q, schema)
	if _, err := table.Database.Connection.Exec(q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// BUG-035, BUG-036, BUG-037, BUG-038: when the session, the version, the user, the organization or the rights cannot be read, or
// OnCreateSessionObject fails, the request is refused, the old session and its rights are not used, the user stays
// signed in, and the first request after the fault ends refreshes the session.
func TestPrivilegeRefreshRefusesWhileTheReloadFails(t *testing.T) {
	const faultSecret = "fault detail 4711"
	type hook = func(*api.DXAPIEndPointRequest, utils.JSON, utils.JSON, utils.JSON) (utils.JSON, error)
	breakTable := func(name string) func(t *testing.T, s *DxmSelf, store *memoryStore) func() {
		return func(t *testing.T, _ *DxmSelf, _ *memoryStore) func() {
			execSQL(t, "ALTER TABLE %s."+name+" RENAME TO "+name+"_away")
			return func() { execSQL(t, "ALTER TABLE %s."+name+"_away RENAME TO \""+name+"\"") }
		}
	}
	breakKey := func(key string) func(t *testing.T, s *DxmSelf, store *memoryStore) func() {
		return func(_ *testing.T, _ *DxmSelf, store *memoryStore) func() {
			store.failing[key] = errors.New(faultSecret)
			return func() { delete(store.failing, key) }
		}
	}
	breakHook := func(broken hook) func(t *testing.T, s *DxmSelf, store *memoryStore) func() {
		return func(_ *testing.T, s *DxmSelf, _ *memoryStore) func() {
			working := s.OnCreateSessionObject
			s.OnCreateSessionObject = broken
			return func() { s.OnCreateSessionObject = working }
		}
	}
	for _, c := range []struct {
		name string
		// privileges are the endpoints asked while the fault lasts. A removed right never reaches the hook: it is
		// refused with 403 before (BUG-033).
		privileges []string
		fail       func(t *testing.T, s *DxmSelf, store *memoryStore) (repair func())
	}{
		{"the session cannot be read", []string{refreshTestRemoved, refreshTestKept}, breakKey(refreshTestSessionKey)},
		{"the privilege version cannot be read", []string{refreshTestRemoved, refreshTestKept}, breakKey(refreshTestVersionKey)},
		{"the user cannot be read", []string{refreshTestRemoved, refreshTestKept}, breakTable("user")},
		{"the organization cannot be read", []string{refreshTestRemoved, refreshTestKept}, breakTable("organization")},
		{"the role memberships cannot be read", []string{refreshTestRemoved, refreshTestKept}, breakTable("user_role_membership")},
		{"the rights of a role cannot be read", []string{refreshTestRemoved, refreshTestKept}, breakTable("role_privilege")},
		{"OnCreateSessionObject returns an error", []string{refreshTestKept}, breakHook(
			func(_ *api.DXAPIEndPointRequest, _ utils.JSON, _ utils.JSON, sessionObject utils.JSON) (utils.JSON, error) {
				return sessionObject, errors.New(faultSecret)
			})},
		{"OnCreateSessionObject returns no session and no error", []string{refreshTestKept}, breakHook(
			func(*api.DXAPIEndPointRequest, utils.JSON, utils.JSON, utils.JSON) (utils.JSON, error) {
				return nil, nil
			})},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, store := newPrivilegeRefresh(t, "'en'")
			before := store.values[refreshTestSessionKey]
			repair := c.fail(t, s, store)
			for _, privilege := range c.privileges {
				aepr, rec := signedInRequest(privilege)
				// An error, not only a written answer: the route handler runs the next middleware after a nil.
				if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); err == nil {
					t.Errorf("%s during the fault: no error", privilege)
				}
				if rec.Code != http.StatusServiceUnavailable {
					t.Errorf("%s during the fault: status %d, want 503", privilege, rec.Code)
				}
				checkRefusalBody(t, rec.Body.String(), "SESSION_REFRESH_FAILED", faultSecret)
				if store.values[refreshTestSessionKey] != before {
					t.Errorf("%s during the fault: the stored session changed to %q", privilege, store.values[refreshTestSessionKey])
					store.values[refreshTestSessionKey] = before
				}
			}

			repair()
			aepr, rec := signedInRequest(refreshTestKept)
			if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); err != nil {
				t.Fatalf("the kept privilege after the fault: %v (status %d)", err, rec.Code)
			}
			checkRefreshedSession(t, "in the request", aepr.LocalData["session_object"].(utils.JSON))
			checkRefreshedSession(t, "in the store", store.session(t))
			aepr, rec = signedInRequest(refreshTestRemoved)
			if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); err == nil || rec.Code != http.StatusForbidden {
				t.Errorf("the removed privilege after the fault: error %v, status %d, want 403", err, rec.Code)
			}
		})
	}
}

// A user or an organization that is really gone ends the session, as before BUG-036.
func TestPrivilegeRefreshEndsTheSessionOfAnAbsentRow(t *testing.T) {
	for _, c := range []struct {
		table  string
		status int
		reason string
	}{
		{"user", http.StatusUnauthorized, "SESSION_EXPIRED"},
		{"organization", http.StatusForbidden, "ORGANIZATION_NOT_FOUND"},
	} {
		t.Run(c.table, func(t *testing.T) {
			s, store := newPrivilegeRefresh(t, "'en'")
			execSQL(t, "DELETE FROM %s."+c.table)
			aepr, rec := signedInRequest(refreshTestKept)
			_ = s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
			var body utils.JSON
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("answer %q: %v", rec.Body.String(), err)
			}
			if rec.Code != c.status || body["reason"] != c.reason {
				t.Errorf("status %d, reason %v, want %d %s", rec.Code, body["reason"], c.status, c.reason)
			}
			if stored, ok := store.values[refreshTestSessionKey]; ok {
				t.Errorf("the session is still stored: %q", stored)
			}
		})
	}
}

// BUG-037: no session is made at a version that could not be read, at sign-in included. The error holds the cause, which
// the callers write to the log.
func TestRegenerateSessionObjectRefusesAnUnreadableVersion(t *testing.T) {
	const faultSecret = "fault detail 4711"
	s, store := newPrivilegeRefresh(t, "'en'")
	store.failing[refreshTestVersionKey] = errors.New(faultSecret)
	aepr, _ := signedInRequest(refreshTestKept)
	session, allowed, err := s.RegenerateSessionObject(aepr, refreshTestUserId, refreshTestSessionKey,
		utils.JSON{"id": refreshTestUserId}, 3, "uid-3", utils.JSON{"id": int64(3)}, []any{})
	if err == nil || session != nil || allowed {
		t.Fatalf("session %v, allowed %v, error %v, want only an error", session, allowed, err)
	}
	if !strings.Contains(err.Error(), faultSecret) {
		t.Errorf("the error does not hold the cause: %v", err)
	}
}

// checkRefusalBody checks that the answer to a failed reload or sign-in has the reason, names the failure and what to do
// next, and nothing of the server's inside.
func checkRefusalBody(t *testing.T, text string, reason string, faultSecret string) {
	t.Helper()
	var body utils.JSON
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		t.Errorf("answer %q: %v", text, err)
		return
	}
	if body["reason"] != reason {
		t.Errorf("reason %v, want %s", body["reason"], reason)
	}
	for _, field := range []string{"operation", "cause", "next", "error_log_ref"} {
		if v, _ := body[field].(string); v == "" {
			t.Errorf("the answer has no %s: %s", field, text)
		}
	}
	for _, inside := range []string{faultSecret, "refresh_", "role_membership", "role_privilege", "SELECT", "pq:", "DB_", "OnCreateSessionObject", refreshTestSessionKey} {
		if strings.Contains(text, inside) {
			t.Errorf("the answer names %q: %s", inside, text)
		}
	}
}

// A refresh by an allowed request stores the new rights, the service's fields and the current version.
func TestPrivilegeRefreshStoresTheNewSession(t *testing.T) {
	forEachLanguage(t, func(t *testing.T, language string) {
		s, store := newPrivilegeRefresh(t, language)
		aepr, rec := signedInRequest(refreshTestKept)
		if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); err != nil {
			t.Fatalf("request with the kept privilege: %v (status %d)", err, rec.Code)
		}
		checkRefreshedSession(t, "in the store", store.session(t))
	})
}

func checkRefreshedSession(t *testing.T, where string, session utils.JSON) {
	t.Helper()
	if got := session["service_field"]; got != "made at the refresh" {
		t.Errorf("session %s: service_field %v, want the value of the refresh", where, got)
	}
	if got := fmt.Sprint(session["privilege_version"]); got != "2" {
		t.Errorf("session %s: privilege_version %s, want 2", where, got)
	}
	if got := fmt.Sprint(session["user_effective_privilege_ids"]); got != "map["+refreshTestKept+":11]" {
		t.Errorf("session %s: rights %s, want only %s", where, got, refreshTestKept)
	}
}

// BUG-043: a session store that fails while the language is written to the session: the answer and the error do not hold
// the session key.
func TestLanguageUpdateKeepsTheSessionKeyOutOfItsErrors(t *testing.T) {
	const faultSecret = "fault detail 4711"
	for name, fail := range map[string]func(store *memoryStore){
		"the session cannot be read":   func(store *memoryStore) { store.failing[refreshTestSessionKey] = errors.New(faultSecret) },
		"the session cannot be stored": func(store *memoryStore) { store.failWrites = errors.New(faultSecret) },
	} {
		t.Run(name, func(t *testing.T) {
			s, store := newPrivilegeRefresh(t, "'en'")
			execSQL(t, "ALTER TABLE %s.user ADD last_modified_at timestamptz, ADD last_modified_by_user_id text, ADD last_modified_by_user_nameid text")
			fail(store)
			aepr, rec := signInRequest(map[string]string{"language": "id"})
			aepr.LocalData["user_id"] = refreshTestUserId
			aepr.LocalData["session_key"] = refreshTestSessionKey
			err := s.SelfUpdateLanguage(aepr)
			if err == nil || !strings.Contains(err.Error(), faultSecret) {
				t.Fatalf("error %v, want one that holds the cause", err)
			}
			if text := fmt.Sprintf("%v %+v", err, err); strings.Contains(text, refreshTestSessionKey) {
				t.Errorf("the error holds the session key: %s", text)
			}
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("status %d, want 503", rec.Code)
			}
			checkRefusalBody(t, rec.Body.String(), "SESSION_REFRESH_FAILED", faultSecret)
		})
	}
}
