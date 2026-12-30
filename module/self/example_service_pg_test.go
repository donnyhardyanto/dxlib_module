package self

// A small service that follows the steps for a new service in docs/user-management.md. Keep the two the same.
//
// It runs against a real PostgreSQL, see privilege_refresh_pg_test.go. Without it the test is skipped. A map in memory
// takes the place of Valkey, also for the rate limit of the sign-in; valkey_test.go tests the limit on a real one.

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/app"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/endpoint_rate_limiter"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/secure_memory"
	"github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib/utils"
	utilsHttp "github.com/donnyhardyanto/dxlib/utils/http"
	"github.com/donnyhardyanto/dxlib/vault"
	"github.com/donnyhardyanto/dxlib_module/v2/base"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
	goredis "github.com/go-redis/redis/v8"
	"github.com/google/uuid"
)

const (
	exampleSuperadminPassword = "first password of the superadmin"
	exampleSignInAttempts     = 5
)

// exampleStore is a countingStore that also answers the commands of the rate limiter of dxlib. No key in it expires.
type exampleStore struct{ countingStore }

// EvalSha does what the script of the limiter does: keys are the attempts and the block of one address, and args[1] is
// the number of attempts that pass.
func (e exampleStore) EvalSha(_ context.Context, _ string, keys []string, args ...any) *goredis.Cmd {
	if _, blocked := e.values[keys[1]]; blocked {
		return goredis.NewCmdResult(int64(0), nil)
	}
	attempts, _ := strconv.Atoi(e.values[keys[0]])
	attempts++
	if attempts > args[1].(int) {
		e.values[keys[1]] = "1"
		delete(e.values, keys[0])
		return goredis.NewCmdResult(int64(0), nil)
	}
	e.values[keys[0]] = strconv.Itoa(attempts)
	return goredis.NewCmdResult(int64(1), nil)
}

func (e exampleStore) Exists(_ context.Context, keys ...string) *goredis.IntCmd {
	var n int64
	for _, key := range keys {
		if _, ok := e.values[key]; ok {
			n++
		}
	}
	return goredis.NewIntResult(n, nil)
}

func (e exampleStore) TTL(context.Context, string) *goredis.DurationCmd {
	return goredis.NewDurationResult(time.Minute, nil)
}

// exampleMenu is step 5: the privileges and the menu of the service, as a list in its code.
var exampleMenu = user_management.MenuDefinition{
	NameIdPrefix: "app-a.",
	Privileges: []user_management.PrivilegeDefinition{
		{NameId: "EVERYTHING", Name: "Everything"},
		{NameId: base.PrivilegeNameIdSetMaintenance, Name: "Set the maintenance mode"},
		{NameId: "app-a.user.create", Name: "Create users"},
		{NameId: "app-a.user.link", Name: "Add and remove the sign-in links of users"},
		{NameId: "app-a.job.read", Name: "Read jobs"},
		{NameId: "app-a.job.create", Name: "Create jobs"},
	},
	Items: []user_management.MenuItemDefinition{
		{NameId: "app-a.jobs", Name: "Jobs", Items: []user_management.MenuItemDefinition{
			{NameId: "app-a.jobs.list", Name: "All jobs", PrivilegeNameId: "app-a.job.read"},
			{NameId: "app-a.jobs.new", Name: "New job", PrivilegeNameId: "app-a.job.create"},
		}},
		{NameId: "app-a.users", Name: "Users", PrivilegeNameId: "app-a.user.create"},
	},
}

// The place of a role is a table of the service, in a schema of its own.
const examplePlaceTable = `
CREATE SCHEMA app_a;
CREATE TABLE app_a.role_place (
    user_role_membership_id bigint PRIMARY KEY REFERENCES user_management.user_role_membership (id) ON DELETE CASCADE,
    place                   text   NOT NULL
)`

// examplePlaceAllowed asks whether a role of the user that has the privilege is for the place. Without a row in
// role_place the answer is no.
const examplePlaceAllowed = `
SELECT EXISTS (
    SELECT 1
    FROM user_management.user_role_membership m
    JOIN user_management.role r ON r.id = m.role_id AND NOT r.is_deleted
    JOIN user_management.v_role_privilege p ON p.role_id = m.role_id AND NOT p.is_deleted
    JOIN app_a.role_place a ON a.user_role_membership_id = m.id
    WHERE m.user_id = $1 AND NOT m.is_deleted AND p.privilege_nameid IN ($2, 'EVERYTHING') AND a.place = $3)`

// exampleRoles is steps 4 and 6: the root organization, the roles and the first superadmin.
var exampleRoles = []string{
	`INSERT INTO user_management.organization (code, name, type) VALUES ('ROOT', 'Root', 'ROOT')`,
	`INSERT INTO user_management.role (nameid, name) VALUES ('SUPERADMIN', 'Superadmin'), ('JOB_READER', 'Job reader'), ('JOB_MAKER', 'Job maker')`,
	`INSERT INTO user_management.role_privilege (role_id, privilege_id)
		SELECT r.id, p.id FROM (VALUES ('SUPERADMIN', 'EVERYTHING'), ('JOB_READER', 'app-a.job.read'), ('JOB_MAKER', 'app-a.job.create')) AS l (role, privilege)
		JOIN user_management.role r ON r.nameid = l.role JOIN user_management.privilege p ON p.nameid = l.privilege`,
	`INSERT INTO user_management.user (loginid, fullname) VALUES ('superadmin', 'Superadmin')`,
	`INSERT INTO user_management.user_organization_membership (user_id, organization_id) SELECT id, 1 FROM user_management.user WHERE loginid = 'superadmin'`,
	`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id)
		SELECT u.id, 1, r.id FROM user_management.user u, user_management.role r WHERE u.loginid = 'superadmin' AND r.nameid = 'SUPERADMIN'`,
}

// startExampleService makes the service on an empty database and starts it. It gives the address of its server.
func startExampleService(t *testing.T) (string, *databases.DXDatabase) {
	t.Helper()
	d := newExampleDatabase(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Step 1: the configuration, the session store, the rate limiter and the key of the passwords
	setSystemConfiguration(t, utils.JSON{"sessions": utils.JSON{"session_ttl_in_seconds": 600}})
	um := &user_management.ModuleUserManagement
	saved := *um
	t.Cleanup(func() { *um = saved })
	store := exampleStore{countingStore{&memoryStore{values: map[string]string{}}}}
	um.SessionRedis = &redis.DXRedis{NameId: "session", Connection: store, Connected: true}
	savedLimiter := endpoint_rate_limiter.Manager.EndpointRateLimiter
	t.Cleanup(func() { endpoint_rate_limiter.Manager.EndpointRateLimiter = savedLimiter })
	endpoint_rate_limiter.Manager.Init("example-rate-limit", endpoint_rate_limiter.RateLimitConfig{
		MaxAttempts: exampleSignInAttempts, TimeWindow: time.Minute, BlockDuration: time.Minute,
	}, &redis.DXRedis{NameId: "rate-limit", Connection: store, Connected: true})
	must(secure_memory.Manager.Store("example-password-key", []byte(uuid.NewString())))
	t.Cleanup(func() { secure_memory.Manager.Delete("example-password-key") })

	// Step 2: the settings, then Init
	um.UserOrganizationMembershipType = user_management.UserOrganizationMembershipTypeMultipleOrganizationPerUser
	um.CallerMustHoldGivenPrivileges = true
	um.ProtectedRoleNameIds = []string{"SUPERADMIN"}
	um.OnUserRoleMembershipAfterCreate = func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, membership utils.JSON, _ int64) error {
		sent, place, err := aepr.GetParameterValueAsString("place")
		if err != nil || !sent {
			return err
		}
		_, err = dtx.Tx.ExecContext(dtx.Ctx, `INSERT INTO app_a.role_place (user_role_membership_id, place) VALUES ($1, $2)`, membership["id"], place)
		return err
	}
	um.Init(d.NameId, &databases.EncryptionKeyDef{SecureMemoryKey: "example-password-key", SessionKey: "app.user_password_key"})
	s := &DxmSelf{
		GlobalStoreRedis:                      &redis.DXRedis{NameId: "global", Connection: store, Connected: true},
		KeyGlobalStoreSystem:                  base.GlobalStoreSystemKey,
		KeyGlobalStoreSystemMode:              base.GlobalStoreSystemModeKey,
		ValueGlobalStoreSystemModeMaintenance: base.GlobalStoreSystemModeMaintenance,
		ValueGlobalStoreSystemModeNormal:      base.GlobalStoreSystemModeNormal,
		RefuseWhenSystemModeUnknown:           true,
		RefuseUntilPasswordChanged:            true,
	}
	s.Init(d.NameId)

	// Step 3: the tables of the module, then the tables of the service, in one transaction
	schema, err := um.PostgreSQLSchema()
	must(err)
	tx, err := d.Connection.Begin()
	must(err)
	defer func() { _ = tx.Rollback() }()
	for _, text := range []string{schema, examplePlaceTable} {
		_, err = tx.Exec(text)
		must(err)
	}
	must(tx.Commit())

	// Steps 4 to 6: the root organization, the menu with its privileges, the roles and the first superadmin
	_, err = d.Connection.Exec(exampleRoles[0])
	must(err)
	_, err = um.MenuSynchronize(context.Background(), &log.Log, exampleMenu)
	must(err)
	for _, q := range exampleRoles[1:] {
		_, err = d.Connection.Exec(q)
		must(err)
	}
	useExampleVault(t)
	must(um.AutoCreateUserSuperAdminPasswordIfNotExist(&log.Log))

	// Step 7: the endpoints
	a, err := api.Manager.NewAPI("example-" + uuid.NewString())
	must(err)
	post := func(uri string, parameters []api.DXAPIEndPointParameter, run api.DXAPIEndPointExecuteFunc, middlewares []api.DXAPIEndPointExecuteFunc, privileges ...string) {
		a.NewEndPoint(uri, "", uri, http.MethodPost, api.EndPointTypeHTTPJSON, utilsHttp.RequestContentTypeApplicationJSON,
			parameters, run, nil, nil, middlewares, privileges, 0, "")
	}
	text := func(name string, isMust bool) api.DXAPIEndPointParameter {
		return api.DXAPIEndPointParameter{NameId: name, Type: types.APIParameterTypeString, IsMustExist: isMust}
	}
	number := func(name string) api.DXAPIEndPointParameter {
		return api.DXAPIEndPointParameter{NameId: name, Type: types.APIParameterTypeInt64, IsMustExist: true}
	}
	signedIn := []api.DXAPIEndPointExecuteFunc{s.MiddlewareUserLoggedAndPrivilegeCheck}
	a.NewEndPoint("/sign-in", "", "/sign-in", http.MethodPost, api.EndPointTypeHTTPJSON, utilsHttp.RequestContentTypeApplicationJSON,
		[]api.DXAPIEndPointParameter{text("user_login_id", true), text("user_login_password", true), text("organization_uid", false)},
		s.SelfLoginV2, nil, nil, []api.DXAPIEndPointExecuteFunc{s.MiddlewareRequestRateLimitCheck}, nil, 0, "sign-in")
	post("/sign-out", nil, s.SelfLogout, signedIn)
	post("/profile", nil, s.SelfProfile, signedIn) // no privilege: open for each signed-in user
	// No privilege here either: a user who must change the password gets 403 on each endpoint that has one
	post("/password/change", []api.DXAPIEndPointParameter{text("user_login_password_new", true), text("user_login_password_old", true)},
		s.SelfPasswordChangeV2, signedIn)
	post("/user/create", []api.DXAPIEndPointParameter{text("loginid", true), text("email", true), text("fullname", true), text("phonenumber", true),
		text("password", true), number("organization_id"), number("role_id"), text("place", false)}, um.UserCreateV2, signedIn, "app-a.user.create")
	post("/user/create-without-password", []api.DXAPIEndPointParameter{text("loginid", true), text("email", true), text("fullname", true), text("phonenumber", true),
		number("organization_id"), number("role_id"), text("place", false)}, um.UserCreateWithoutPassword, signedIn, "app-a.user.create")
	post("/user/link/add", []api.DXAPIEndPointParameter{number("user_id"), text("provider", true), text("provider_user_id", true), text("provider_organization", false)},
		um.UserIdentityCreate, signedIn, "app-a.user.link")
	post("/user/link/remove", []api.DXAPIEndPointParameter{number("user_id"), text("provider", true)}, um.UserIdentitySoftDelete, signedIn, "app-a.user.link")
	post("/role/give", []api.DXAPIEndPointParameter{number("user_id"), number("organization_id"), number("role_id"), text("place", false)},
		um.UserRoleMembershipCreate, signedIn, "app-a.user.create")
	jobIn := func(privilege string) api.DXAPIEndPointExecuteFunc {
		return func(aepr *api.DXAPIEndPointRequest) error {
			_, place, err := aepr.GetParameterValueAsString("place")
			if err != nil {
				return err
			}
			var allowed bool
			if err = d.Connection.QueryRowContext(aepr.Context, examplePlaceAllowed, aepr.LocalData["user_id"], privilege, place).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return aepr.WriteResponseAndNewErrorf(http.StatusForbidden, "PLACE_NOT_ALLOWED", "NOT_ERROR:PLACE_NOT_ALLOWED:%s", place)
			}
			aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{"place": place})
			return nil
		}
	}
	post("/job/read", []api.DXAPIEndPointParameter{text("place", true)}, jobIn("app-a.job.read"), signedIn, "app-a.job.read")
	post("/job/create", []api.DXAPIEndPointParameter{text("place", true)}, jobIn("app-a.job.create"), signedIn, "app-a.job.create")

	// Step 8: start
	return serveExample(t, a), d
}

// newExampleDatabase makes an empty database for one test.
func newExampleDatabase(t *testing.T) *databases.DXDatabase {
	t.Helper()
	if os.Getenv("DXLIB_MODULE_TEST_POSTGRES") == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	admin := connectTestDatabase(t, "postgres")
	name := "self_example_" + uuid.NewString()[:8]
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
	return d
}

// useExampleVault gives the service a vault that has the first password of the superadmin.
func useExampleVault(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(utils.JSON{"data": utils.JSON{"data": utils.JSON{"SUPERADMIN_INITIAL_PASSWORD": exampleSuperadminPassword}}})
	}))
	t.Cleanup(server.Close)
	saved := app.App.InitVault
	t.Cleanup(func() { app.App.InitVault = saved })
	app.App.InitVault = vault.NewHashiCorpVault(server.URL, "test", "", "kv/data/example")
	if err := app.App.InitVault.Start(); err != nil {
		t.Fatal(err)
	}
}

// newOf makes the value that a function takes. go.mod has the module of errgroup only as an indirect one, so this file
// does not import it.
func newOf[T any](func(*T) error) *T { return new(T) }

// serveExample starts the server, as app.App.Run does it in a service, and waits until it answers.
func serveExample(t *testing.T, a *api.DXAPI) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a.Address = listener.Addr().String()
	_ = listener.Close()
	group := newOf(a.StartAndWait)
	if err = a.StartAndWait(group); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.StartShutdown(); err != nil {
			t.Errorf("the stop of the server: %v", err)
		}
		_ = group.Wait()
		delete(api.Manager.APIs, a.NameId)
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		connection, err := net.Dial("tcp", a.Address)
		if err == nil {
			_ = connection.Close()
			return "http://" + a.Address
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server at %s does not answer: %v", a.Address, err)
		}
	}
}

// exampleClient is a program that calls the service, with the session key of one user.
type exampleClient struct {
	t               *testing.T
	address, bearer string
}

// call gives the status and the body of the answer.
func (c exampleClient) call(uri string, parameters utils.JSON) (int, utils.JSON) {
	c.t.Helper()
	body, err := json.Marshal(parameters)
	if err != nil {
		c.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, c.address+uri, bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if c.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var answer utils.JSON
	_ = json.NewDecoder(response.Body).Decode(&answer) // a refusal by the middleware can have no body
	return response.StatusCode, answer
}

func (c exampleClient) want(status int, uri string, parameters utils.JSON) utils.JSON {
	c.t.Helper()
	got, answer := c.call(uri, parameters)
	if got != status {
		c.t.Errorf("%s %v: status %d, want %d; the answer is %v", uri, parameters, got, status, answer)
	}
	return answer
}

// signIn gives a client with the session of the user, and the menu of the user as in "[Jobs[All jobs[]]]".
func (c exampleClient) signIn(loginId, password string) (exampleClient, string) {
	c.t.Helper()
	answer := c.want(http.StatusOK, "/sign-in", utils.JSON{"user_login_id": loginId, "user_login_password": password})
	session, _ := answer["session_object"].(map[string]any)
	c.bearer, _ = session["session_key"].(string)
	if c.bearer == "" {
		c.t.Fatalf("the sign-in of %s gives no session key: %v", loginId, answer)
	}
	var names func(level any) string
	names = func(level any) string {
		items, ok := level.([]any)
		if !ok {
			c.t.Fatalf("a level of the menu is a %T", level)
		}
		var texts []string
		for _, item := range items {
			m := item.(map[string]any)
			texts = append(texts, m["name"].(string)+names(m["children"]))
		}
		return "[" + strings.Join(texts, ", ") + "]"
	}
	return c, names(session["menu_tree_root"])
}

func TestExampleServiceOfTheDocument(t *testing.T) {
	address, d := startExampleService(t)
	id := func(q string) (id int64) {
		t.Helper()
		if err := d.Connection.QueryRow(q).Scan(&id); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return id
	}
	reader := id(`SELECT id FROM user_management.role WHERE nameid = 'JOB_READER'`)
	maker := id(`SELECT id FROM user_management.role WHERE nameid = 'JOB_MAKER'`)
	if root := id(`SELECT id FROM user_management.organization WHERE code = 'ROOT'`); root != 1 {
		t.Fatalf("the root organization has the id %d, want 1", root)
	}
	nobody := exampleClient{t: t, address: address}

	// Without a session, or with a wrong password, nothing is open
	nobody.want(http.StatusUnauthorized, "/profile", nil)
	nobody.want(http.StatusUnauthorized, "/sign-in", utils.JSON{"user_login_id": "superadmin", "user_login_password": "wrong"})

	// The first superadmin signs in with the password of the vault, sees each item and makes a user
	superadmin, menu := nobody.signIn("superadmin", exampleSuperadminPassword)
	wantMenu(t, menu, "[Jobs[All jobs[], New job[]], Users[]]")
	newUser := utils.JSON{"loginid": "ann", "email": "ann@example.test", "fullname": "Ann", "phonenumber": "0800",
		"password": "a password of ann", "organization_id": 1, "role_id": reader, "place": "north"}
	superadmin.want(http.StatusOK, "/user/create", newUser)

	// The user sees only the items of the own privileges
	ann, menu := nobody.signIn("ann", "a password of ann")
	wantMenu(t, menu, "[Jobs[All jobs[]]]")

	// The endpoint checks the privilege, and the service checks the place
	ann.want(http.StatusOK, "/job/read", utils.JSON{"place": "north"})
	ann.want(http.StatusForbidden, "/job/read", utils.JSON{"place": "south"})
	ann.want(http.StatusForbidden, "/job/create", utils.JSON{"place": "north"})
	ann.want(http.StatusForbidden, "/user/create", newUser)
	ann.want(http.StatusOK, "/profile", nil) // an endpoint without a privilege is open here too

	// A new role works at the next request of the live session, and only in its own place
	annId := id(`SELECT id FROM user_management.user WHERE loginid = 'ann'`)
	if _, err := d.Connection.Exec(`INSERT INTO user_management.organization_role (organization_id, role_id) VALUES (1, $1)`, maker); err != nil {
		t.Fatal(err)
	}
	superadmin.want(http.StatusOK, "/role/give", utils.JSON{"user_id": annId, "organization_id": 1, "role_id": maker, "place": "south"})
	ann.want(http.StatusOK, "/job/create", utils.JSON{"place": "south"})
	ann.want(http.StatusForbidden, "/job/create", utils.JSON{"place": "north"})
	ann.want(http.StatusForbidden, "/job/read", utils.JSON{"place": "south"})

	// A role without a place gives no place: the superadmin has the privilege and no row in role_place
	superadmin.want(http.StatusForbidden, "/job/read", utils.JSON{"place": "north"})

	// A user without a password, and the link of a user to an account at a provider: each one has its privilege
	if _, err := d.Connection.Exec(`INSERT INTO user_management.user_identity_provider (nameid, name, issuer_address, user_claim_name)
		VALUES ('GOOGLE', 'Google', 'https://accounts.google.com', 'sub')`); err != nil {
		t.Fatal(err)
	}
	withoutPassword := utils.JSON{"loginid": "ben", "email": "ben@example.test", "fullname": "Ben", "phonenumber": "0800", "organization_id": 1, "role_id": reader}
	addLink := utils.JSON{"user_id": annId, "provider": "GOOGLE", "provider_user_id": "1234567890"}
	removeLink := utils.JSON{"user_id": annId, "provider": "GOOGLE"}
	ann.want(http.StatusForbidden, "/user/create-without-password", withoutPassword)
	superadmin.want(http.StatusOK, "/user/create-without-password", withoutPassword)
	ann.want(http.StatusForbidden, "/user/link/add", addLink)
	superadmin.want(http.StatusOK, "/user/link/add", addLink)
	superadmin.want(http.StatusConflict, "/user/link/add", addLink)
	ann.want(http.StatusForbidden, "/user/link/remove", removeLink)
	superadmin.want(http.StatusOK, "/user/link/remove", removeLink)
	superadmin.want(http.StatusNotFound, "/user/link/remove", removeLink)
	superadmin.want(http.StatusOK, "/user/link/add", addLink)

	ann.want(http.StatusOK, "/sign-out", nil)
	ann.want(http.StatusUnauthorized, "/profile", nil)

	// The sign-in has a limit. It counts each request of the address, and three sign-ins came before. After the last
	// attempt the right password is refused too.
	wrong := utils.JSON{"user_login_id": "ann", "user_login_password": "wrong"}
	for range exampleSignInAttempts - 3 {
		nobody.want(http.StatusUnauthorized, "/sign-in", wrong)
	}
	nobody.want(http.StatusTooManyRequests, "/sign-in", wrong)
	nobody.want(http.StatusTooManyRequests, "/sign-in", utils.JSON{"user_login_id": "ann", "user_login_password": "a password of ann"})
}
