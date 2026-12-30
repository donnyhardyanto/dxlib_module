package oidc_sign_in

// A small OpenID Connect provider over TLS, and a browser that goes to it. Every token is made by hand, so a test can
// break one thing at a time.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
	"github.com/donnyhardyanto/dxlib_module/v2/module/session"
)

const (
	testIssuer   = "https://issuer.example.test"
	testClientID = "client-1"
	testSecret   = "s3cret/+value of the client"
	testRedirect = "https://app.example.test/sign-in/callback"

	// The issuer of a Microsoft tenant: with it the fake provider and the rig follow Microsoft's rules.
	msTenant = "11111111-2222-4333-8444-55555555aaaa"
	msIssuer = "https://login.microsoftonline.com/" + msTenant + "/v2.0"
	msOID    = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
)

var (
	rsaKey   = must(rsa.GenerateKey(rand.Reader, 2048))
	otherKey = must(rsa.GenerateKey(rand.Reader, 2048))
	ecKey    = must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// signToken makes a compact JWT with the algorithm; key is not used for "none".
func signToken(alg, kid string, key any, claims map[string]any) string {
	head := must(json.Marshal(map[string]string{"alg": alg, "kid": kid, "typ": "JWT"}))
	text := b64(head) + "." + b64(must(json.Marshal(claims)))
	sum := sha256.Sum256([]byte(text))
	var sig []byte
	switch alg {
	case "RS256":
		sig = must(rsa.SignPKCS1v15(rand.Reader, key.(*rsa.PrivateKey), crypto.SHA256, sum[:]))
	case "ES256":
		r, s, err := ecdsa.Sign(rand.Reader, key.(*ecdsa.PrivateKey), sum[:])
		if err != nil {
			panic(err)
		}
		sig = append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	case "HS256":
		m := hmac.New(sha256.New, key.([]byte))
		m.Write([]byte(text))
		sig = m.Sum(nil)
	}
	return text + "." + b64(sig)
}

type grant struct{ nonce, challenge, redirect, scope string }

type fakeProvider struct {
	t      *testing.T
	server *httptest.Server
	issuer string

	mu     sync.Mutex
	grants map[string]grant
	// seen holds every code and token given out, for the leak check.
	seen []string
	// codesUsed counts the calls of the token endpoint.
	codesUsed int

	// What a test changes. claims edits the claims of the next tokens; sign replaces the signature step.
	claims      func(map[string]any)
	sign        func(map[string]any) string
	metadata    func(map[string]any)
	tokenStatus int
	tokenBody   string
}

func newFakeProvider(t *testing.T, issuer string) *fakeProvider {
	f := &fakeProvider{t: t, issuer: issuer, grants: map[string]grant{}}
	mux := http.NewServeMux()
	path := must(url.Parse(issuer)).Path
	mux.HandleFunc("GET "+path+"/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		m := map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token",
			"jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256", "ES256", "HS256", "none"}}
		if f.metadata != nil {
			f.metadata(m)
		}
		_ = json.NewEncoder(w).Encode(m)
	})
	mux.HandleFunc("GET "+path+"/keys", func(w http.ResponseWriter, _ *http.Request) {
		pub, err := ecKey.PublicKey.Bytes()
		if err != nil {
			t.Error(err)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "RSA", "use": "sig", "kid": "rsa", "alg": "RS256", "n": b64(rsaKey.N.Bytes()), "e": b64(big.NewInt(int64(rsaKey.E)).Bytes())},
			{"kty": "EC", "use": "sig", "kid": "ec", "alg": "ES256", "crv": "P-256", "x": b64(pub[1:33]), "y": b64(pub[33:])},
		}})
	})
	mux.HandleFunc("POST "+path+"/token", f.token)
	f.server = httptest.NewTLSServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeProvider) token(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.codesUsed++
	w.Header().Set("Content-Type", "application/json")
	fail := func(why string) {
		f.t.Logf("fake provider refuses: %s", why)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	}
	id, secret, basic := r.BasicAuth()
	id, _ = url.QueryUnescape(id)
	secret, _ = url.QueryUnescape(secret)
	if !basic {
		id, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	code := r.PostFormValue("code")
	g, ok := f.grants[code]
	delete(f.grants, code)
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	switch {
	case f.tokenStatus != 0:
		w.WriteHeader(f.tokenStatus)
		// An answer that repeats what it was sent, as a bad provider could.
		_, _ = fmt.Fprintf(w, "%s code=%s secret=%s verifier=%s", f.tokenBody, code, secret, r.PostFormValue("code_verifier"))
		return
	case id != testClientID || secret != testSecret:
		fail("client or secret")
		return
	case !ok:
		fail("unknown code")
		return
	case b64(sum[:]) != g.challenge:
		fail("PKCE")
		return
	case r.PostFormValue("redirect_uri") != g.redirect:
		fail("redirect_uri")
		return
	}
	now := time.Now()
	claims := map[string]any{"iss": f.issuer, "aud": testClientID, "sub": "subject-1", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		"nonce": g.nonce, "email": "Alice@Example.test", "email_verified": true}
	if f.issuer == msIssuer {
		delete(claims, "email_verified")
		maps.Copy(claims, map[string]any{"sub": "pairwise-1", "tid": msTenant, "ver": "2.0"})
		if strings.Contains(g.scope, "profile") {
			maps.Copy(claims, map[string]any{"oid": msOID, "preferred_username": "alice.login@example.test"})
		}
	}
	if f.claims != nil {
		f.claims(claims)
	}
	sign := f.sign
	if sign == nil {
		sign = func(c map[string]any) string { return signToken("RS256", "rsa", rsaKey, c) }
	}
	raw, access := sign(claims), "access-"+uuid.NewString()
	f.seen = append(f.seen, access)
	f.seen = append(f.seen, strings.Split(raw, ".")[1:]...)
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 3600, "id_token": raw})
}

// authorize is the page of the provider: it gives the query that the browser comes back with.
func (f *fakeProvider) authorize(address string) url.Values {
	f.t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		f.t.Fatal(err)
	}
	q := u.Query()
	scope := "openid email"
	if f.issuer == msIssuer {
		scope = "openid email profile"
	}
	if got := u.Scheme + "://" + u.Host + u.Path; got != f.issuer+"/authorize" || q.Get("response_type") != "code" || q.Get("client_id") != testClientID ||
		q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != testRedirect || q.Get("scope") != scope {
		f.t.Fatalf("the address at the provider is wrong: %s", address)
	}
	if strings.Contains(address, url.QueryEscape(testSecret)) {
		f.t.Fatal("the address at the provider holds the client secret")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	code := "code/" + uuid.NewString()
	f.grants[code] = grant{nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri"), scope: q.Get("scope")}
	f.seen = append(f.seen, code, q.Get("state"), q.Get("nonce"))
	return url.Values{"code": {code}, "state": {q.Get("state")}}
}

// RoundTrip sends each request for the issuer to the server of the test.
func (f *fakeProvider) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != must(url.Parse(f.issuer)).Host {
		return nil, fmt.Errorf("the test has no host %s", r.URL.Host)
	}
	c := r.Clone(r.Context())
	c.URL.Host = strings.TrimPrefix(f.server.URL, "https://")
	return f.server.Client().Transport.RoundTrip(c)
}

// memoryStates keeps the states without a server.
type memoryStates struct {
	mu  sync.Mutex
	m   map[string][]byte
	exp map[string]time.Time
	now func() time.Time
}

func (m *memoryStates) put(_ context.Context, state string, v []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m[state], m.exp[state] = v, m.now().Add(ttl)
	return nil
}

func (m *memoryStates) take(_ context.Context, state string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, late := m.m[state], m.now().After(m.exp[state])
	delete(m.m, state)
	if late {
		return nil, nil
	}
	return v, nil
}

type fakeAccounts struct {
	// ask, when set, answers HasPassword.
	ask         func(context.Context) (bool, error)
	hasPassword map[string]bool
	refuse      error
	fail        error
}

func (a *fakeAccounts) LoginProfile(_ context.Context, userUUID string) (session.Profile, error) {
	return session.Profile{Username: "user-" + userUUID[:8], Status: "ACTIVE"}, a.refuse
}

func (a *fakeAccounts) HasPassword(ctx context.Context, userUUID string) (bool, error) {
	if a.ask != nil {
		return a.ask(ctx)
	}
	return a.hasPassword[userUUID], a.fail
}

// fakeSessions makes sessions without a server. Only Create is called.
type fakeSessions struct {
	session.Store
	mu   sync.Mutex
	made []session.LoginInfo
	fail error
}

func (s *fakeSessions) Create(_ context.Context, l session.LoginInfo) (string, *session.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return "", nil, s.fail
	}
	s.made = append(s.made, l)
	return "session-token", &session.Session{ID: "session-id", UserUUID: l.UserUUID, AuthMethod: l.AuthMethod, Profile: l.Profile}, nil
}

// lockedBuffer collects the log.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type rig struct {
	t        *testing.T
	provider *fakeProvider
	store    *MemoryStore
	accounts *fakeAccounts
	sessions *fakeSessions
	audit    *auth_audit.Memory
	signIn   *SignIn
	log      *lockedBuffer
	alice    string
	// subject is the user in the tokens of the provider.
	subject string
	clock   time.Duration
}

func testConfig(f *fakeProvider) Config {
	c := Config{Provider: "TEST", ClientID: testClientID, ClientSecret: func(context.Context) (string, error) { return testSecret, nil },
		RedirectURL: testRedirect, KeyPrefix: "test:oidc:", Transport: f}
	if f.issuer == msIssuer {
		c.Microsoft = &Microsoft{Tenant: msTenant}
	}
	return c
}

// noConnection stands for Valkey where a test keeps the states in memory.
type noConnection struct{}

func (noConnection) Eval(context.Context, string, string, []string, ...interface{}) (interface{}, error) {
	return nil, fmt.Errorf("this test has no Valkey")
}

func newRig(t *testing.T, issuer string, change func(*Config)) *rig {
	t.Helper()
	r := &rig{t: t, provider: newFakeProvider(t, issuer), accounts: &fakeAccounts{hasPassword: map[string]bool{}}, sessions: &fakeSessions{},
		audit: &auth_audit.Memory{}, log: &lockedBuffer{}, alice: uuid.NewString(), subject: "subject-1"}
	r.store = &MemoryStore{Providers: []Provider{{ID: 7, NameID: "TEST", Issuer: issuer, UserClaim: "sub", OrganizationClaim: "hd"}},
		Users: []MemoryUser{{UUID: r.alice, Email: "alice@example.test", Active: true}}}
	if issuer == msIssuer {
		r.subject = msOID
		r.store.Providers[0].UserClaim, r.store.Providers[0].OrganizationClaim = "oid", "tid"
	}
	cfg := testConfig(r.provider)
	if change != nil {
		change(&cfg)
	}
	s, err := New(cfg, noConnection{}, r.store, r.sessions, r.accounts, r.audit)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(r.clock) }
	s.states = &memoryStates{m: map[string][]byte{}, exp: map[string]time.Time{}, now: s.now}
	r.signIn = s
	r.captureLog()
	return r
}

func (r *rig) captureLog() {
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug - 100})))
	r.t.Cleanup(func() { slog.SetDefault(old) })
}

func (r *rig) begin(path string) *Start {
	r.t.Helper()
	s, err := r.signIn.BeginSignIn(context.Background(), path)
	if err != nil {
		r.t.Fatalf("BeginSignIn: %v", err)
	}
	return s
}

func callback(q url.Values, cookies ...*http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet, testRedirect+"?"+q.Encode(), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

// finish ends a sign-in and checks that no error, log line or audit record holds a secret.
func (r *rig) finish(req *http.Request) (*Result, error) {
	r.t.Helper()
	res, err := r.signIn.FinishSignIn(context.Background(), req, Client{Address: "192.0.2.7", UserAgent: "test"})
	r.noSecrets(err)
	return res, err
}

func (r *rig) noSecrets(err error) {
	r.t.Helper()
	places := map[string]string{"log": r.log.String(), "audit": string(must(json.Marshal(r.audit.Events())))}
	if err != nil {
		places["error"] = err.Error()
	}
	r.provider.mu.Lock()
	secrets := append([]string{testSecret}, r.provider.seen...)
	r.provider.mu.Unlock()
	for place, text := range places {
		for _, s := range secrets {
			for _, form := range []string{s, url.QueryEscape(s), base64.StdEncoding.EncodeToString([]byte(s))} {
				if s != "" && strings.Contains(text, form) {
					r.t.Errorf("the %s holds a secret, a code or a token: %s", place, text)
				}
			}
		}
	}
}

// signInAll goes the whole way.
func (r *rig) signInAll() (*Result, error) {
	r.t.Helper()
	st := r.begin("/home")
	return r.finish(callback(r.provider.authorize(st.URL), st.Cookie))
}

// mustRefuse checks the refusal, its reason in the error, the log and the audit record, and that no session was made.
func (r *rig) mustRefuse(err error, reason string) {
	r.t.Helper()
	if err == nil || !strings.HasPrefix(err.Error(), ErrRefused.Error()) || !strings.Contains(err.Error(), reason) {
		r.t.Fatalf("error %v, want a refusal with %q", err, reason)
	}
	if len(r.sessions.made) != 0 {
		r.t.Fatal("a session was made")
	}
	failed := r.audit.OfKind(auth_audit.LoginFailed)
	if len(failed) == 0 || !strings.Contains(failed[len(failed)-1].Reason, reason) {
		r.t.Fatalf("the audit record does not say %q: %+v", reason, failed)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(r.log.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			lines = append(lines, fmt.Sprint(m["msg"]))
		}
	}
	if !strings.Contains(strings.Join(lines, "\n"), reason) {
		r.t.Fatalf("the log does not say %q: %q", reason, lines)
	}
}

func set(k string, v any) func(map[string]any) {
	return func(c map[string]any) { maps.Copy(c, map[string]any{k: v}) }
}

func drop(k string) func(map[string]any) { return func(c map[string]any) { delete(c, k) } }
