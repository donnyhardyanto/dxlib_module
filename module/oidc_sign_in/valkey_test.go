package oidc_sign_in

// These tests run against a real Valkey, as tools/test-valkey.sh starts one:
//
//	DXLIB_MODULE_TEST_VALKEY=127.0.0.1:<port> DXLIB_MODULE_TEST_VALKEY_ADMIN_PASSWORD=... go test ./module/oidc_sign_in
//
// The states are kept by an ACL user limited to its own key prefix and to the commands README lists for this package,
// and the sessions by another limited to the session store's. Without the variables they are skipped.

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	goredis "github.com/go-redis/redis/v8"
	"github.com/google/uuid"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
	"github.com/donnyhardyanto/dxlib_module/v2/module/credentials"
	"github.com/donnyhardyanto/dxlib_module/v2/module/session"
)

// The commands the state user needs; README's section on this package repeats this list.
const stateACLCommands = "+ping +select +eval +evalsha +script|load +set +get +del"

// The session store's list, as in module/session's tests and README.
const sessionACLCommands = "+ping +select +eval +evalsha +script|load +time +hset +hget +hmget +hdel +del +exists +pexpire +pttl +sadd +srem +smembers"

var _ Connection = (*credentials.RedisConnection)(nil)

type valkeyRig struct {
	*rig
	admin    *goredis.Client
	sessions *session.ValkeyStore
	prefix   string
}

// newValkeyRig keeps the states and the sessions in Valkey. stateAddr, when set, is where the states go instead.
func newValkeyRig(t *testing.T, stateAddr string, change func(*Config)) *valkeyRig {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_VALKEY")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_VALKEY is not set; run tools/test-valkey.sh")
	}
	if stateAddr == "" {
		stateAddr = addr
	}
	ctx := context.Background()
	admin := goredis.NewClient(&goredis.Options{Addr: addr, Password: os.Getenv("DXLIB_MODULE_TEST_VALKEY_ADMIN_PASSWORD")})
	t.Cleanup(func() { _ = admin.Close() })
	if err := admin.Ping(ctx).Err(); err != nil {
		t.Fatalf("admin connection to Valkey at %s: %v", addr, err)
	}
	provider := credentials.NewFixed(nil)
	tag := uuid.NewString()[:8]
	conn := func(addr, user, prefix, commands string) *credentials.RedisConnection {
		pw := "pw-" + uuid.NewString()
		args := []interface{}{"ACL", "SETUSER", user, "on", ">" + pw, "resetkeys", "~" + prefix + "*", "resetchannels", "-@all"}
		for _, c := range strings.Fields(commands) {
			args = append(args, c)
		}
		if err := admin.Do(ctx, args...).Err(); err != nil {
			t.Fatalf("ACL SETUSER %s: %v", user, err)
		}
		t.Cleanup(func() {
			admin.Do(ctx, "ACL", "DELUSER", user)
			if keys, _ := admin.Keys(ctx, prefix+"*").Result(); len(keys) > 0 {
				admin.Del(ctx, keys...)
			}
		})
		provider.Set("valkey/"+user, credentials.Credential{Username: user, Password: pw, Version: "1"})
		c := credentials.NewRedisConnection(user, addr, 0, "valkey/"+user, provider)
		c.CloseGrace = 10 * time.Millisecond
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	r := &valkeyRig{rig: newRig(t, testIssuer, change), admin: admin, prefix: "test" + tag + ":oidc:"}
	sessPrefix := "test" + tag + ":session:"
	var err error
	if r.sessions, err = session.NewValkeyStore(conn(addr, "sess"+tag, sessPrefix, sessionACLCommands), session.Config{KeyPrefix: sessPrefix}, r.audit, nil); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(r.provider)
	if change != nil {
		change(&cfg)
	}
	cfg.KeyPrefix = r.prefix
	if r.signIn, err = New(cfg, conn(stateAddr, "oidc"+tag, r.prefix, stateACLCommands), r.store, r.sessions, r.accounts, r.audit); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestValkeySignInStartsASession(t *testing.T) {
	r := newValkeyRig(t, "", nil)
	res, err := r.signInAll()
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.sessions.Get(context.Background(), res.Token)
	if err != nil {
		t.Fatalf("the session is not in Valkey: %v", err)
	}
	if got.ID != res.Session.ID || got.UserUUID != r.alice || got.AuthMethod != "oidc" {
		t.Fatalf("session %+v", got)
	}
	ev := r.audit.OfKind(auth_audit.LoginSucceeded)
	if len(ev) != 1 || ev[0].UserUUID != r.alice || ev[0].Detail["auth_method"] != "oidc" || ev[0].Detail["provider"] != "TEST" ||
		ev[0].Detail["provider_user_id"] != "subject-1" || ev[0].Detail["client_address"] != "192.0.2.7" {
		t.Fatalf("login audit %+v", ev)
	}
	if strings.Contains(r.log.String(), res.Token) {
		t.Fatal("the log holds the session token")
	}
}

func TestValkeyStateIsHashedTakenOnceAndLivesTenMinutes(t *testing.T) {
	r := newValkeyRig(t, "", nil)
	ctx := context.Background()
	st := r.begin("")
	q := r.provider.authorize(st.URL)
	key := r.prefix + "s:" + hashHex(q.Get("state"))
	keys, err := r.admin.Keys(ctx, r.prefix+"*").Result()
	if err != nil || len(keys) != 1 || keys[0] != key {
		t.Fatalf("keys %v (%v), want only %s", keys, err, key)
	}
	ttl, err := r.admin.PTTL(ctx, key).Result()
	if err != nil || ttl > 10*time.Minute || ttl < 10*time.Minute-10*time.Second {
		t.Fatalf("TTL %s (%v), want 10 minutes", ttl, err)
	}
	stored, err := r.admin.Get(ctx, key).Result()
	if err != nil || strings.Contains(stored, q.Get("state")) || strings.Contains(stored, st.Cookie.Value) {
		t.Fatalf("the record holds the state or the cookie: %s (%v)", stored, err)
	}
	// Another browser is refused, and that uses the state.
	_, err = r.finish(callback(q))
	r.mustRefuse(err, "no sign-in cookie")
	if n, _ := r.admin.Exists(ctx, key).Result(); n != 0 {
		t.Fatal("the state is still in Valkey after its use")
	}
	_, err = r.finish(callback(q, st.Cookie))
	r.mustRefuse(err, "unknown, already used or expired")
}

func TestValkeyAnExpiredStateIsRefused(t *testing.T) {
	r := newValkeyRig(t, "", func(c *Config) { c.StateTTL = time.Second })
	st := r.begin("")
	q := r.provider.authorize(st.URL)
	time.Sleep(1200 * time.Millisecond)
	_, err := r.finish(callback(q, st.Cookie))
	r.mustRefuse(err, "unknown, already used or expired")
}

func TestValkeyDownRefusesWithTheRealReason(t *testing.T) {
	r := newValkeyRig(t, "127.0.0.1:1", nil) // nothing listens there
	_, err := r.signIn.BeginSignIn(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "connection refused") || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Fatalf("want the dial error naming the address, got %v", err)
	}
	_, err = r.finish(callback(map[string][]string{"state": {must(newRandom())}, "code": {"x"}}))
	r.mustRefuse(err, "connection refused")
}
