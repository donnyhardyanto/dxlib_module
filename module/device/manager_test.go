package device

// These tests run against a real Valkey, as tools/test-valkey.sh starts one. Each test makes an ACL user limited to
// its own key prefix and to the commands README lists for the device module (the session store's list), so every
// call below also proves the module works under such an ACL. Without the variables they are skipped.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"math/big"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	goredis "github.com/go-redis/redis/v8"
	"github.com/google/uuid"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
	"github.com/donnyhardyanto/dxlib_module/v2/module/credentials"
)

// The commands the module's ACL user needs; README's device section repeats this list.
const aclCommands = "+ping +select +eval +evalsha +script|load +time +hset +hget +hmget +hdel +del +exists +pexpire +pttl +sadd +srem +smembers"

var _ Connection = (*credentials.RedisConnection)(nil)

type env struct {
	m      *Manager
	reg    *MemoryStore
	audit  *auth_audit.Memory
	alarm  *auth_audit.MemoryAlarm
	codes  *codeBox
	admin  *goredis.Client
	prefix string
	roots  *x509.CertPool
}

// codeBox catches the one-time codes the sender would mail.
type codeBox struct {
	mu   sync.Mutex
	last map[string]string
}

func (c *codeBox) send(_ context.Context, d Device, code string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = map[string]string{}
	}
	c.last[d.ID] = code
	return "We sent a code to your email address.", nil
}

func (c *codeBox) code(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last[id]
}

func newEnv(t *testing.T, mod func(*Config)) *env {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_VALKEY")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_VALKEY is not set; run tools/test-valkey.sh")
	}
	admin := goredis.NewClient(&goredis.Options{Addr: addr, Password: os.Getenv("DXLIB_MODULE_TEST_VALKEY_ADMIN_PASSWORD")})
	t.Cleanup(func() { _ = admin.Close() })
	ctx := context.Background()
	tag := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	prefix, user, pw := "test"+tag+":device:", "dev"+tag, "pw-"+uuid.NewString()
	args := []interface{}{"ACL", "SETUSER", user, "on", ">" + pw, "resetkeys", "~" + prefix + "*", "resetchannels", "-@all"}
	for _, c := range strings.Fields(aclCommands) {
		args = append(args, c)
	}
	if err := admin.Do(ctx, args...).Err(); err != nil {
		t.Fatalf("ACL SETUSER: %v", err)
	}
	t.Cleanup(func() {
		admin.Do(context.Background(), "ACL", "DELUSER", user)
		if keys, _ := admin.Keys(context.Background(), prefix+"*").Result(); len(keys) > 0 {
			admin.Del(context.Background(), keys...)
		}
	})
	provider := credentials.NewFixed(map[string]credentials.Credential{"valkey/devices": {Username: user, Password: pw, Version: "1"}})
	conn := credentials.NewRedisConnection("devices-test", addr, 0, "valkey/devices", provider)
	conn.CloseGrace = 10 * time.Millisecond
	t.Cleanup(func() { _ = conn.Close() })

	e := &env{reg: &MemoryStore{}, audit: &auth_audit.Memory{}, alarm: &auth_audit.MemoryAlarm{}, codes: &codeBox{}, admin: admin, prefix: prefix}
	// The attestation root is made per test; buildAppAttest makes its own, so the iOS attester is set per enrolment
	// through e.roots below.
	cfg := Config{KeyPrefix: prefix, Attesters: map[Platform]Attester{IOS: rootSwitch{e}}}
	if mod != nil {
		mod(&cfg)
	}
	otp := &OneTimeCode{Conn: conn, KeyPrefix: prefix + "otp:", Send: e.codes.send}
	m, err := New(cfg, conn, e.reg, e.audit, e.alarm, otp)
	if err != nil {
		t.Fatal(err)
	}
	e.m = m
	return e
}

// rootSwitch is an App Attest attester whose root is the one the last test fixture made.
type rootSwitch struct{ e *env }

func (r rootSwitch) Verify(ctx context.Context, in AttestationInput) (AttestationResult, error) {
	return (&AppAttest{AppID: testAppID, Roots: r.e.roots}).Verify(ctx, in)
}

// phone is an install with its device key.
type phone struct {
	key *ecdsa.PrivateKey
	pub []byte
	dev *Device
}

func newPhone(t *testing.T) *phone {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	return &phone{key: k, pub: der}
}

func (p *phone) sign(t *testing.T, msg []byte) []byte {
	h := sha256.Sum256(msg)
	sig, err := ecdsa.SignASN1(rand.Reader, p.key, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func (p *phone) proof(t *testing.T, method, path, token string) Proof {
	ts := time.Now().UnixMilli()
	return Proof{UnixMillis: ts, Signature: p.sign(t, ProofMessage(method, path, ts, token, ""))}
}

// enrol runs BeginEnrolment and Enrol for a phone of user, with an App Attest attestation when attest is set.
func (e *env) enrol(t *testing.T, p *phone, user string, attest bool) (*Device, error) {
	t.Helper()
	ctx := context.Background()
	ch, err := e.m.BeginEnrolment(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(ch.Value)
	r := EnrolRequest{UserUUID: user, Challenge: ch.Value, Platform: IOS, Model: "iPhone16,1", OSVersion: "26.1", AppVersion: "1.4.0",
		InstalledAt: time.Now().Add(-24 * time.Hour), PublicKey: p.pub, Signature: p.sign(t, EnrolmentMessage(raw, p.pub)), ClientAddress: "198.51.100.7"}
	if attest {
		f := buildAppAttest(t, AttestationChallenge(raw, p.pub), fixtureOptions{})
		e.roots = f.roots
		r.Attestation, r.AttestKeyID = f.object, f.keyID
	}
	d, err := e.m.Enrol(ctx, r)
	if err == nil {
		p.dev = d
	}
	return d, err
}

// verify runs the one-time code step and returns the first tokens.
func (e *env) verify(t *testing.T, p *phone) *TokenPair {
	t.Helper()
	ctx := context.Background()
	if _, err := e.m.StartVerification(ctx, p.dev.ID, OneTimeCodeMethod, "198.51.100.7"); err != nil {
		t.Fatal(err)
	}
	tp, err := e.m.Verify(ctx, p.dev.ID, OneTimeCodeMethod, e.codes.code(p.dev.ID), "198.51.100.7")
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	return tp
}

func (e *env) call(t *testing.T, p *phone, deviceID, token string) (*Principal, error) {
	return e.m.Authenticate(context.Background(), AuthRequest{DeviceID: deviceID, AccessToken: token, Method: "GET", Path: "/api/me",
		Proof: p.proof(t, "GET", "/api/me", token), ClientAddress: "198.51.100.7"})
}

func TestValkeyEnrolVerifyAndUseADevice(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.RequireAttestation = map[Platform]bool{IOS: true} })
	ctx := context.Background()
	user := uuid.NewString()
	p := newPhone(t)
	d, err := e.enrol(t, p, user, true)
	if err != nil {
		t.Fatalf("Enrol: %v", err)
	}
	if d.Status != Pending || d.AttestationFormat != "apple-appattest" || d.KeyID != keyID(p.pub) || d.Model != "iPhone16,1" {
		t.Fatalf("enrolled %+v", d)
	}
	// Pending: no tokens without the verification.
	if _, err := e.m.Claim(ctx, d.ID, p.proof(t, "CLAIM", d.ID, ""), ""); !errors.Is(err, ErrNotActive) {
		t.Fatalf("Claim of a pending device: %v", err)
	}
	if _, err := e.m.StartVerification(ctx, d.ID, OneTimeCodeMethod, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Verify(ctx, d.ID, OneTimeCodeMethod, "000000x", ""); !errors.Is(err, ErrRefused) {
		t.Fatalf("wrong code: %v", err)
	}
	tp, err := e.m.Verify(ctx, d.ID, OneTimeCodeMethod, e.codes.code(d.ID), "")
	if err != nil {
		t.Fatalf("right code: %v", err)
	}
	if got, _ := e.reg.ByID(ctx, d.ID); got.Status != Active || got.VerifiedMethod != OneTimeCodeMethod || got.LastSeenAt.IsZero() {
		t.Fatalf("after verification %+v", got)
	}
	pr, err := e.call(t, p, d.ID, tp.AccessToken)
	if err != nil || pr.UserUUID != user || pr.DeviceID != d.ID {
		t.Fatalf("Authenticate: %+v, %v", pr, err)
	}
	for _, k := range []auth_audit.Kind{auth_audit.DeviceEnrolled, auth_audit.DeviceVerified, auth_audit.DeviceTokenIssued, auth_audit.DeviceVerifyFailed} {
		if len(e.audit.OfKind(k)) != 1 {
			t.Fatalf("audit %s: %+v", k, e.audit.Events())
		}
	}
	if len(e.alarm.Warnings()) != 0 {
		t.Fatalf("warnings for a working app: %+v", e.alarm.Warnings())
	}
	// Valkey holds no token, only hashes.
	keys, _ := e.admin.Keys(ctx, e.prefix+"*").Result()
	for _, k := range keys {
		if strings.Contains(k, tp.AccessToken) || strings.Contains(k, tp.RefreshToken) {
			t.Fatalf("key %q holds a token", k)
		}
	}
}

func TestValkeyEnrolmentRefusals(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.RequireAttestation = map[Platform]bool{IOS: true}; c.MaxDevicesPerUser = 2 })
	ctx := context.Background()
	user := uuid.NewString()

	// Required attestation missing.
	if _, err := e.enrol(t, newPhone(t), user, false); !errors.Is(err, ErrRefused) {
		t.Fatalf("no attestation: %v", err)
	}
	if len(e.alarm.OfKind(WarnAttestationCheck)) != 1 {
		t.Fatalf("warnings %+v", e.alarm.Warnings())
	}

	// A signature by another key.
	p, other := newPhone(t), newPhone(t)
	ch, _ := e.m.BeginEnrolment(ctx, user)
	raw, _ := base64.RawURLEncoding.DecodeString(ch.Value)
	f := buildAppAttest(t, AttestationChallenge(raw, p.pub), fixtureOptions{})
	e.roots = f.roots
	if _, err := e.m.Enrol(ctx, EnrolRequest{UserUUID: user, Challenge: ch.Value, Platform: IOS, PublicKey: p.pub, Signature: other.sign(t, EnrolmentMessage(raw, p.pub)),
		Attestation: f.object, AttestKeyID: f.keyID}); !errors.Is(err, ErrRefused) {
		t.Fatalf("signature by another key: %v", err)
	}
	if len(e.alarm.OfKind(WarnEnrolSignature)) != 1 {
		t.Fatalf("warnings %+v", e.alarm.Warnings())
	}
	// The challenge was taken by that attempt: it cannot be used again.
	if _, err := e.m.Enrol(ctx, EnrolRequest{UserUUID: user, Challenge: ch.Value, Platform: IOS, PublicKey: p.pub, Signature: p.sign(t, EnrolmentMessage(raw, p.pub)),
		Attestation: f.object, AttestKeyID: f.keyID}); !errors.Is(err, ErrRefused) {
		t.Fatalf("reused challenge: %v", err)
	}
	// Another user's challenge.
	ch2, _ := e.m.BeginEnrolment(ctx, uuid.NewString())
	raw2, _ := base64.RawURLEncoding.DecodeString(ch2.Value)
	if _, err := e.m.Enrol(ctx, EnrolRequest{UserUUID: user, Challenge: ch2.Value, Platform: IOS, PublicKey: p.pub, Signature: p.sign(t, EnrolmentMessage(raw2, p.pub))}); !errors.Is(err, ErrRefused) {
		t.Fatalf("another user's challenge: %v", err)
	}
	// An attestation made over another key (the attestation vouches for a key, not only the app).
	ch3, _ := e.m.BeginEnrolment(ctx, user)
	raw3, _ := base64.RawURLEncoding.DecodeString(ch3.Value)
	f3 := buildAppAttest(t, AttestationChallenge(raw3, other.pub), fixtureOptions{})
	e.roots = f3.roots
	if _, err := e.m.Enrol(ctx, EnrolRequest{UserUUID: user, Challenge: ch3.Value, Platform: IOS, PublicKey: p.pub, Signature: p.sign(t, EnrolmentMessage(raw3, p.pub)),
		Attestation: f3.object, AttestKeyID: f3.keyID}); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "nonce") {
		t.Fatalf("attestation over another key: %v", err)
	}

	// The limit, and the same key twice.
	p1, p2 := newPhone(t), newPhone(t)
	if _, err := e.enrol(t, p1, user, true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.enrol(t, p1, user, true); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("same key again: %v", err)
	}
	if _, err := e.enrol(t, p2, user, true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.enrol(t, newPhone(t), user, true); !errors.Is(err, ErrTooMany) {
		t.Fatalf("third device over a limit of 2: %v", err)
	}
	// Revoking one makes room.
	if err := e.m.Revoke(ctx, user, user, p1.dev.ID, "lost"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.enrol(t, newPhone(t), user, true); err != nil {
		t.Fatalf("after a revocation: %v", err)
	}
	if len(e.audit.OfKind(auth_audit.DeviceEnrolFailed)) < 6 {
		t.Fatalf("failed enrolments audited: %+v", e.audit.OfKind(auth_audit.DeviceEnrolFailed))
	}
}

func TestValkeyAttestationOptionalWhereNotRequired(t *testing.T) {
	e := newEnv(t, nil)
	p := newPhone(t)
	d, err := e.enrol(t, p, uuid.NewString(), false)
	if err != nil || d.AttestationFormat != "" {
		t.Fatalf("enrol without attestation: %+v, %v", d, err)
	}
	// An Android attestation with no Android attester configured is refused rather than ignored.
	ctx := context.Background()
	user := uuid.NewString()
	ch, _ := e.m.BeginEnrolment(ctx, user)
	raw, _ := base64.RawURLEncoding.DecodeString(ch.Value)
	q := newPhone(t)
	if _, err := e.m.Enrol(ctx, EnrolRequest{UserUUID: user, Challenge: ch.Value, Platform: Android, PublicKey: q.pub,
		Signature: q.sign(t, EnrolmentMessage(raw, q.pub)), Attestation: []byte("token")}); !errors.Is(err, ErrRefused) {
		t.Fatalf("attestation with no attester: %v", err)
	}
}

func TestValkeyTokenFromAnotherDeviceIsRefusedAndReported(t *testing.T) {
	e := newEnv(t, nil)
	user := uuid.NewString()
	a, b := newPhone(t), newPhone(t)
	if _, err := e.enrol(t, a, user, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.enrol(t, b, user, false); err != nil {
		t.Fatal(err)
	}
	ta, tb := e.verify(t, a), e.verify(t, b)
	if _, err := e.call(t, b, b.dev.ID, tb.AccessToken); err != nil {
		t.Fatal(err)
	}
	// A's token sent as device B, signed by B.
	if _, err := e.call(t, b, b.dev.ID, ta.AccessToken); !errors.Is(err, ErrRefused) {
		t.Fatalf("A's token as B: %v", err)
	}
	if ws := e.alarm.OfKind(WarnWrongDevice); len(ws) != 1 || ws[0].DeviceID != a.dev.ID || ws[0].UserUUID != user {
		t.Fatalf("warnings %+v", e.alarm.Warnings())
	}
	// A's token and id, copied to B (B cannot sign with A's key).
	if _, err := e.call(t, b, a.dev.ID, ta.AccessToken); !errors.Is(err, ErrRefused) {
		t.Fatalf("A's token and id with B's key: %v", err)
	}
	if len(e.alarm.OfKind(WarnProofInvalid)) != 1 {
		t.Fatalf("warnings %+v", e.alarm.Warnings())
	}
	// The same proof twice.
	pr := a.proof(t, "GET", "/api/me", ta.AccessToken)
	req := AuthRequest{DeviceID: a.dev.ID, AccessToken: ta.AccessToken, Method: "GET", Path: "/api/me", Proof: pr}
	if _, err := e.m.Authenticate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Authenticate(context.Background(), req); !errors.Is(err, ErrRefused) {
		t.Fatalf("replayed proof: %v", err)
	}
	if len(e.alarm.OfKind(WarnProofReplayed)) != 1 {
		t.Fatalf("warnings %+v", e.alarm.Warnings())
	}
	// A proof for another path, and one too old.
	other := a.proof(t, "POST", "/api/pay", ta.AccessToken)
	if _, err := e.m.Authenticate(context.Background(), AuthRequest{DeviceID: a.dev.ID, AccessToken: ta.AccessToken, Method: "GET", Path: "/api/me", Proof: other}); !errors.Is(err, ErrRefused) {
		t.Fatalf("proof for another request: %v", err)
	}
	old := time.Now().Add(-10 * time.Minute).UnixMilli()
	stale := Proof{UnixMillis: old, Signature: a.sign(t, ProofMessage("GET", "/api/me", old, ta.AccessToken, ""))}
	if _, err := e.m.Authenticate(context.Background(), AuthRequest{DeviceID: a.dev.ID, AccessToken: ta.AccessToken, Method: "GET", Path: "/api/me", Proof: stale}); !errors.Is(err, ErrRefused) {
		t.Fatalf("old proof: %v", err)
	}
	// An unknown token is a plain refusal.
	if _, err := e.call(t, a, a.dev.ID, "unknown"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("unknown token: %v", err)
	}
}

// flipS returns the same ECDSA signature with s replaced by n-s: a different DER string that verifies as well.
func flipS(t *testing.T, sig []byte) []byte {
	t.Helper()
	var v struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(sig, &v); err != nil {
		t.Fatal(err)
	}
	v.S = new(big.Int).Sub(elliptic.P256().Params().N, v.S)
	out, err := asn1.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestValkeyProofWithSFlippedIsAReplay(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p := newPhone(t)
	if _, err := e.enrol(t, p, uuid.NewString(), false); err != nil {
		t.Fatal(err)
	}
	tp := e.verify(t, p)
	pr := p.proof(t, "GET", "/api/me", tp.AccessToken)
	flipped := Proof{UnixMillis: pr.UnixMillis, Signature: flipS(t, pr.Signature)}
	h := sha256.Sum256(ProofMessage("GET", "/api/me", pr.UnixMillis, tp.AccessToken, ""))
	if bytes.Equal(flipped.Signature, pr.Signature) || !ecdsa.VerifyASN1(&p.key.PublicKey, h[:], flipped.Signature) {
		t.Fatal("the flipped signature must differ from the original and still verify")
	}
	r := AuthRequest{DeviceID: p.dev.ID, AccessToken: tp.AccessToken, Method: "GET", Path: "/api/me", Proof: pr}
	if _, err := e.m.Authenticate(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Proof = flipped
	if _, err := e.m.Authenticate(ctx, r); !errors.Is(err, ErrRefused) {
		t.Fatalf("the proof with s flipped: %v", err)
	}
	if len(e.alarm.OfKind(WarnProofReplayed)) != 1 || len(e.alarm.OfKind(WarnProofInvalid)) != 0 {
		t.Fatalf("want one device_proof_replayed and no device_proof_invalid, got %+v", e.alarm.Warnings())
	}
	// The other way round: the flipped one first, then the original.
	pr2 := p.proof(t, "GET", "/api/me", tp.AccessToken)
	r.Proof = Proof{UnixMillis: pr2.UnixMillis, Signature: flipS(t, pr2.Signature)}
	if _, err := e.m.Authenticate(ctx, r); err != nil {
		t.Fatalf("a high-s or low-s proof sent first is accepted: %v", err)
	}
	r.Proof = pr2
	if _, err := e.m.Authenticate(ctx, r); !errors.Is(err, ErrRefused) || len(e.alarm.OfKind(WarnProofReplayed)) != 2 {
		t.Fatalf("the original after its flipped twin: %v, %+v", err, e.alarm.Warnings())
	}
}

func TestCanonicalSignature(t *testing.T) {
	p := newPhone(t)
	sig := p.sign(t, []byte("m"))
	a, ok1 := canonicalSignature(sig)
	b, ok2 := canonicalSignature(flipS(t, sig))
	if !ok1 || !ok2 || !bytes.Equal(a, b) {
		t.Fatalf("a signature and its flipped twin must have one canonical form (%v %v)", ok1, ok2)
	}
	for name, bad := range map[string][]byte{"empty": nil, "not asn1": []byte("xyz"), "trailing": append(append([]byte{}, sig...), 0)} {
		if _, ok := canonicalSignature(bad); ok {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func TestValkeyRefreshRotatesAndReuseEndsTheDevicesTokens(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p := newPhone(t)
	if _, err := e.enrol(t, p, uuid.NewString(), false); err != nil {
		t.Fatal(err)
	}
	first := e.verify(t, p)
	second, err := e.m.Refresh(ctx, p.dev.ID, first.RefreshToken, p.proof(t, "REFRESH", p.dev.ID, first.RefreshToken), "")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if second.AccessToken == first.AccessToken || second.RefreshToken == first.RefreshToken {
		t.Fatal("Refresh kept a token")
	}
	if _, err := e.call(t, p, p.dev.ID, second.AccessToken); err != nil {
		t.Fatal(err)
	}
	// A refresh signed by another key is refused without ending anything.
	q := newPhone(t)
	if _, err := e.m.Refresh(ctx, p.dev.ID, second.RefreshToken, q.proof(t, "REFRESH", p.dev.ID, second.RefreshToken), ""); !errors.Is(err, ErrRefused) {
		t.Fatalf("refresh with another key: %v", err)
	}
	if _, err := e.call(t, p, p.dev.ID, second.AccessToken); err != nil {
		t.Fatalf("a forged refresh ended the tokens: %v", err)
	}
	// The first refresh token again: every token of the device ends.
	if _, err := e.m.Refresh(ctx, p.dev.ID, first.RefreshToken, p.proof(t, "REFRESH", p.dev.ID, first.RefreshToken), ""); !errors.Is(err, ErrRefused) {
		t.Fatalf("reused refresh token: %v", err)
	}
	if len(e.alarm.OfKind(WarnRefreshReused)) != 1 {
		t.Fatalf("warnings %+v", e.alarm.Warnings())
	}
	if _, err := e.call(t, p, p.dev.ID, second.AccessToken); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("access token after the reuse: %v", err)
	}
	if _, err := e.m.Refresh(ctx, p.dev.ID, second.RefreshToken, p.proof(t, "REFRESH", p.dev.ID, second.RefreshToken), ""); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("newest refresh after the reuse: %v", err)
	}
	// The device verifies again and goes on.
	third := e.verify(t, p)
	if _, err := e.call(t, p, p.dev.ID, third.AccessToken); err != nil {
		t.Fatal(err)
	}
}

// The device's token set holds only tokens that still work: a spent refresh token leaves it at once, an expired
// access token at the next issue, so an app that refreshes all day keeps it small.
func TestValkeyTokenSetStaysBoundedOverRefreshes(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.AccessTTL = time.Second })
	ctx := context.Background()
	p := newPhone(t)
	if _, err := e.enrol(t, p, uuid.NewString(), false); err != nil {
		t.Fatal(err)
	}
	tp := e.verify(t, p)
	set := e.prefix + "d:" + p.dev.ID
	var spent []string
	for i := 0; i < 4; i++ {
		time.Sleep(1200 * time.Millisecond) // the last access token expires, as it does between refreshes in an app
		next, err := e.m.Refresh(ctx, p.dev.ID, tp.RefreshToken, p.proof(t, "REFRESH", p.dev.ID, tp.RefreshToken), "")
		if err != nil {
			t.Fatalf("refresh %d: %v", i+1, err)
		}
		spent = append(spent, tp.RefreshToken)
		tp = next
		// 2: the access and refresh token in use (1 if a stall let the new access token expire already).
		if n, err := e.admin.SCard(ctx, set).Result(); err != nil || n < 1 || n > 2 {
			t.Fatalf("after refresh %d the token set holds %d members (%v), want at most 2", i+1, n, err)
		}
	}
	// A spent refresh token is out of the set but still known, so its reuse still ends the device's tokens.
	if _, err := e.m.Refresh(ctx, p.dev.ID, spent[0], p.proof(t, "REFRESH", p.dev.ID, spent[0]), ""); !errors.Is(err, ErrRefused) {
		t.Fatalf("reuse of the first refresh token: %v", err)
	}
	if _, err := e.call(t, p, p.dev.ID, tp.AccessToken); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("the access token in use after the reuse: %v", err)
	}
}

// A Revoke that ends the device's tokens after Verify read the registry (still active) is not undone by the issue.
func TestValkeyIssueAfterARacingRevokeIsRefused(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p := newPhone(t)
	if _, err := e.enrol(t, p, uuid.NewString(), false); err != nil {
		t.Fatal(err)
	}
	e.verify(t, p)
	// Revoke's Valkey half only: the registry still says active, as it does for a Verify that read it first.
	if _, err := e.m.endTokens(ctx, p.dev.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.StartVerification(ctx, p.dev.ID, OneTimeCodeMethod, ""); err != nil {
		t.Fatal(err)
	}
	if tp, err := e.m.Verify(ctx, p.dev.ID, OneTimeCodeMethod, e.codes.code(p.dev.ID), ""); !errors.Is(err, ErrRevoked) || tp != nil {
		t.Fatalf("Verify after the device was revoked in Valkey: %v, %+v", err, tp)
	}
	if st, _ := e.admin.HGet(ctx, e.prefix+"k:"+p.dev.ID, "st").Result(); st != "revoked" {
		t.Fatalf("the revoked mark was overwritten: st=%q", st)
	}
	if n, _ := e.admin.Exists(ctx, e.prefix+"d:"+p.dev.ID).Result(); n != 0 {
		t.Fatal("tokens were stored for a revoked device")
	}
}

func TestValkeyAccessTokenExpires(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.AccessTTL = 300 * time.Millisecond })
	p := newPhone(t)
	if _, err := e.enrol(t, p, uuid.NewString(), false); err != nil {
		t.Fatal(err)
	}
	tp := e.verify(t, p)
	time.Sleep(500 * time.Millisecond)
	if _, err := e.call(t, p, p.dev.ID, tp.AccessToken); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("expired access token: %v", err)
	}
	if _, err := e.m.Refresh(context.Background(), p.dev.ID, tp.RefreshToken, p.proof(t, "REFRESH", p.dev.ID, tp.RefreshToken), ""); err != nil {
		t.Fatalf("refresh after the access token expired: %v", err)
	}
}

func TestValkeyRevokedDeviceIsRefusedAndReported(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	user, admin := uuid.NewString(), uuid.NewString()
	p, q := newPhone(t), newPhone(t)
	if _, err := e.enrol(t, p, user, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.enrol(t, q, user, false); err != nil {
		t.Fatal(err)
	}
	tp, tq := e.verify(t, p), e.verify(t, q)
	list, err := e.m.List(ctx, user)
	if err != nil || len(list) != 2 {
		t.Fatalf("List: %+v, %v", list, err)
	}
	// Another user cannot revoke it.
	if err := e.m.Revoke(ctx, admin, uuid.NewString(), p.dev.ID, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke as another user's device: %v", err)
	}
	if err := e.m.Revoke(ctx, admin, user, p.dev.ID, "reported stolen"); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.reg.ByID(ctx, p.dev.ID); got.Status != Revoked || got.RevokedBy != admin || got.RevokeReason != "reported stolen" {
		t.Fatalf("after Revoke %+v", got)
	}
	if ev := e.audit.OfKind(auth_audit.DeviceRevoked); len(ev) != 1 || ev[0].ActorUUID != admin || ev[0].Detail["tokens_ended"] != "2" {
		t.Fatalf("audit %+v", ev)
	}
	// Its tokens ended; the access token is gone, so its use is a plain refusal; the device's own steps are
	// refused and reported.
	if _, err := e.call(t, p, p.dev.ID, tp.AccessToken); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("revoked device's token: %v", err)
	}
	if _, err := e.m.Refresh(ctx, p.dev.ID, tp.RefreshToken, p.proof(t, "REFRESH", p.dev.ID, tp.RefreshToken), ""); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("revoked device's refresh: %v", err)
	}
	if _, err := e.m.StartVerification(ctx, p.dev.ID, OneTimeCodeMethod, ""); !errors.Is(err, ErrRevoked) {
		t.Fatalf("revoked device verifying again: %v", err)
	}
	if err := e.m.Approve(ctx, admin, p.dev.ID, "admin_approval", ""); !errors.Is(err, ErrRevoked) {
		t.Fatalf("approving a revoked device: %v", err)
	}
	if len(e.alarm.OfKind(WarnRevokedUsed)) != 2 {
		t.Fatalf("warnings %+v", e.alarm.Warnings())
	}
	// The other device is untouched.
	if _, err := e.call(t, q, q.dev.ID, tq.AccessToken); err != nil {
		t.Fatalf("the other device: %v", err)
	}
}

func TestValkeyRevokedDeviceWithATokenLeftIsReported(t *testing.T) {
	// A token that outlived the revocation in Valkey (the end failed and was not retried) meets the revoked mark.
	e := newEnv(t, nil)
	ctx := context.Background()
	user := uuid.NewString()
	p := newPhone(t)
	if _, err := e.enrol(t, p, user, false); err != nil {
		t.Fatal(err)
	}
	tp := e.verify(t, p)
	if err := e.reg.SetRevoked(ctx, user, p.dev.ID, user, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.admin.HSet(ctx, e.prefix+"k:"+p.dev.ID, "st", "revoked").Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.call(t, p, p.dev.ID, tp.AccessToken); !errors.Is(err, ErrRevoked) {
		t.Fatalf("token of a revoked device: %v", err)
	}
	if len(e.alarm.OfKind(WarnRevokedUsed)) != 1 {
		t.Fatalf("warnings %+v", e.alarm.Warnings())
	}
}

func TestValkeyApproveThenClaimOnce(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	user, admin := uuid.NewString(), uuid.NewString()
	p := newPhone(t)
	if _, err := e.enrol(t, p, user, false); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Approve(ctx, admin, p.dev.ID, "admin_approval", ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.reg.ByID(ctx, p.dev.ID); got.Status != Active || got.VerifiedBy != admin || got.VerifiedMethod != "admin_approval" {
		t.Fatalf("after Approve %+v", got)
	}
	// Claimed with another key: refused and reported.
	if _, err := e.m.Claim(ctx, p.dev.ID, newPhone(t).proof(t, "CLAIM", p.dev.ID, ""), ""); !errors.Is(err, ErrRefused) {
		t.Fatalf("claim with another key: %v", err)
	}
	tp, err := e.m.Claim(ctx, p.dev.ID, p.proof(t, "CLAIM", p.dev.ID, ""), "")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if _, err := e.call(t, p, p.dev.ID, tp.AccessToken); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Claim(ctx, p.dev.ID, p.proof(t, "CLAIM", p.dev.ID, ""), ""); !errors.Is(err, ErrRefused) {
		t.Fatalf("second Claim: %v", err)
	}
}

func TestValkeyOneTimeCodeAttemptsRunOut(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p := newPhone(t)
	if _, err := e.enrol(t, p, uuid.NewString(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.StartVerification(ctx, p.dev.ID, OneTimeCodeMethod, ""); err != nil {
		t.Fatal(err)
	}
	code := e.codes.code(p.dev.ID)
	for i := 0; i < 5; i++ {
		_, err := e.m.Verify(ctx, p.dev.ID, OneTimeCodeMethod, "wrong", "")
		if !errors.Is(err, ErrRefused) || (i == 4) != errors.Is(err, ErrAttemptsExhausted) {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	if _, err := e.m.Verify(ctx, p.dev.ID, OneTimeCodeMethod, code, ""); !errors.Is(err, ErrRefused) {
		t.Fatalf("the right code after the attempts ran out: %v", err)
	}
	if len(e.alarm.OfKind(WarnVerifyExhausted)) != 1 {
		t.Fatalf("warnings %+v", e.alarm.Warnings())
	}
	// Locked out: a new Start sends no code and says when one can be sent again.
	sent := e.codes.code(p.dev.ID)
	if _, err := e.m.StartVerification(ctx, p.dev.ID, OneTimeCodeMethod, ""); !errors.Is(err, ErrAttemptsExhausted) || !errors.Is(err, ErrRefused) ||
		!strings.Contains(err.Error(), "can be sent again in") {
		t.Fatalf("Start while locked out: %v", err)
	}
	if e.codes.code(p.dev.ID) != sent {
		t.Fatal("a code was sent while the device was locked out")
	}
	failures := e.prefix + "otp:f:" + p.dev.ID
	if ttl, _ := e.admin.PTTL(ctx, failures).Result(); ttl < 9*time.Minute || ttl > 10*time.Minute {
		t.Fatalf("the lock-out lasts %v, want the code TTL (10 minutes) from the last wrong answer", ttl)
	}
	// Once it runs out (here: deleted), a new step works and a right answer clears the count.
	e.admin.Del(ctx, failures)
	if tp := e.verify(t, p); tp.AccessToken == "" {
		t.Fatal("no token")
	}
}

// A new Start replaces the code but does not buy new guesses: MaxAttempts counts per device.
func TestValkeyOneTimeCodeAttemptsSurviveANewStart(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p := newPhone(t)
	if _, err := e.enrol(t, p, uuid.NewString(), false); err != nil {
		t.Fatal(err)
	}
	wrong := func(n int) error {
		var err error
		for i := 0; i < n; i++ {
			_, err = e.m.Verify(ctx, p.dev.ID, OneTimeCodeMethod, "wrong", "")
		}
		return err
	}
	if _, err := e.m.StartVerification(ctx, p.dev.ID, OneTimeCodeMethod, ""); err != nil {
		t.Fatal(err)
	}
	if err := wrong(3); errors.Is(err, ErrAttemptsExhausted) {
		t.Fatalf("exhausted after 3: %v", err)
	}
	if _, err := e.m.StartVerification(ctx, p.dev.ID, OneTimeCodeMethod, ""); err != nil {
		t.Fatal(err)
	}
	if err := wrong(1); errors.Is(err, ErrAttemptsExhausted) {
		t.Fatalf("exhausted after 4: %v", err)
	}
	if err := wrong(1); !errors.Is(err, ErrAttemptsExhausted) {
		t.Fatalf("the fifth wrong answer, after a new Start: %v", err)
	}
	// A right answer before the limit clears the count.
	q := newPhone(t)
	if _, err := e.enrol(t, q, uuid.NewString(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.StartVerification(ctx, q.dev.ID, OneTimeCodeMethod, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Verify(ctx, q.dev.ID, OneTimeCodeMethod, "wrong", ""); err == nil {
		t.Fatal("a wrong code was accepted")
	}
	if _, err := e.m.Verify(ctx, q.dev.ID, OneTimeCodeMethod, e.codes.code(q.dev.ID), ""); err != nil {
		t.Fatal(err)
	}
	if n, _ := e.admin.Exists(ctx, e.prefix+"otp:f:"+q.dev.ID).Result(); n != 0 {
		t.Fatal("the wrong-answer count stayed after a right answer")
	}
}

func TestNewChecksItsConfig(t *testing.T) {
	reg, audit := &MemoryStore{}, &auth_audit.Memory{}
	conn := credentials.NewRedisConnection("x", "127.0.0.1:1", 0, "x", credentials.NewFixed(nil))
	for name, cfg := range map[string]Config{
		"bad prefix":            {KeyPrefix: "bad prefix"},
		"access over refresh":   {KeyPrefix: "a:", AccessTTL: time.Hour, RefreshTTL: time.Minute},
		"required, no attester": {KeyPrefix: "a:", RequireAttestation: map[Platform]bool{Android: true}},
	} {
		if _, err := New(cfg, conn, reg, audit, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	m, err := New(Config{KeyPrefix: "a:"}, conn, reg, audit, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := m.Config()
	if c.AccessTTL != DefaultAccessTTL || c.RefreshTTL != DefaultRefreshTTL || c.ChallengeTTL != DefaultChallengeTTL || c.MaxDevicesPerUser != DefaultMaxDevicesPerUser {
		t.Fatalf("defaults %+v", c)
	}
	if _, err := New(Config{KeyPrefix: "a:"}, conn, reg, audit, nil, &OneTimeCode{}, &OneTimeCode{}); err == nil {
		t.Fatal("two verifiers of one method accepted")
	}
}
