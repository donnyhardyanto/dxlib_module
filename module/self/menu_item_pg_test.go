package self

// These tests run against a real PostgreSQL, see privilege_refresh_pg_test.go. Without it they are skipped.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
	goredis "github.com/go-redis/redis/v8"
	"github.com/google/uuid"
)

// countingStore is a memoryStore that also answers INCR, which raises a privilege version.
type countingStore struct{ *memoryStore }

func (c countingStore) Incr(_ context.Context, key string) *goredis.IntCmd {
	var n int64 // a key that is not there counts as 0
	if value, ok := c.values[key]; ok {
		var err error
		if n, err = strconv.ParseInt(value, 10, 64); err != nil {
			return goredis.NewIntResult(0, err)
		}
	}
	c.values[key] = strconv.FormatInt(n+1, 10)
	return goredis.NewIntResult(n+1, nil)
}

func connectTestDatabase(t *testing.T, name string) *databases.DXDatabase {
	t.Helper()
	d := databases.Manager.NewDatabase("self-menu-item-test-"+uuid.NewString(), false, false)
	d.DatabaseType = base.DXDatabaseTypePostgreSQL
	d.Address = os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	d.UserName = "postgres"
	d.UserPassword = os.Getenv("DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD")
	d.DatabaseName = name
	d.ConnectionOptions = "sslmode=disable"
	d.IsConfigured = true
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString, d.NonSensitiveConnectionString = cs, "test"
	if err := d.Connect(); err != nil {
		t.Fatal(err)
	}
	return d
}

// newTwoAppMenu sets up a user with a live session and the role CLERK_A, on a database that PostgreSQLSchema made. The
// apps app-a and app-b each wrote their menu with MenuSynchronize. CLERK_A has a privilege of app-a only, and the role
// ALL, which the user does not have, has EVERYTHING. The session is older than the rights, so the next request loads it.
func newTwoAppMenu(t *testing.T) (*DxmSelf, countingStore, *databases.DXDatabase) {
	t.Helper()
	if os.Getenv("DXLIB_MODULE_TEST_POSTGRES") == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	admin := connectTestDatabase(t, "postgres")
	name := "self_menu_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := admin.Connection.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	d := connectTestDatabase(t, name)
	t.Cleanup(func() {
		_ = d.Disconnect()
		if _, err := admin.Connection.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Errorf("DROP DATABASE %s: %v", name, err)
		}
		_ = admin.Disconnect()
	})

	um := &user_management.ModuleUserManagement
	saved := *um
	t.Cleanup(func() { *um = saved })
	um.Init(d.NameId, nil)
	schema, err := um.PostgreSQLSchema()
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(schema)
	for _, app := range []string{"app-a", "app-b"} {
		_, err = um.MenuSynchronize(context.Background(), &log.Log, user_management.MenuDefinition{
			NameIdPrefix: app + ".",
			Privileges: []user_management.PrivilegeDefinition{
				{NameId: app + ".job.read", Name: app + " read"}, {NameId: app + ".job.create", Name: app + " create"}, {NameId: "EVERYTHING", Name: "Everything"}},
			Items: []user_management.MenuItemDefinition{{NameId: app + ".jobs", Name: app + " jobs", Items: []user_management.MenuItemDefinition{
				{NameId: app + ".list", Name: app + " list", PrivilegeNameId: app + ".job.read"},
				{NameId: app + ".new", Name: app + " new", PrivilegeNameId: app + ".job.create"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO user_management.organization (id, uid, code, name, type) VALUES (3, 'uid-3', 'some', 'Some Organization', 'ROOT')`,
		`INSERT INTO user_management.user (id, uid, loginid, fullname) VALUES (7, 'uid-7', 'someone', 'Some One')`,
		`INSERT INTO user_management.user_organization_membership (user_id, organization_id) VALUES (7, 3)`,
		`INSERT INTO user_management.role (id, nameid, name) VALUES (5, 'CLERK_A', 'Clerk of app A'), (6, 'ALL', 'All')`,
		`INSERT INTO user_management.role_privilege (role_id, privilege_id) SELECT 5, id FROM user_management.privilege WHERE nameid = 'app-a.job.read'`,
		`INSERT INTO user_management.role_privilege (role_id, privilege_id) SELECT 6, id FROM user_management.privilege WHERE nameid = 'EVERYTHING'`,
		`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id) VALUES (7, 3, 5)`,
	} {
		exec(q)
	}

	setSystemConfiguration(t, utils.JSON{"sessions": utils.JSON{"session_ttl_in_seconds": 600}})
	store := countingStore{&memoryStore{values: map[string]string{refreshTestVersionKey: "2"}, failing: map[string]error{}}}
	um.SessionRedis = &redis.DXRedis{NameId: "session", Connection: store, Connected: true}
	session, err := json.Marshal(utils.JSON{
		"session_key":                   refreshTestSessionKey,
		"user_id":                       refreshTestUserId,
		"user":                          utils.JSON{"id": refreshTestUserId, "uid": "uid-7", "loginid": "someone", "fullname": "Some One"},
		"organization":                  utils.JSON{"id": 3, "uid": "uid-3", "name": "Some Organization", "status": "ACTIVE"},
		"user_organization_memberships": []any{},
		"user_effective_privilege_ids":  utils.JSON{},
		"privilege_version":             1,
	})
	if err != nil {
		t.Fatal(err)
	}
	store.values[refreshTestSessionKey] = string(session)
	return &DxmSelf{
		GlobalStoreRedis: &redis.DXRedis{NameId: "global", Connection: store, Connected: true},
		OnCreateSessionObject: func(_ *api.DXAPIEndPointRequest, _ utils.JSON, _ utils.JSON, sessionObject utils.JSON) (utils.JSON, error) {
			return sessionObject, nil
		},
	}, store, d
}

// menuOfRequest makes a request with the live session and gives the menu that the session has then: the name of each
// item, with the items below it in brackets.
func menuOfRequest(t *testing.T, s *DxmSelf, store countingStore) string {
	t.Helper()
	aepr, rec := signedInRequest()
	if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); err != nil {
		t.Fatalf("the request: %v (status %d)", err, rec.Code)
	}
	var names func(level any) string
	names = func(level any) string {
		items, ok := level.([]any)
		if !ok {
			t.Fatalf("a level of the menu is a %T", level)
		}
		texts := make([]string, 0, len(items))
		for _, item := range items {
			m := item.(map[string]any)
			texts = append(texts, fmt.Sprint(m["name"])+names(m["children"]))
		}
		return "[" + strings.Join(texts, ", ") + "]"
	}
	return names(store.session(t)["menu_tree_root"])
}

func raiseVersion(t *testing.T) {
	t.Helper()
	if err := user_management.ModuleUserManagement.RaiseUserPrivilegeVersion(context.Background(), refreshTestUserId); err != nil {
		t.Fatal(err)
	}
}

// An app has no column of its own: its items follow the privileges, which have the name of the app in front.
func TestMenuOfARoleOfOneAppHasNoItemOfAnotherApp(t *testing.T) {
	s, store, d := newTwoAppMenu(t)
	wantMenu(t, menuOfRequest(t, s, store), "[app-a jobs[app-a list[]]]")
	if _, err := d.Connection.Exec(`UPDATE user_management.user_role_membership SET role_id = 6 WHERE user_id = 7`); err != nil {
		t.Fatal(err)
	}
	raiseVersion(t)
	wantMenu(t, menuOfRequest(t, s, store), "[app-a jobs[app-a list[], app-a new[]], app-b jobs[app-b list[], app-b new[]]]")
}

// A change of the menu makes no session reload. The next reload, for a change of the rights, shows it.
func TestMenuItemChangeReachesALiveSessionAtItsReload(t *testing.T) {
	s, store, d := newTwoAppMenu(t)
	const before = "[app-a jobs[app-a list[]]]"
	wantMenu(t, menuOfRequest(t, s, store), before)
	var id int64
	if err := d.Connection.QueryRow(`SELECT id FROM user_management.menu_item WHERE nameid = 'app-a.list'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	aepr, rec := signedInRequest()
	aepr.ParameterValues["id"] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: id}
	aepr.ParameterValues["new"] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: utils.JSON{"name": "Open jobs"}}
	if err := user_management.ModuleUserManagement.MenuItemEdit(aepr); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("the edit: error %v, status %d", err, rec.Code)
	}
	wantMenu(t, menuOfRequest(t, s, store), before)
	raiseVersion(t)
	wantMenu(t, menuOfRequest(t, s, store), "[app-a jobs[Open jobs[]]]")
}
