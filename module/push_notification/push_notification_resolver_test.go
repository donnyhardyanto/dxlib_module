package push_notification

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"firebase.google.com/go/v4/messaging"
	"github.com/donnyhardyanto/dxlib/messaging/fcm"
	"github.com/donnyhardyanto/dxlib/utils"
	"google.golang.org/api/option"
)

// fakeFCMServer answers a service account's OAuth token request (at its
// token_uri) and the FCM v1 send, and records the project each send named.
type fakeFCMServer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	sends []string
}

func newFakeFCMServer(t *testing.T) *fakeFCMServer {
	t.Helper()
	f := &fakeFCMServer{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "test-access-token", "token_type": "Bearer", "expires_in": 3600})
		case strings.HasSuffix(r.URL.Path, "/messages:send"):
			f.mu.Lock()
			f.sends = append(f.sends, r.URL.Path)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "projects/x/messages/1"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// testServiceAccount is a service account JSON with a key made for the test
// and its token_uri on the fake server.
func testServiceAccount(t *testing.T, f *fakeFCMServer, projectID string) utils.JSON {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return utils.JSON{
		"type":           "service_account",
		"project_id":     projectID,
		"private_key_id": "test-key-id",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   "sender@" + projectID + ".example.invalid",
		"client_id":      "1",
		"token_uri":      f.srv.URL + "/token",
	}
}

// resolverStep is what the test resolver answers on one call.
type resolverStep struct {
	data    utils.JSON
	version string
	err     error
}

func scriptedResolver(steps []resolverStep, calls *int) FCMServiceAccountResolver {
	return func(ctx context.Context, fcmApplication utils.JSON) (utils.JSON, string, error) {
		s := steps[*calls]
		*calls++
		return s.data, s.version, s.err
	}
}

func sendThrough(t *testing.T, sa *fcm.FirebaseServiceAccount) {
	t.Helper()
	if _, err := sa.Client.Send(context.Background(), &messaging.Message{Token: "device-token"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
}

var testApplication = utils.JSON{"id": int64(7), "nameid": "app7", "service_account_source": "EXTERNAL"}

// A new credential version from the resolver replaces the cached client on
// the next pass; the same version keeps it.
func TestServiceAccountResolverVersionChangeReplacesClient(t *testing.T) {
	srv := newFakeFCMServer(t)
	manager := fcm.NewFirebaseAppManager()
	ctx := context.Background()
	calls := 0
	f := &FirebaseCloudMessaging{
		ServiceAccountResolver: scriptedResolver([]resolverStep{
			{testServiceAccount(t, srv, "project-one"), "1", nil},
			{testServiceAccount(t, srv, "project-one"), "1", nil},
			{testServiceAccount(t, srv, "project-two"), "2", nil},
		}, &calls),
		ClientOptions: []option.ClientOption{option.WithEndpoint(srv.srv.URL + "/v1")},
	}

	if err := f.storeApplicationClient(ctx, manager, testApplication, 7, "app7"); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	first, err := manager.GetServiceAccount(7)
	if err != nil {
		t.Fatal(err)
	}
	if first.CredentialVersion != "1" {
		t.Fatalf("pass 1: cached version = %q, want 1", first.CredentialVersion)
	}
	sendThrough(t, first)

	if err := f.storeApplicationClient(ctx, manager, testApplication, 7, "app7"); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	same, _ := manager.GetServiceAccount(7)
	if same != first {
		t.Fatal("pass 2: the same version replaced the cached client")
	}

	if err := f.storeApplicationClient(ctx, manager, testApplication, 7, "app7"); err != nil {
		t.Fatalf("pass 3: %v", err)
	}
	rotated, _ := manager.GetServiceAccount(7)
	if rotated == first || rotated.CredentialVersion != "2" {
		t.Fatalf("pass 3: cached client not replaced (version %q)", rotated.CredentialVersion)
	}
	sendThrough(t, rotated)

	if calls != 3 {
		t.Errorf("resolver called %d times, want 3 (once per pass)", calls)
	}
	want := []string{"/v1/projects/project-one/messages:send", "/v1/projects/project-two/messages:send"}
	if strings.Join(srv.sends, ",") != strings.Join(want, ",") {
		t.Errorf("sends = %v, want %v (the rotated service account's project after the version change)", srv.sends, want)
	}
}

// A resolver failure holds the application's messages: the error names the
// application and the cause, and no client is built or replaced.
func TestServiceAccountResolverErrorHoldsMessages(t *testing.T) {
	srv := newFakeFCMServer(t)
	ctx := context.Background()
	cause := errors.New("secret store: read path fcm/app7 version 3: permission denied")

	cases := []struct {
		name     string
		cached   bool // a client of version 1 is cached before the failing pass
		step     resolverStep
		wantText []string
	}{
		{"resolver error, nothing cached", false, resolverStep{err: cause},
			[]string{"app7", "id 7", "held", cause.Error()}},
		{"resolver error, version 1 cached", true, resolverStep{err: cause},
			[]string{"app7", "id 7", "held", cause.Error()}},
		{"no service account", false, resolverStep{version: "3"},
			[]string{"app7", "no service account", "held"}},
		{"empty version", true, resolverStep{data: testServiceAccount(t, srv, "project-two")},
			[]string{"app7", "empty credential version", "held"}},
	}
	for _, c := range cases {
		manager := fcm.NewFirebaseAppManager()
		var before *fcm.FirebaseServiceAccount
		if c.cached {
			var err error
			before, err = manager.StoreApplicationVersion(ctx, 7, "1", testServiceAccount(t, srv, "project-one"))
			if err != nil {
				t.Fatal(err)
			}
		}
		calls := 0
		f := &FirebaseCloudMessaging{ServiceAccountResolver: scriptedResolver([]resolverStep{c.step}, &calls)}

		err := f.storeApplicationClient(ctx, manager, testApplication, 7, "app7")
		if err == nil {
			t.Errorf("%s: no error, want the application's messages held", c.name)
			continue
		}
		for _, w := range c.wantText {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: error %q does not name %q", c.name, err.Error(), w)
			}
		}
		if c.step.err != nil && !errors.Is(err, cause) {
			t.Errorf("%s: error does not wrap the resolver's cause", c.name)
		}
		after, getErr := manager.GetServiceAccount(7)
		if c.cached {
			if after != before {
				t.Errorf("%s: the cached client was replaced on a failed resolve", c.name)
			}
		} else if getErr == nil {
			t.Errorf("%s: a client was cached although the resolve failed", c.name)
		}
	}
}

// Without a resolver the RAW source is read as before and the first client
// built stays cached whatever the row says later.
func TestNoResolverKeepsSourceBehaviour(t *testing.T) {
	srv := newFakeFCMServer(t)
	manager := fcm.NewFirebaseAppManager()
	ctx := context.Background()
	f := &FirebaseCloudMessaging{}

	row := utils.JSON{"id": int64(7), "nameid": "app7", "service_account_source": FcmServiceAccountSourceRaw,
		"service_account_data": testServiceAccount(t, srv, "project-one")}
	if err := f.storeApplicationClient(ctx, manager, row, 7, "app7"); err != nil {
		t.Fatalf("RAW source: %v", err)
	}
	first, err := manager.GetServiceAccount(7)
	if err != nil {
		t.Fatal(err)
	}
	if first.CredentialVersion != "" {
		t.Errorf("RAW source: version %q, want empty", first.CredentialVersion)
	}

	row["service_account_data"] = testServiceAccount(t, srv, "project-two")
	if err := f.storeApplicationClient(ctx, manager, row, 7, "app7"); err != nil {
		t.Fatalf("RAW source, second pass: %v", err)
	}
	if again, _ := manager.GetServiceAccount(7); again != first {
		t.Error("RAW source: the cached client was replaced without a resolver")
	}

	bad := utils.JSON{"id": int64(8), "nameid": "app8", "service_account_source": "NOPE", "service_account_data": utils.JSON{}}
	err = f.storeApplicationClient(ctx, manager, bad, 8, "app8")
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN_SERVICE_ACCOUNT_SOURCE") || !strings.Contains(err.Error(), "app8") {
		t.Errorf("unknown source: error %v, want it to name app8 and UNKNOWN_SERVICE_ACCOUNT_SOURCE", err)
	}
}
