package device

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib/log"
	"github.com/google/uuid"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
)

// Connection runs the module's Lua scripts on Valkey. credentials.RedisConnection implements it. A nil reply is
// (nil, nil); op names the operation in errors.
type Connection interface {
	Eval(ctx context.Context, op, script string, keys []string, args ...interface{}) (interface{}, error)
}

// Manager enrols, verifies and revokes devices and issues and checks their tokens.
type Manager struct {
	cfg       Config
	conn      Connection
	reg       Registry
	audit     auth_audit.Sink
	alarm     auth_audit.Alarm
	verifiers map[string]Verifier
	// Log receives the alarm's panics. Default dxlib's log.Log.
	Log *log.DXLog
	// now replaces the clock in tests.
	now func() time.Time
}

// New returns a manager. alarm may be nil; every refusal a working app never causes is then audited only.
func New(cfg Config, conn Connection, reg Registry, audit auth_audit.Sink, alarm auth_audit.Alarm, verifiers ...Verifier) (*Manager, error) {
	if conn == nil || reg == nil || audit == nil {
		return nil, errors.New("device: New needs a Connection, a Registry and an audit Sink")
	}
	c, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}
	m := &Manager{cfg: c, conn: conn, reg: reg, audit: audit, alarm: alarm, verifiers: map[string]Verifier{}, Log: &log.Log, now: time.Now}
	for _, v := range verifiers {
		if v == nil || !methodPattern.MatchString(v.Method()) {
			return nil, errors.New("device: every Verifier needs a Method of 1 to 32 lower-case letters, digits, _ or -")
		}
		if _, dup := m.verifiers[v.Method()]; dup {
			return nil, fmt.Errorf("device: two Verifiers name the method %q", v.Method())
		}
		m.verifiers[v.Method()] = v
	}
	return m, nil
}

// Config returns the manager's configuration with its defaults filled in.
func (m *Manager) Config() Config { return m.cfg }

// The keys, each under Config.KeyPrefix and named by a hash or an id, never by a token.
func (m *Manager) challengeKey(v string) string { return m.cfg.KeyPrefix + "c:" + hashText(v) }
func (m *Manager) accessKey(t string) string    { return m.cfg.KeyPrefix + "a:" + hashText(t) }
func (m *Manager) refreshKey(t string) string   { return m.cfg.KeyPrefix + "r:" + hashText(t) }
func (m *Manager) tokensKey(id string) string   { return m.cfg.KeyPrefix + "d:" + id }
func (m *Manager) deviceKey(id string) string   { return m.cfg.KeyPrefix + "k:" + id }
func (m *Manager) claimKey(id string) string    { return m.cfg.KeyPrefix + "g:" + id }

// proofKey names a proof's once-record by the device and the signature in its canonical form, so the same
// signature with s replaced by n-s (which also verifies) is the same proof. ok is false for a signature that is
// not ASN.1 (r, s).
func (m *Manager) proofKey(deviceID string, sig []byte) (string, bool) {
	c, ok := canonicalSignature(sig)
	if !ok {
		return "", false
	}
	return m.cfg.KeyPrefix + "p:" + hashText(deviceID+":"+string(c)), true
}

func ms(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }

func newSecret() (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, fmt.Errorf("device: reading 32 random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), b, nil
}

// KEYS: challenge. ARGV: user, ttl ms.
const scriptChallengePut = `
if redis.call('EXISTS', KEYS[1]) == 1 then return redis.error_reply('DEVICE_CHALLENGE_COLLISION') end
redis.call('HSET', KEYS[1], 'u', ARGV[1])
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return 1
`

// KEYS: challenge. Returns its user and deletes it, or false.
const scriptChallengeTake = `
local u = redis.call('HGET', KEYS[1], 'u')
if u then redis.call('DEL', KEYS[1]) end
return u
`

// KEYS: access, refresh, device's token set, device key. ARGV: device, user, access ms, refresh ms, public key.
// Returns 1, or 0 (nothing stored) when the device is marked revoked: a Revoke that ran after the caller read the
// registry must not be undone. Members of the token set whose keys have expired are dropped, so the set holds only
// live tokens.
const scriptIssue = `
if redis.call('HGET', KEYS[4], 'st') == 'revoked' then return 0 end
for _, k in ipairs(redis.call('SMEMBERS', KEYS[3])) do
  if redis.call('EXISTS', k) == 0 then redis.call('SREM', KEYS[3], k) end
end
redis.call('HSET', KEYS[1], 'd', ARGV[1], 'u', ARGV[2])
redis.call('PEXPIRE', KEYS[1], ARGV[3])
redis.call('HSET', KEYS[2], 'd', ARGV[1], 'u', ARGV[2], 'x', '0')
redis.call('PEXPIRE', KEYS[2], ARGV[4])
redis.call('SADD', KEYS[3], KEYS[1], KEYS[2])
redis.call('PEXPIRE', KEYS[3], ARGV[4])
redis.call('HSET', KEYS[4], 'u', ARGV[2], 'pk', ARGV[5], 'st', 'active')
redis.call('PEXPIRE', KEYS[4], ARGV[4])
return 1
`

// KEYS: token (access or refresh), device key of the claimed device. Returns {status, device, user, public key,
// used}; status 'none', 'wrong_device', 'revoked', 'nokey' or 'ok'.
const scriptLookup = `
local t = redis.call('HMGET', KEYS[1], 'd', 'u', 'x')
if not t[1] then return {'none', '', '', '', ''} end
if t[1] ~= ARGV[1] then return {'wrong_device', t[1], t[2] or '', '', ''} end
local k = redis.call('HMGET', KEYS[2], 'u', 'pk', 'st')
if k[3] == 'revoked' then return {'revoked', t[1], t[2] or '', '', ''} end
if not k[2] then return {'nokey', t[1], t[2] or '', '', t[3] or ''} end
return {'ok', t[1], t[2] or '', k[2], t[3] or ''}
`

// KEYS: proof. ARGV: ttl ms. Returns 1 the first time, 0 for a replay.
const scriptProofOnce = `
if redis.call('EXISTS', KEYS[1]) == 1 then return 0 end
redis.call('HSET', KEYS[1], 'x', '1')
redis.call('PEXPIRE', KEYS[1], ARGV[1])
return 1
`

// KEYS: old refresh, device's token set. Marks it used (kept until it expires, to recognise a second use) and takes
// it out of the token set, which then holds only tokens that still work. Returns 1, or 0 when it was used already
// or is gone.
const scriptSpendRefresh = `
local x = redis.call('HGET', KEYS[1], 'x')
if x ~= '0' then return 0 end
redis.call('HSET', KEYS[1], 'x', '1')
redis.call('SREM', KEYS[2], KEYS[1])
return 1
`

// KEYS: device's token set, device key. ARGV: 'revoked' to mark the device revoked (else its tokens only end),
// ttl ms of the mark. Returns the number of tokens ended.
const scriptEndTokens = `
local ids = redis.call('SMEMBERS', KEYS[1])
for _, k in ipairs(ids) do redis.call('DEL', k) end
redis.call('DEL', KEYS[1])
if ARGV[1] == 'revoked' then
  redis.call('HSET', KEYS[2], 'st', 'revoked')
  redis.call('PEXPIRE', KEYS[2], ARGV[2])
end
return #ids
`

// KEYS: claim. ARGV: ttl ms (put) or ” (take). Take returns 1 and deletes it, or 0.
const scriptClaim = `
if ARGV[1] ~= '' then
  redis.call('HSET', KEYS[1], 'x', '1')
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
  return 1
end
return redis.call('DEL', KEYS[1])
`

func (m *Manager) eval(ctx context.Context, op, script string, keys []string, args ...interface{}) (interface{}, error) {
	res, err := m.conn.Eval(ctx, op, script, keys, args...)
	if err != nil {
		return nil, fmt.Errorf("device: %s failed: %w", op, err)
	}
	return res, nil
}

func (m *Manager) writeAudit(ctx context.Context, e auth_audit.Event) error {
	if e.Time.IsZero() {
		e.Time = m.now().UTC()
	}
	if err := m.audit.Write(context.WithoutCancel(ctx), e); err != nil {
		return fmt.Errorf("device: writing the %s audit record for user %s: %w", e.Kind, e.UserUUID, err)
	}
	return nil
}

// refuse audits a refusal, raises a warning when kind is set, and returns ErrRefused with the reason (and the
// audit error, when there is one).
func (m *Manager) refuse(ctx context.Context, audit auth_audit.Kind, kind, user, deviceID, clientAddress, reason, action string) error {
	d := map[string]string{"client_address": clientAddress}
	if deviceID != "" {
		d["device_id"] = deviceID
	}
	if kind != "" {
		d["rule"] = kind
	}
	aerr := m.writeAudit(ctx, auth_audit.Event{Kind: audit, UserUUID: user, Outcome: auth_audit.OutcomeFailed, Reason: reason, Detail: d})
	if kind != "" {
		m.warn(ctx, auth_audit.Warning{Kind: kind, UserUUID: user, DeviceID: deviceID, ClientAddress: clientAddress, Reason: reason, Action: action})
	}
	return errors.Join(fmt.Errorf("%w: %s", ErrRefused, reason), aerr)
}

func (m *Manager) warn(ctx context.Context, w auth_audit.Warning) {
	if m.alarm == nil {
		return
	}
	if w.Time.IsZero() {
		w.Time = m.now().UTC()
	}
	defer func() {
		if p := recover(); p != nil {
			m.Log.Errorf(fmt.Errorf("%v", p), "device: the Alarm panicked on a %s warning", w.Kind)
		}
	}()
	m.alarm.Warn(context.WithoutCancel(ctx), w)
}

// Challenge is an enrolment's one-time challenge. Value is base64url (no padding) of 32 random bytes: the app
// decodes it and signs EnrolmentMessage over those bytes.
type Challenge struct {
	Value     string
	ExpiresAt time.Time
}

// BeginEnrolment returns a one-time challenge for a user who is signed in on the app. Call it only for a caller
// the service has authenticated as that user.
func (m *Manager) BeginEnrolment(ctx context.Context, userUUID string) (Challenge, error) {
	u, err := canonicalUUID("user", userUUID)
	if err != nil {
		return Challenge{}, err
	}
	v, _, err := newSecret()
	if err != nil {
		return Challenge{}, err
	}
	if _, err := m.eval(ctx, "device enrolment challenge store", scriptChallengePut, []string{m.challengeKey(v)}, u, ms(m.cfg.ChallengeTTL)); err != nil {
		return Challenge{}, err
	}
	return Challenge{Value: v, ExpiresAt: m.now().Add(m.cfg.ChallengeTTL)}, nil
}

// EnrolRequest is what an install sends to enrol.
type EnrolRequest struct {
	// UserUUID is the user the service authenticated on the app; it must be the challenge's.
	UserUUID    string
	Challenge   string
	Platform    Platform
	Model       string
	OSVersion   string
	AppVersion  string
	InstalledAt time.Time
	// PublicKey is the device key's DER SubjectPublicKeyInfo (P-256).
	PublicKey []byte
	// Signature is the device key's ASN.1 ECDSA signature over EnrolmentMessage(challenge bytes, PublicKey).
	Signature []byte
	// AttestKeyID is the App Attest key id (iOS).
	AttestKeyID string
	// Attestation is the App Attest attestation object (iOS) or the Play Integrity token (Android); empty when
	// the install has none.
	Attestation []byte
	// ClientAddress goes to the audit record and the warnings.
	ClientAddress string
}

func checkText(field, v string, max int) error {
	if len(v) > max || strings.ContainsAny(v, "\x00\r\n") {
		return fmt.Errorf("device: %s is longer than %d bytes or holds a control character", field, max)
	}
	return nil
}

// Enrol stores a pending device after checking the challenge, the key's signature and the attestation.
func (m *Manager) Enrol(ctx context.Context, r EnrolRequest) (*Device, error) {
	u, err := canonicalUUID("user", r.UserUUID)
	if err != nil {
		return nil, err
	}
	if !validPlatform(r.Platform) {
		return nil, fmt.Errorf("device: platform %q is not ios or android", truncate(string(r.Platform), 20))
	}
	for _, f := range []struct {
		name, v string
		max     int
	}{{"Model", r.Model, 128}, {"OSVersion", r.OSVersion, 64}, {"AppVersion", r.AppVersion, 64}, {"AttestKeyID", r.AttestKeyID, 128}} {
		if err := checkText(f.name, f.v, f.max); err != nil {
			return nil, err
		}
	}
	fail := func(kind, reason string) (*Device, error) {
		return nil, m.refuse(ctx, auth_audit.DeviceEnrolFailed, kind, u, "", r.ClientAddress, "enrolment refused: "+reason, "refused")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(r.Challenge)
	if err != nil || len(raw) != 32 {
		return fail("", "the challenge is malformed")
	}
	res, err := m.eval(ctx, "device enrolment challenge take", scriptChallengeTake, []string{m.challengeKey(r.Challenge)})
	if err != nil {
		return nil, err
	}
	if owner, _ := res.(string); owner != u {
		return fail("", "the challenge is unknown, expired, used or another user's")
	}
	pub, err := parsePublicKey(r.PublicKey)
	if err != nil {
		return fail("", err.Error())
	}
	if !verifySignature(pub, EnrolmentMessage(raw, r.PublicKey), r.Signature) {
		return fail(WarnEnrolSignature, "the signature over the challenge does not verify with the device key")
	}
	d := Device{ID: uuid.NewString(), UserUUID: u, Platform: r.Platform, Model: r.Model, OSVersion: r.OSVersion, AppVersion: r.AppVersion,
		InstalledAt: r.InstalledAt.UTC(), EnrolledAt: m.now().UTC(), PublicKey: r.PublicKey, KeyID: keyID(r.PublicKey), Status: Pending}
	if len(r.Attestation) > 0 {
		att := m.cfg.Attesters[r.Platform]
		if att == nil {
			return fail("", fmt.Sprintf("an attestation came for %s, which has no Attester configured", r.Platform))
		}
		ar, err := att.Verify(ctx, AttestationInput{Platform: r.Platform, Challenge: AttestationChallenge(raw, r.PublicKey), KeyID: r.AttestKeyID, Object: r.Attestation})
		if err != nil {
			return fail(WarnAttestationCheck, err.Error())
		}
		d.AttestationFormat, d.AttestationDetail = ar.Format, ar.Detail
	} else if m.cfg.RequireAttestation[r.Platform] {
		return fail(WarnAttestationCheck, fmt.Sprintf("%s installs must send an attestation, and this one sent none", r.Platform))
	}
	if err := m.reg.Add(ctx, d, m.cfg.MaxDevicesPerUser); err != nil {
		if errors.Is(err, ErrDuplicate) || errors.Is(err, ErrTooMany) {
			return nil, errors.Join(err, m.writeAudit(ctx, auth_audit.Event{Kind: auth_audit.DeviceEnrolFailed, UserUUID: u, Outcome: auth_audit.OutcomeFailed,
				Reason: err.Error(), Detail: map[string]string{"client_address": r.ClientAddress, "key_id": d.KeyID}}))
		}
		return nil, fmt.Errorf("device: storing the enrolled device of user %s: %w", u, err)
	}
	detail := map[string]string{"device_id": d.ID, "platform": string(d.Platform), "model": d.Model, "os_version": d.OSVersion, "app_version": d.AppVersion,
		"key_id": d.KeyID, "attestation": d.AttestationFormat, "client_address": r.ClientAddress}
	for k, v := range d.AttestationDetail {
		detail["attestation_"+k] = v
	}
	if err := m.writeAudit(ctx, auth_audit.Event{Kind: auth_audit.DeviceEnrolled, UserUUID: u, Outcome: auth_audit.OutcomeOK, Detail: detail}); err != nil {
		// No device without its audit record: revoke what was stored.
		if rerr := m.reg.SetRevoked(context.WithoutCancel(ctx), u, d.ID, "", "enrolment audit failed", m.now().UTC()); rerr != nil {
			return nil, errors.Join(err, fmt.Errorf("device: revoking the unaudited device %s: %w", d.ID, rerr))
		}
		return nil, err
	}
	return &d, nil
}

// device reads a device and refuses (and reports) a revoked one.
func (m *Manager) device(ctx context.Context, deviceID, clientAddress, during string) (*Device, error) {
	id, err := canonicalUUID("device id", deviceID)
	if err != nil {
		return nil, ErrNotFound
	}
	d, err := m.reg.ByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if d.Status == Revoked {
		return nil, errors.Join(ErrRevoked, m.refuse(ctx, auth_audit.DeviceTokenRefused, WarnRevokedUsed, d.UserUUID, d.ID, clientAddress,
			"a revoked device tried to "+during, "refused"))
	}
	return d, nil
}

// StartVerification begins a verification step of a pending or active device by a Verifier's method.
func (m *Manager) StartVerification(ctx context.Context, deviceID, method, clientAddress string) (Prompt, error) {
	v := m.verifiers[method]
	if v == nil {
		return Prompt{}, fmt.Errorf("device: no Verifier for method %q", truncate(method, 40))
	}
	d, err := m.device(ctx, deviceID, clientAddress, "start a verification")
	if err != nil {
		return Prompt{}, err
	}
	p, err := v.Start(ctx, *d)
	if errors.Is(err, ErrAttemptsExhausted) {
		// Reported when the attempts ran out; a later Start while locked out is audited only.
		return Prompt{}, errors.Join(m.refuse(ctx, auth_audit.DeviceVerifyFailed, "", d.UserUUID, d.ID, clientAddress,
			fmt.Sprintf("verification by %s not started: %v", method, err), "refused"), err)
	}
	return p, err
}

// TokenPair is a device's access and refresh token. Hand both to the app; Valkey keeps their hashes only.
type TokenPair struct {
	DeviceID         string
	AccessToken      string
	AccessExpiresAt  time.Time
	RefreshToken     string
	RefreshExpiresAt time.Time
}

// Verify checks an answer to a verification step. A right answer makes the device active (or re-verifies an active
// one whose tokens ended) and returns its first tokens.
func (m *Manager) Verify(ctx context.Context, deviceID, method, answer, clientAddress string) (*TokenPair, error) {
	v := m.verifiers[method]
	if v == nil {
		return nil, fmt.Errorf("device: no Verifier for method %q", truncate(method, 40))
	}
	d, err := m.device(ctx, deviceID, clientAddress, "verify")
	if err != nil {
		return nil, err
	}
	if cerr := v.Check(ctx, *d, answer); cerr != nil {
		kind := ""
		if errors.Is(cerr, ErrAttemptsExhausted) {
			kind = WarnVerifyExhausted
		}
		return nil, errors.Join(m.refuse(ctx, auth_audit.DeviceVerifyFailed, kind, d.UserUUID, d.ID, clientAddress,
			fmt.Sprintf("verification by %s refused: %v", method, cerr), "refused"), cerr)
	}
	if err := m.reg.SetVerified(ctx, d.UserUUID, d.ID, method, "", m.now().UTC()); err != nil {
		return nil, fmt.Errorf("device: recording the verification of device %s: %w", d.ID, err)
	}
	if err := m.writeAudit(ctx, auth_audit.Event{Kind: auth_audit.DeviceVerified, UserUUID: d.UserUUID, Outcome: auth_audit.OutcomeOK,
		Detail: map[string]string{"device_id": d.ID, "method": method, "client_address": clientAddress}}); err != nil {
		return nil, err
	}
	return m.issue(ctx, d, clientAddress, "verification")
}

// Approve verifies a pending or active device by a method the service decided itself (an administrator, another
// enrolled device of the user, a QR code shown in a signed-in web session). actorUUID is who approved. The device
// then has Config.ClaimTTL to Claim its first tokens.
func (m *Manager) Approve(ctx context.Context, actorUUID, deviceID, method, clientAddress string) error {
	actor, err := canonicalUUID("actor", actorUUID)
	if err != nil {
		return err
	}
	if !methodPattern.MatchString(method) {
		return fmt.Errorf("device: method %q must be 1 to 32 lower-case letters, digits, _ or -", truncate(method, 40))
	}
	d, err := m.device(ctx, deviceID, clientAddress, "be approved")
	if err != nil {
		return err
	}
	if err := m.reg.SetVerified(ctx, d.UserUUID, d.ID, method, actor, m.now().UTC()); err != nil {
		return fmt.Errorf("device: recording the approval of device %s: %w", d.ID, err)
	}
	if _, err := m.eval(ctx, "device claim store", scriptClaim, []string{m.claimKey(d.ID)}, ms(m.cfg.ClaimTTL)); err != nil {
		return err
	}
	return m.writeAudit(ctx, auth_audit.Event{Kind: auth_audit.DeviceVerified, UserUUID: d.UserUUID, ActorUUID: actor, Outcome: auth_audit.OutcomeOK,
		Detail: map[string]string{"device_id": d.ID, "method": method, "client_address": clientAddress}})
}

// Claim gives an approved device its first tokens, once, against a proof over ProofMessage("CLAIM", device id,
// time, "", "").
func (m *Manager) Claim(ctx context.Context, deviceID string, proof Proof, clientAddress string) (*TokenPair, error) {
	d, err := m.device(ctx, deviceID, clientAddress, "claim tokens")
	if err != nil {
		return nil, err
	}
	if d.Status != Active {
		return nil, ErrNotActive
	}
	if err := m.checkProof(ctx, d, ProofMessage("CLAIM", d.ID, proof.UnixMillis, "", ""), proof, clientAddress, "claim"); err != nil {
		return nil, err
	}
	res, err := m.eval(ctx, "device claim take", scriptClaim, []string{m.claimKey(d.ID)}, "")
	if err != nil {
		return nil, err
	}
	if res != int64(1) {
		return nil, m.refuse(ctx, auth_audit.DeviceTokenRefused, "", d.UserUUID, d.ID, clientAddress, "claim refused: the device has no approval waiting, or it expired or was used", "refused")
	}
	return m.issue(ctx, d, clientAddress, "claim")
}

// checkProof checks a proof's time and signature, reporting a bad signature.
func (m *Manager) checkProof(ctx context.Context, d *Device, msg []byte, proof Proof, clientAddress, during string) error {
	skew := m.now().Sub(time.UnixMilli(proof.UnixMillis))
	if skew > m.cfg.ProofSkew || skew < -m.cfg.ProofSkew {
		return m.refuse(ctx, auth_audit.DeviceTokenRefused, "", d.UserUUID, d.ID, clientAddress,
			fmt.Sprintf("%s refused: the proof's time is %s from the server's, more than %s", during, skew.Round(time.Millisecond), m.cfg.ProofSkew), "refused")
	}
	pub, err := parsePublicKey(d.PublicKey)
	if err != nil {
		return fmt.Errorf("device: the stored key of device %s does not parse: %w", d.ID, err)
	}
	if !verifySignature(pub, msg, proof.Signature) {
		return m.refuse(ctx, auth_audit.DeviceTokenRefused, WarnProofInvalid, d.UserUUID, d.ID, clientAddress,
			during+" refused: the proof does not verify with the device key (a token used from another device, or a forged proof)", "refused")
	}
	return nil
}

// issue makes a token pair for an active device.
func (m *Manager) issue(ctx context.Context, d *Device, clientAddress, why string) (*TokenPair, error) {
	access, _, err := newSecret()
	if err != nil {
		return nil, err
	}
	refresh, _, err := newSecret()
	if err != nil {
		return nil, err
	}
	now := m.now()
	res, err := m.eval(ctx, "device token issue", scriptIssue, []string{m.accessKey(access), m.refreshKey(refresh), m.tokensKey(d.ID), m.deviceKey(d.ID)},
		d.ID, d.UserUUID, ms(m.cfg.AccessTTL), ms(m.cfg.RefreshTTL), base64.StdEncoding.EncodeToString(d.PublicKey))
	if err != nil {
		return nil, err
	}
	if res != int64(1) {
		// Revoked between the registry read and here: Revoke already ended the device's tokens in Valkey.
		return nil, errors.Join(ErrRevoked, m.refuse(ctx, auth_audit.DeviceTokenRefused, "", d.UserUUID, d.ID, clientAddress,
			why+" refused: the device was revoked while its tokens were being issued; no tokens were issued", "refused"))
	}
	if err := m.reg.Touch(ctx, d.ID, now.UTC()); err != nil {
		m.Log.Errorf(err, "device: recording the last use of device %s", d.ID)
	}
	if err := m.writeAudit(ctx, auth_audit.Event{Kind: auth_audit.DeviceTokenIssued, UserUUID: d.UserUUID, Outcome: auth_audit.OutcomeOK,
		Detail: map[string]string{"device_id": d.ID, "reason": why, "client_address": clientAddress}}); err != nil {
		// No tokens without their audit record.
		if _, eerr := m.eval(context.WithoutCancel(ctx), "device token end", scriptEndTokens, []string{m.tokensKey(d.ID), m.deviceKey(d.ID)}, "", ""); eerr != nil {
			return nil, errors.Join(err, eerr)
		}
		return nil, err
	}
	return &TokenPair{DeviceID: d.ID, AccessToken: access, AccessExpiresAt: now.Add(m.cfg.AccessTTL), RefreshToken: refresh, RefreshExpiresAt: now.Add(m.cfg.RefreshTTL)}, nil
}

// lookup finds a token of the claimed device and the device's key. It refuses and reports a token of another
// device and a revoked device; an unknown or expired token is ErrTokenInvalid.
func (m *Manager) lookup(ctx context.Context, tokenKey, deviceID, clientAddress, during string) (*Device, bool, error) {
	id, err := canonicalUUID("device id", deviceID)
	if err != nil {
		return nil, false, ErrTokenInvalid
	}
	res, err := m.eval(ctx, "device "+during+" lookup", scriptLookup, []string{tokenKey, m.deviceKey(id)}, id)
	if err != nil {
		return nil, false, err
	}
	v, _ := res.([]interface{})
	if len(v) != 5 {
		return nil, false, fmt.Errorf("device %s lookup: unexpected reply from Valkey (%T, %d items)", during, res, len(v))
	}
	st, _ := v[0].(string)
	owner, _ := v[1].(string)
	user, _ := v[2].(string)
	used, _ := v[4].(string)
	switch st {
	case "none":
		return nil, false, ErrTokenInvalid
	case "wrong_device":
		return nil, false, m.refuse(ctx, auth_audit.DeviceTokenRefused, WarnWrongDevice, user, owner, clientAddress,
			fmt.Sprintf("%s refused: a token of device %s came as device %s", during, owner, id), "refused")
	case "revoked":
		return nil, false, errors.Join(ErrRevoked, m.refuse(ctx, auth_audit.DeviceTokenRefused, WarnRevokedUsed, user, id, clientAddress,
			during+" refused: the device is revoked", "refused"))
	case "nokey":
		d, err := m.device(ctx, id, clientAddress, during)
		if err != nil {
			return nil, false, err
		}
		return d, used == "1", nil
	case "ok":
		pk, _ := v[3].(string)
		key, err := base64.StdEncoding.DecodeString(pk)
		if err != nil {
			return nil, false, fmt.Errorf("device: the cached key of device %s does not decode: %w", id, err)
		}
		return &Device{ID: id, UserUUID: user, PublicKey: key, Status: Active}, used == "1", nil
	}
	return nil, false, fmt.Errorf("device %s lookup: unexpected status %q from Valkey", during, truncate(st, 40))
}

// AuthRequest is an app's request with an access token.
type AuthRequest struct {
	DeviceID    string
	AccessToken string
	// Method and Path are the request's; BodySHA256 the hex SHA-256 of its body, or "" when the service does not
	// bind bodies (the app must then sign "" too).
	Method, Path, BodySHA256 string
	Proof                    Proof
	ClientAddress            string
}

// Principal is who an accepted request comes from.
type Principal struct {
	UserUUID string
	DeviceID string
}

// Authenticate accepts a request when its access token belongs to the claimed device, the device is not revoked,
// and the proof is fresh, unused and signed by the device key over ProofMessage(Method, Path, time, token,
// BodySHA256).
func (m *Manager) Authenticate(ctx context.Context, r AuthRequest) (*Principal, error) {
	if r.AccessToken == "" {
		return nil, ErrTokenInvalid
	}
	d, _, err := m.lookup(ctx, m.accessKey(r.AccessToken), r.DeviceID, r.ClientAddress, "request")
	if err != nil {
		return nil, err
	}
	if err := m.checkProof(ctx, d, ProofMessage(r.Method, r.Path, r.Proof.UnixMillis, r.AccessToken, r.BodySHA256), r.Proof, r.ClientAddress, "request"); err != nil {
		return nil, err
	}
	pk, ok := m.proofKey(d.ID, r.Proof.Signature)
	if !ok {
		// checkProof verified it, so this cannot happen; refuse rather than record nothing.
		return nil, m.refuse(ctx, auth_audit.DeviceTokenRefused, WarnProofInvalid, d.UserUUID, d.ID, r.ClientAddress, "request refused: the proof's signature is not ASN.1 (r, s)", "refused")
	}
	res, err := m.eval(ctx, "device proof record", scriptProofOnce, []string{pk}, ms(2*m.cfg.ProofSkew))
	if err != nil {
		return nil, err
	}
	if res != int64(1) {
		return nil, m.refuse(ctx, auth_audit.DeviceTokenRefused, WarnProofReplayed, d.UserUUID, d.ID, r.ClientAddress, "request refused: the same proof came twice", "refused")
	}
	return &Principal{UserUUID: d.UserUUID, DeviceID: d.ID}, nil
}

// Refresh gives a device a new token pair for its refresh token and a proof over ProofMessage("REFRESH", device
// id, time, refresh token, ""). A refresh token works once: a second use ends every token of the device, which
// must then be verified again, and is reported.
func (m *Manager) Refresh(ctx context.Context, deviceID, refreshToken string, proof Proof, clientAddress string) (*TokenPair, error) {
	if refreshToken == "" {
		return nil, ErrTokenInvalid
	}
	key := m.refreshKey(refreshToken)
	d, used, err := m.lookup(ctx, key, deviceID, clientAddress, "refresh")
	if err != nil {
		return nil, err
	}
	if err := m.checkProof(ctx, d, ProofMessage("REFRESH", d.ID, proof.UnixMillis, refreshToken, ""), proof, clientAddress, "refresh"); err != nil {
		return nil, err
	}
	if !used {
		res, err := m.eval(ctx, "device refresh spend", scriptSpendRefresh, []string{key, m.tokensKey(d.ID)})
		if err != nil {
			return nil, err
		}
		used = res != int64(1)
	}
	if used {
		n, eerr := m.endTokens(ctx, d.ID, false)
		action := fmt.Sprintf("every token of the device ended (%d)", n)
		if eerr != nil {
			action = "ending the device's tokens failed: " + eerr.Error()
		}
		return nil, errors.Join(m.refuse(ctx, auth_audit.DeviceTokenRefused, WarnRefreshReused, d.UserUUID, d.ID, clientAddress,
			"refresh refused: the refresh token was used before (copied, or a retry after a lost answer)", action), eerr)
	}
	// A refresh reads the registry, so a device revoked while Valkey could not end its tokens gets no new ones.
	full, err := m.device(ctx, d.ID, clientAddress, "refresh")
	if err != nil {
		return nil, err
	}
	if full.Status != Active {
		return nil, ErrNotActive
	}
	return m.issue(ctx, full, clientAddress, "refresh")
}

func (m *Manager) endTokens(ctx context.Context, deviceID string, revoked bool) (int, error) {
	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.cfg.OperationTimeout)
	defer cancel()
	mark := ""
	if revoked {
		mark = "revoked"
	}
	res, err := m.eval(octx, "device token end", scriptEndTokens, []string{m.tokensKey(deviceID), m.deviceKey(deviceID)}, mark, ms(m.cfg.RefreshTTL))
	if err != nil {
		return 0, err
	}
	n, _ := res.(int64)
	return int(n), nil
}

// List returns a user's devices, oldest first, revoked ones included.
func (m *Manager) List(ctx context.Context, userUUID string) ([]Device, error) {
	u, err := canonicalUUID("user", userUUID)
	if err != nil {
		return nil, err
	}
	return m.reg.ByUser(ctx, u)
}

// Revoke ends a device of a user: its tokens end at once and every later use is refused and reported. actorUUID
// is who revoked it (the user, or an administrator). It runs even when ctx has ended, within
// Config.OperationTimeout. ErrNotFound when the user holds no such device.
func (m *Manager) Revoke(ctx context.Context, actorUUID, userUUID, deviceID, reason string) error {
	actor, err := canonicalUUID("actor", actorUUID)
	if err != nil {
		return err
	}
	u, err := canonicalUUID("user", userUUID)
	if err != nil {
		return err
	}
	id, err := canonicalUUID("device id", deviceID)
	if err != nil {
		return ErrNotFound
	}
	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.cfg.OperationTimeout)
	defer cancel()
	if err := m.reg.SetRevoked(octx, u, id, actor, truncate(reason, 256), m.now().UTC()); err != nil {
		if errors.Is(err, ErrNotFound) {
			return err
		}
		return fmt.Errorf("device: revoking device %s of user %s: %w", id, u, err)
	}
	n, eerr := m.endTokens(octx, id, true)
	detail := map[string]string{"device_id": id, "reason": reason, "tokens_ended": strconv.Itoa(n)}
	outcome := auth_audit.OutcomeOK
	if eerr != nil {
		// The registry says revoked, so no refresh succeeds (Refresh reads it); an access token left in Valkey
		// still works until it expires (Config.AccessTTL) unless Revoke is retried.
		outcome = auth_audit.OutcomeFailed
		detail["token_end_error"] = eerr.Error()
	}
	aerr := m.writeAudit(octx, auth_audit.Event{Kind: auth_audit.DeviceRevoked, UserUUID: u, ActorUUID: actor, Outcome: outcome, Detail: detail})
	if eerr != nil {
		return errors.Join(fmt.Errorf("device: device %s is revoked, but ending its tokens in Valkey failed (retry Revoke): %w", id, eerr), aerr)
	}
	return aerr
}
