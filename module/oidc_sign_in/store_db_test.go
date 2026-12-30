package oidc_sign_in

// These tests run against a real PostgreSQL, as tools/test-postgres.sh starts one:
//
//	DXLIB_MODULE_TEST_POSTGRES=127.0.0.1:<port> DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD=... go test ./module/oidc_sign_in
//
// The name of the schema is fixed, so each test has a database of its own, with the tables of
// user_management.PostgreSQLSchema. The store connects as a role that has only the grants README lists. Without the
// variables they are skipped.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/utils"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
	"github.com/donnyhardyanto/dxlib_module/v2/module/credentials"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
)

var (
	_ Database = (*databases.DXDatabase)(nil)
	_ Database = (*credentials.PostgresConnection)(nil)
)

// storeGrants are the only rights of the store's role; README's section on this package repeats them.
var storeGrants = []string{
	"GRANT USAGE ON SCHEMA user_management TO ",
	"GRANT SELECT ON user_management.user_identity_provider TO ",
	"GRANT SELECT (id, uid, email, status, is_deleted) ON user_management.user TO ",
	"GRANT SELECT (user_id, is_deleted) ON user_management.user_password TO ",
	"GRANT SELECT, INSERT ON user_management.user_identity TO ",
}

func pgDatabase(t *testing.T, addr, name, user, password string) *databases.DXDatabase {
	t.Helper()
	d := &databases.DXDatabase{NameId: "oidc-test-" + name + "-" + user, IsConfigured: true, DatabaseType: base.DXDatabaseTypePostgreSQL,
		Address: addr, UserName: user, UserPassword: password, DatabaseName: name, ConnectionOptions: "sslmode=disable"}
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString = cs
	if err := d.Connect(); err != nil {
		t.Fatalf("connecting to PostgreSQL at %s, database %s, as %s: %v", addr, name, user, err)
	}
	t.Cleanup(func() { _ = d.Disconnect() })
	return d
}

type pgRig struct {
	t     *testing.T
	admin *databases.DXDatabase
	store *DBStore
	p     Provider
}

func newPGRig(t *testing.T) *pgRig {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	adminPassword := os.Getenv("DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD")
	server := pgDatabase(t, addr, "postgres", "postgres", adminPassword)
	tag := uuid.NewString()[:8]
	name, role, pw := "oidc_"+tag, "oidcw_"+tag, "pw"+strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := server.Connection.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, q := range []string{"DROP DATABASE " + name + " WITH (FORCE)", "DROP ROLE IF EXISTS " + role} {
			if _, err := server.Connection.Exec(q); err != nil {
				t.Errorf("%s: %v", q, err)
			}
		}
	})
	r := &pgRig{t: t, admin: pgDatabase(t, addr, name, "postgres", adminPassword)}
	text, err := (&user_management.DxmUserManagement{}).PostgreSQLSchema()
	if err != nil {
		t.Fatal(err)
	}
	r.exec(text)
	r.exec("CREATE ROLE " + role + " LOGIN PASSWORD '" + pw + "'")
	for _, g := range storeGrants {
		r.exec(g + role)
	}
	r.exec(`INSERT INTO user_management.user_identity_provider (nameid, name, issuer_address, user_claim_name, organization_claim_name)
		VALUES ('TEST', 'Test', $1, 'sub', 'hd'), ('OTHER', 'Other', 'https://other.example.test', 'sub', NULL)`, testIssuer)
	if r.store, err = NewDBStore(pgDatabase(t, addr, name, role, pw)); err != nil {
		t.Fatal(err)
	}
	if r.p, err = r.store.Provider(context.Background(), "TEST"); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *pgRig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.admin.Connection.Exec(q, args...); err != nil {
		r.t.Fatalf("%.200s: %v", q, err)
	}
}

func (r *pgRig) count(q string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.admin.Connection.QueryRow(q, args...).Scan(&n); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
	return n
}

// user adds an active user and gives the uid.
func (r *pgRig) user(loginID, email string) string {
	r.t.Helper()
	uid := uuid.NewString()
	r.exec(`INSERT INTO user_management.user (uid, loginid, email) VALUES ($1, $2, $3)`, uid, loginID, email)
	return uid
}

func (r *pgRig) identity(uid, provider, subject string) {
	r.t.Helper()
	r.exec(`INSERT INTO user_management.user_identity (user_id, user_identity_provider_id, provider_user_id)
		SELECT u.id, p.id, $3 FROM user_management.user u, user_management.user_identity_provider p WHERE u.uid = $1 AND p.nameid = $2`, uid, provider, subject)
}

func allowAll(User) error { return nil }

func (r *pgRig) link(subject, email string) (User, error) {
	return r.store.LinkByEmail(context.Background(), r.p, Link{Subject: subject, Organization: "example.test", Email: email}, allowAll)
}

func (r *pgRig) want(got User, err error, uid string, cause error) {
	r.t.Helper()
	if got.UUID != uid || !errors.Is(err, cause) {
		r.t.Fatalf("user %q, error %v; want %q, %v", got.UUID, err, uid, cause)
	}
}

func TestPostgresProvider(t *testing.T) {
	r := newPGRig(t)
	ctx := context.Background()
	if r.p.ID == 0 || r.p.NameID != "TEST" || r.p.Issuer != testIssuer || r.p.UserClaim != "sub" || r.p.OrganizationClaim != "hd" {
		t.Fatalf("provider %+v", r.p)
	}
	if p, err := r.store.Provider(ctx, "OTHER"); err != nil || p.OrganizationClaim != "" {
		t.Fatalf("a provider without an organization claim: %+v, %v", p, err)
	}
	r.exec(`UPDATE user_management.user_identity_provider SET is_deleted = true WHERE nameid = 'OTHER'`)
	for _, name := range []string{"OTHER", "NONE", "test"} {
		if _, err := r.store.Provider(ctx, name); !errors.Is(err, ErrUnknownProvider) {
			t.Errorf("%s: error %v, want ErrUnknownProvider", name, err)
		}
	}
}

func TestPostgresByIdentity(t *testing.T) {
	r := newPGRig(t)
	ctx := context.Background()
	find := func(subject string) (User, error) { return r.store.ByIdentity(ctx, r.p, subject) }
	alice := r.user("alice", "alice@example.test")
	r.identity(alice, "OTHER", "s-1")
	u, err := find("s-1") // the same subject at another provider is another person
	r.want(u, err, "", ErrUnknownUser)
	r.identity(alice, "TEST", "s-1")
	u, err = find("s-1")
	r.want(u, err, alice, nil)
	u, err = find("S-1")
	r.want(u, err, "", ErrUnknownUser)
	for _, status := range []string{"SUSPENDED", "DELETED"} {
		r.exec(`UPDATE user_management.user SET status = $1`, status)
		u, err = find("s-1")
		r.want(u, err, alice, ErrNotActive)
	}
	r.exec(`UPDATE user_management.user SET status = 'ACTIVE', is_deleted = true`)
	u, err = find("s-1")
	r.want(u, err, alice, ErrNotActive)
	r.exec(`UPDATE user_management.user SET is_deleted = false`)
	r.exec(`UPDATE user_management.user_identity SET is_deleted = true`)
	u, err = find("s-1")
	r.want(u, err, "", ErrUnknownUser)
}

func TestPostgresLinkByEmailStoresTheLink(t *testing.T) {
	r := newPGRig(t)
	alice := r.user("alice", "Alice@Example.test")
	u, err := r.link("s-1", "aLICE@example.TEST")
	r.want(u, err, alice, nil)
	if u.HasPassword {
		t.Fatal("the user has no password")
	}
	if n := r.count(`SELECT count(*) FROM user_management.user_identity i JOIN user_management.user u ON u.id = i.user_id
		WHERE u.uid = $1 AND i.user_identity_provider_id = $2 AND i.provider_user_id = 's-1' AND i.provider_organization = 'example.test' AND NOT i.is_deleted`, alice, r.p.ID); n != 1 {
		t.Fatalf("%d links, want 1", n)
	}
	// The same link again asks for nothing and stores nothing.
	u, err = r.store.LinkByEmail(context.Background(), r.p, Link{Subject: "s-1", Email: "alice@example.test"}, func(User) error { return errors.New("asked again") })
	r.want(u, err, alice, nil)

	bob := r.user("bob", "bob@example.test")
	u, err = r.store.LinkByEmail(context.Background(), r.p, Link{Subject: "s-2", Email: "bob@example.test"}, allowAll)
	r.want(u, err, bob, nil)
	if n := r.count(`SELECT count(*) FROM user_management.user_identity WHERE provider_user_id = 's-2' AND provider_organization IS NULL`); n != 1 {
		t.Fatal("no organization must be stored as NULL")
	}
}

func TestPostgresLinkByEmailRefusals(t *testing.T) {
	r := newPGRig(t)
	refused := func(name, subject, email, uid string, cause error) {
		t.Helper()
		before := r.count(`SELECT count(*) FROM user_management.user_identity`)
		u, err := r.link(subject, email)
		if u.UUID != uid || !errors.Is(err, cause) {
			t.Errorf("%s: user %q, error %v; want %q, %v", name, u.UUID, err, uid, cause)
		}
		if n := r.count(`SELECT count(*) FROM user_management.user_identity`); n != before {
			t.Errorf("%s: a link was stored", name)
		}
	}
	refused("nobody", "s-0", "nobody@example.test", "", ErrUnknownUser)
	refused("a pattern is no address", "s-0", "%", "", ErrUnknownUser)
	r.user("umlaut", "MÜLLER@example.test")
	refused("only A to Z are folded", "s-0", "müller@example.test", "", ErrUnknownUser)

	r.user("twin1", "twin@example.test")
	twin2 := r.user("twin2", "TWIN@example.test")
	refused("two users", "s-0", "twin@example.test", "", ErrEmailNotUnique)
	r.exec(`UPDATE user_management.user SET status = 'SUSPENDED' WHERE uid = $1`, twin2)
	refused("two users, one suspended", "s-0", "twin@example.test", "", ErrEmailNotUnique)

	carol := r.user("carol", "carol@example.test")
	r.exec(`UPDATE user_management.user SET status = 'SUSPENDED' WHERE uid = $1`, carol)
	refused("suspended", "s-0", "carol@example.test", carol, ErrNotActive)
	r.exec(`UPDATE user_management.user SET status = 'DELETED' WHERE uid = $1`, carol)
	refused("deleted", "s-0", "carol@example.test", "", ErrUnknownUser)

	dave := r.user("dave", "dave@example.test")
	r.identity(dave, "OTHER", "s-other") // a link at another provider does not count
	r.identity(dave, "TEST", "s-dave")
	refused("another subject", "s-0", "dave@example.test", dave, ErrOtherSubject)
	erin := r.user("erin", "erin@example.test")
	refused("the subject of another user", "s-dave", "erin@example.test", erin, ErrOtherSubject)
	r.exec(`UPDATE user_management.user_identity SET is_deleted = true WHERE provider_user_id = 's-dave'`)
	refused("the link was removed", "s-dave", "dave@example.test", dave, ErrLinkRemoved)
	refused("another link was removed", "s-0", "dave@example.test", dave, ErrLinkRemoved)
	refused("the subject's link was removed", "s-dave", "erin@example.test", erin, ErrLinkRemoved)

	boom := errors.New("not allowed")
	u, err := r.store.LinkByEmail(context.Background(), r.p, Link{Subject: "s-0", Email: "erin@example.test"}, func(User) error { return boom })
	r.want(u, err, erin, boom)
	if n := r.count(`SELECT count(*) FROM user_management.user_identity WHERE provider_user_id = 's-0'`); n != 0 {
		t.Fatal("a link was stored although allow refused it")
	}
}

func TestPostgresLinkByEmailSeesAPassword(t *testing.T) {
	r := newPGRig(t)
	alice := r.user("alice", "alice@example.test")
	r.exec(`INSERT INTO user_management.user_password (user_id, value_encrypted) SELECT id, '\x01' FROM user_management.user`)
	seen := func() (has bool) {
		t.Helper()
		stop := errors.New("only looking")
		u, err := r.store.LinkByEmail(context.Background(), r.p, Link{Subject: "s-1", Email: "alice@example.test"}, func(u User) error { has = u.HasPassword; return stop })
		r.want(u, err, alice, stop)
		return has
	}
	if !seen() {
		t.Error("the password of the user was not seen")
	}
	r.exec(`UPDATE user_management.user_password SET is_deleted = true`)
	if seen() {
		t.Error("a deleted password counts")
	}
}

// Many first sign-ins of one user at once, the whole way: one link and one audit record of it, and all get a session.
func TestPostgresFirstSignInsAtOnceMakeOneLink(t *testing.T) {
	r := newPGRig(t)
	alice := r.user("alice", "alice@example.test")
	g := newRig(t, testIssuer, nil)
	g.signIn.store = r.store
	// The password check of the service uses the pool of the store, as a real one can. The pool has two connections.
	r.store.db.(*databases.DXDatabase).Connection.SetMaxOpenConns(2)
	g.accounts.ask = func(ctx context.Context) (has bool, err error) {
		err = r.store.db.(*databases.DXDatabase).Connection.QueryRowContext(ctx, "SELECT false").Scan(&has)
		return has, err
	}
	const n = 8
	reqs := make([]*Start, n)
	for i := range reqs {
		reqs[i] = g.begin("/home")
	}
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i, st := range reqs {
		req := callback(g.provider.authorize(st.URL), st.Cookie)
		wg.Go(func() { _, errs[i] = g.signIn.FinishSignIn(context.Background(), req, Client{}) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	g.noSecrets(nil)
	if len(g.sessions.made) != n || g.sessions.made[0].UserUUID != alice {
		t.Fatalf("%d sessions, want %d of %s", len(g.sessions.made), n, alice)
	}
	if links, records := r.count(`SELECT count(*) FROM user_management.user_identity`), len(g.audit.OfKind(auth_audit.CredentialRegistered)); links != 1 || records != 1 {
		t.Fatalf("%d links and %d audit records, want one of each", links, records)
	}
}

// First sign-ins of more users than the pool has connections: none waits for another without end.
func TestPostgresLinksOfManyUsersDoNotTakeTheWholePool(t *testing.T) {
	r := newPGRig(t)
	conn := r.store.db.(*databases.DXDatabase).Connection
	conn.SetMaxOpenConns(2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const n = 8
	errs := make([]error, n)
	for i := range n {
		r.user(fmt.Sprint("user", i), fmt.Sprintf("user%d@example.test", i))
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = r.store.LinkByEmail(ctx, r.p, Link{Subject: fmt.Sprint("s-", i), Email: fmt.Sprintf("user%d@example.test", i)}, func(User) error {
				time.Sleep(10 * time.Millisecond)
				var one int
				return conn.QueryRowContext(ctx, "SELECT 1").Scan(&one)
			})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if links := r.count(`SELECT count(*) FROM user_management.user_identity`); links != n {
		t.Fatalf("%d links, want %d", links, n)
	}
}

// Two users and one subject: the unique index of the table stops the second one, who has passed every check.
func TestPostgresOneSubjectForTwoUsersAtOnce(t *testing.T) {
	r := newPGRig(t)
	alice, bob := r.user("alice", "alice@example.test"), r.user("bob", "bob@example.test")
	other := must(NewDBStore(r.store.db)) // the one of another server
	u, err := r.store.LinkByEmail(context.Background(), r.p, Link{Subject: "s-1", Email: "bob@example.test"}, func(User) error {
		u, err := other.LinkByEmail(context.Background(), r.p, Link{Subject: "s-1", Email: "alice@example.test"}, allowAll)
		r.want(u, err, alice, nil)
		return nil
	})
	r.want(u, err, bob, ErrOtherSubject)
	if n := r.count(`SELECT count(*) FROM user_management.user_identity`); n != 1 {
		t.Fatalf("%d links, want 1", n)
	}
}

// The whole way with Microsoft: the row holds the tenant and the object id, and another person with the address is refused.
func TestPostgresMicrosoftStoresTheTenantAndTheObjectID(t *testing.T) {
	r := newPGRig(t)
	r.exec(`UPDATE user_management.user_identity_provider SET issuer_address = $1, user_claim_name = 'oid', organization_claim_name = 'tid' WHERE nameid = 'TEST'`, msIssuer)
	alice := r.user("alice", "alice@example.test")
	g := newRig(t, msIssuer, nil)
	g.signIn.store = r.store
	for range 2 { // the first one links, the second one finds the link
		if res, err := g.signInAll(); err != nil || res.Session.UserUUID != alice {
			t.Fatal(err)
		}
	}
	g.sessions.made = nil
	g.provider.claims = set("oid", "aaaaaaaa-bbbb-4ccc-8ddd-ffffffffffff")
	_, err := g.signInAll()
	g.mustRefuse(err, ErrOtherSubject.Error())
	if all, right := r.count(`SELECT count(*) FROM user_management.user_identity`), r.count(`SELECT count(*) FROM user_management.user_identity
		WHERE provider_user_id = $1 AND provider_organization = $2`, msOID, msTenant); all != 1 || right != 1 {
		t.Fatalf("%d links, %d with tid and oid, want one", all, right)
	}
}

// adminModule is the module user_management on the database of the rig, as a service has it for its administrators.
func (r *pgRig) adminModule() *user_management.DxmUserManagement {
	r.t.Helper()
	d := databases.Manager.NewDatabase("oidc-admin-"+r.admin.DatabaseName, false, false)
	d.DatabaseType, d.IsConfigured = base.DXDatabaseTypePostgreSQL, true
	d.Address, d.UserName, d.UserPassword = r.admin.Address, r.admin.UserName, r.admin.UserPassword
	d.DatabaseName, d.ConnectionOptions = r.admin.DatabaseName, r.admin.ConnectionOptions
	d.ConnectionString, d.NonSensitiveConnectionString = r.admin.ConnectionString, "test"
	if err := d.Connect(); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = d.Disconnect() })
	um := &user_management.DxmUserManagement{}
	um.Init(d.NameId, nil)
	return um
}

func administer(h func(*api.DXAPIEndPointRequest) error, params map[string]any) error {
	var w http.ResponseWriter = httptest.NewRecorder()
	aepr := &api.DXAPIEndPointRequest{
		Context:         context.Background(),
		Request:         httptest.NewRequest(http.MethodPost, "/administer", nil),
		ResponseWriter:  &w,
		EndPoint:        &api.DXAPIEndPoint{EndPointType: api.EndPointTypeHTTPJSON},
		ParameterValues: map[string]*api.DXAPIEndPointRequestParameterValue{},
		LocalData:       utils.JSON{},
	}
	for k, v := range params {
		aepr.ParameterValues[k] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: v}
	}
	return h(aepr)
}

func (r *pgRig) mustAdminister(h func(*api.DXAPIEndPointRequest) error, params map[string]any) {
	r.t.Helper()
	if err := administer(h, params); err != nil {
		r.t.Fatalf("%v: %v", params, err)
	}
}

func (r *pgRig) idOf(uid string) int64 {
	r.t.Helper()
	return int64(r.count(`SELECT id FROM user_management.user WHERE uid = $1`, uid))
}

// The first sign-in links a user that UserCreateWithoutPassword made.
func TestPostgresAUserCreatedWithoutAPasswordLinksByEmail(t *testing.T) {
	r := newPGRig(t)
	r.mustAdminister(r.adminModule().UserCreateWithoutPassword, map[string]any{"loginid": "alice", "email": "alice@example.test", "fullname": "Alice", "phonenumber": "0800"})
	var alice string
	if err := r.admin.Connection.QueryRow(`SELECT uid FROM user_management.user WHERE loginid = 'alice'`).Scan(&alice); err != nil {
		t.Fatal(err)
	}
	g := newRig(t, testIssuer, nil)
	g.signIn.store = r.store
	if res, err := g.signInAll(); err != nil || res.Session.UserUUID != alice {
		t.Fatalf("the first sign-in: %v", err)
	}
	if n := r.count(`SELECT count(*) FROM user_management.user_identity WHERE NOT is_deleted`); n != 1 {
		t.Fatalf("%d links, want 1", n)
	}
}

// An administrator links a user who has a password, and removes the link. It does not come back by email.
func TestPostgresTheLinkOfAnAdministrator(t *testing.T) {
	r := newPGRig(t)
	um := r.adminModule()
	alice := r.user("alice", "alice@example.test")
	r.exec(`INSERT INTO user_management.user_password (user_id, value_encrypted) SELECT id, '\x01' FROM user_management.user`)
	g := newRig(t, testIssuer, nil)
	g.signIn.store = r.store
	subject := g.subject
	signIn := func() error { _, err := g.signInAll(); return err }
	find := func() (User, error) { return r.store.ByIdentity(context.Background(), r.p, subject) }

	if err := signIn(); !errors.Is(err, ErrHasPassword) {
		t.Fatalf("the sign-in of a user with a password: %v, want %v", err, ErrHasPassword)
	}
	add := map[string]any{"user_id": r.idOf(alice), "provider": "TEST", "provider_user_id": subject}
	r.mustAdminister(um.UserIdentityCreate, add)
	u, err := find()
	r.want(u, err, alice, nil)
	if err := signIn(); err != nil {
		t.Fatalf("the sign-in after the administrator added the link: %v", err)
	}

	r.mustAdminister(um.UserIdentitySoftDelete, map[string]any{"user_id": r.idOf(alice), "provider": "TEST"})
	u, err = find()
	r.want(u, err, "", ErrUnknownUser)
	r.exec(`UPDATE user_management.user_password SET is_deleted = true`) // so that only the removed link stands in the way
	u, err = r.link(subject, "alice@example.test")
	r.want(u, err, alice, ErrLinkRemoved)
	u, err = r.link("another account", "alice@example.test")
	r.want(u, err, alice, ErrLinkRemoved)
	if err := signIn(); !errors.Is(err, ErrLinkRemoved) {
		t.Fatalf("the sign-in after the link was removed: %v, want %v", err, ErrLinkRemoved)
	}

	r.mustAdminister(um.UserIdentityCreate, add)
	if err := signIn(); err != nil {
		t.Fatalf("the sign-in after the link was added again: %v", err)
	}
}

// An administrator adds a link of a user during the first sign-in of this user: the handler waits for the sign-in.
func TestPostgresTheAdministratorWaitsForTheFirstSignIn(t *testing.T) {
	r := newPGRig(t)
	um := r.adminModule()
	alice := r.user("alice", "alice@example.test")
	params := map[string]any{"user_id": r.idOf(alice), "provider": "TEST", "provider_user_id": "s-2"}
	done := make(chan error, 1)
	u, err := r.store.LinkByEmail(context.Background(), r.p, Link{Subject: "s-1", Email: "alice@example.test"}, func(User) error {
		go func() { done <- administer(um.UserIdentityCreate, params) }()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if r.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'advisory'`) == 1 {
				return nil
			}
			if len(done) != 0 || time.Now().After(deadline) {
				return errors.New("the handler did not wait for the lock")
			}
		}
	})
	r.want(u, err, alice, nil)
	var refusal *api.DXAPIError
	if err := <-done; !errors.As(err, &refusal) || refusal.Code != user_management.ReasonUserIdentityExists {
		t.Fatalf("the handler: %v, want %s", err, user_management.ReasonUserIdentityExists)
	}
	if n := r.count(`SELECT count(*) FROM user_management.user_identity`); n != 1 {
		t.Fatalf("%d links, want 1", n)
	}
}
