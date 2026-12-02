// Package device enrols the installs of a native app (iOS, Android) as devices of a user, and gives each enrolled
// device its own tokens, bound to a key the device keeps in its Secure Enclave or Android Keystore.
//
// The flow:
//
//  1. Enrolment. The signed-in app calls BeginEnrolment for the user and gets a one-time challenge (five minutes,
//     in Valkey). The install makes a P-256 key pair in the Secure Enclave or the Android Keystore and sends, with
//     Enrol: its platform, model, OS version, app version and install date, its public key, a signature by that key
//     over EnrolmentMessage(challenge, public key), and (where the platform allows) an attestation of the app and
//     device: an App Attest attestation object on iOS, a Play Integrity token on Android, each made over
//     AttestationChallenge(challenge, public key) so it vouches for this key, not only for the app. The device
//     is stored as pending.
//  2. Verification. A second step proves the install belongs to the user, by a pluggable method: a Verifier
//     (OneTimeCode sends a code through the service's own channel, such as email) through StartVerification and
//     Verify, or a decision the service takes itself (an administrator, an enrolled device of the user, a QR code
//     shown in a signed-in web session) through Approve and then Claim. The device becomes active.
//  3. Tokens. Verify and Claim give the device a short-lived access token and a refresh token. Every use of either
//     carries a proof: a signature by the device key over ProofMessage (method, path, time, token, body hash), so a
//     token copied to another device is refused and reported. Refresh rotates both; a refresh token used twice ends
//     every token of the device and is reported.
//  4. Revocation. The user or an administrator lists the user's devices and revokes one (Revoke); a revoked
//     device's tokens end at once, and any later use is refused and reported.
//
// Every enrolment, verification, token issue, revocation and failure is written to an auth_audit.Sink; every
// refusal that a working app never causes is sent to an auth_audit.Alarm as well.
//
// The devices themselves are kept by a Registry: DBStore keeps them in a PostgreSQL table the service names,
// MemoryStore is for tests. Challenges, codes and tokens live in Valkey under Config.KeyPrefix, as hashes only.
package device

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Platform is the operating system of an install.
type Platform string

const (
	IOS     Platform = "ios"
	Android Platform = "android"
)

// Status is where a device is in its life.
type Status string

const (
	// Pending: enrolled, not verified yet. It gets no tokens.
	Pending Status = "pending"
	// Active: verified; it may hold tokens.
	Active Status = "active"
	// Revoked: ended by the user or an administrator. Every use is refused and reported.
	Revoked Status = "revoked"
)

// Device is one enrolled install of the app.
type Device struct {
	// ID names the device (a uuid). It is not secret.
	ID         string
	UserUUID   string
	Platform   Platform
	Model      string
	OSVersion  string
	AppVersion string
	// InstalledAt is the install date the app reports.
	InstalledAt time.Time
	EnrolledAt  time.Time
	// PublicKey is the device key, a P-256 public key as DER SubjectPublicKeyInfo.
	PublicKey []byte
	// KeyID is the hex SHA-256 of PublicKey. Two devices never share a key.
	KeyID string
	// AttestationFormat is "apple-appattest", "play-integrity" or "" when the install gave no attestation.
	AttestationFormat string
	// AttestationDetail holds what the attestation said (environment, verdicts), never a token.
	AttestationDetail map[string]string
	Status            Status
	// VerifiedMethod names how the install was shown to be the user's ("one_time_code", "admin_approval", ...).
	VerifiedMethod string
	VerifiedAt     time.Time
	// VerifiedBy is the user who approved it, when that was not the device's own user.
	VerifiedBy   string
	RevokedAt    time.Time
	RevokedBy    string
	RevokeReason string
	// LastSeenAt is the time of the last token issue.
	LastSeenAt time.Time
}

// Registry keeps the devices. Every method that names a user only touches that user's devices.
type Registry interface {
	// Add stores a new device. ErrDuplicate when its ID or KeyID is already stored; ErrTooMany when the user
	// already holds maxPerUser devices that are not revoked.
	Add(ctx context.Context, d Device, maxPerUser int) error
	// ByID returns a device, whoever holds it. ErrNotFound when there is none.
	ByID(ctx context.Context, id string) (*Device, error)
	// ByUser returns the user's devices, oldest first, revoked ones included.
	ByUser(ctx context.Context, userUUID string) ([]Device, error)
	// SetVerified makes a pending or active device of the user active, with the method, time and approver.
	// ErrNotFound when the user holds no such device; ErrRevoked when it is revoked.
	SetVerified(ctx context.Context, userUUID, id, method, by string, at time.Time) error
	// SetRevoked revokes a device of the user. ErrNotFound when the user holds no such device; a device already
	// revoked stays as it was and is not an error.
	SetRevoked(ctx context.Context, userUUID, id, by, reason string, at time.Time) error
	// Touch records the time of a token issue. ErrNotFound when there is no such device.
	Touch(ctx context.Context, id string, at time.Time) error
}

var (
	// ErrNotFound: no such device, or not the caller's, or no such challenge. Answer it as 404 or 401.
	ErrNotFound = errors.New("device: not found")
	// ErrDuplicate: a device with the same id or key is already enrolled.
	ErrDuplicate = errors.New("device: a device with this id or key is already enrolled")
	// ErrTooMany: the user already holds Config.MaxDevicesPerUser devices that are not revoked.
	ErrTooMany = errors.New("device: the user holds the most devices allowed; revoke one first")
	// ErrRevoked: the device is revoked. Every use is refused and reported.
	ErrRevoked = errors.New("device: the device is revoked")
	// ErrNotActive: the device is not verified yet.
	ErrNotActive = errors.New("device: the device is not verified yet")
	// ErrRefused: an enrolment, verification or token use was refused; the wrapped text says why. Answer it as
	// 401 or 403 with no detail.
	ErrRefused = errors.New("device: refused")
	// ErrTokenInvalid: the token is unknown or expired (a normal end; not reported).
	ErrTokenInvalid = errors.New("device: the token is unknown or expired")
)

// Warning kinds the device module raises (auth_audit.Warning.Kind).
const (
	WarnWrongDevice      = "device_token_wrong_device"   // a device's token came with another device's id
	WarnProofInvalid     = "device_proof_invalid"        // the proof's signature does not verify with the device key
	WarnProofReplayed    = "device_proof_replayed"       // the same proof came twice
	WarnRevokedUsed      = "device_revoked_used"         // a revoked device tried to enrol, verify, claim or use a token
	WarnRefreshReused    = "device_refresh_reused"       // a refresh token was used a second time
	WarnEnrolSignature   = "device_enrol_signature"      // the enrolment's signature does not verify with its key
	WarnAttestationCheck = "device_attestation_refused"  // the attestation did not pass its check
	WarnVerifyExhausted  = "device_verification_refused" // a verification ran out of attempts
)

// Config is set by the service.
type Config struct {
	// KeyPrefix starts every Valkey key, for example "myapp:device:". Letters, digits and : _ . - only. Give the
	// device module a prefix of its own, apart from the session store's.
	KeyPrefix string
	// ChallengeTTL is how long an enrolment challenge lives. Default 5 minutes.
	ChallengeTTL time.Duration
	// AccessTTL is an access token's life. Default 10 minutes.
	AccessTTL time.Duration
	// RefreshTTL is a refresh token's life; each refresh issues a new one. Default 30 days.
	RefreshTTL time.Duration
	// ProofSkew is how far a proof's time may be from the server's. Default 2 minutes.
	ProofSkew time.Duration
	// ClaimTTL is how long an approved device may take to claim its first tokens. Default 10 minutes.
	ClaimTTL time.Duration
	// MaxDevicesPerUser caps the devices of a user that are not revoked. Default 10.
	MaxDevicesPerUser int
	// Attesters checks the attestation of each platform. A platform without one accepts no attestation object.
	Attesters map[Platform]Attester
	// RequireAttestation refuses an enrolment of these platforms without an attestation that passed. A platform
	// not listed accepts an install without one (a simulator, an emulator, an old device), recorded as such.
	RequireAttestation map[Platform]bool
	// OperationTimeout bounds the revocation of a device's tokens, which runs even when the caller's request
	// context has ended. Default 5 seconds.
	OperationTimeout time.Duration
}

const (
	DefaultChallengeTTL      = 5 * time.Minute
	DefaultAccessTTL         = 10 * time.Minute
	DefaultRefreshTTL        = 30 * 24 * time.Hour
	DefaultProofSkew         = 2 * time.Minute
	DefaultClaimTTL          = 10 * time.Minute
	DefaultMaxDevicesPerUser = 10
	DefaultOperationTimeout  = 5 * time.Second
)

var (
	keyPrefixPattern = regexp.MustCompile(`^[A-Za-z0-9:_.\-]{1,64}$`)
	methodPattern    = regexp.MustCompile(`^[a-z0-9_\-]{1,32}$`)
)

func (c Config) withDefaults() (Config, error) {
	if !keyPrefixPattern.MatchString(c.KeyPrefix) {
		return c, fmt.Errorf("device: Config.KeyPrefix %q must be 1 to 64 letters, digits or : _ . -", truncate(c.KeyPrefix, 70))
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}
	def(&c.ChallengeTTL, DefaultChallengeTTL)
	def(&c.AccessTTL, DefaultAccessTTL)
	def(&c.RefreshTTL, DefaultRefreshTTL)
	def(&c.ProofSkew, DefaultProofSkew)
	def(&c.ClaimTTL, DefaultClaimTTL)
	def(&c.OperationTimeout, DefaultOperationTimeout)
	if c.MaxDevicesPerUser == 0 {
		c.MaxDevicesPerUser = DefaultMaxDevicesPerUser
	}
	for name, d := range map[string]time.Duration{"ChallengeTTL": c.ChallengeTTL, "AccessTTL": c.AccessTTL, "RefreshTTL": c.RefreshTTL,
		"ProofSkew": c.ProofSkew, "ClaimTTL": c.ClaimTTL, "OperationTimeout": c.OperationTimeout} {
		if d < time.Millisecond {
			return c, fmt.Errorf("device: Config.%s (%s) must be at least 1ms", name, d)
		}
	}
	if c.AccessTTL > c.RefreshTTL {
		return c, fmt.Errorf("device: Config.AccessTTL (%s) is longer than RefreshTTL (%s)", c.AccessTTL, c.RefreshTTL)
	}
	if c.MaxDevicesPerUser < 1 {
		return c, fmt.Errorf("device: Config.MaxDevicesPerUser %d must be at least 1", c.MaxDevicesPerUser)
	}
	for p, required := range c.RequireAttestation {
		if required && c.Attesters[p] == nil {
			return c, fmt.Errorf("device: Config.RequireAttestation names %s, but Config.Attesters has no Attester for it", p)
		}
	}
	return c, nil
}

func validPlatform(p Platform) bool { return p == IOS || p == Android }

// canonicalUUID parses a uuid and returns its canonical lower-case form.
func canonicalUUID(what, s string) (string, error) {
	t := strings.TrimSpace(s)
	u, err := uuid.Parse(t)
	if err != nil || u == uuid.Nil || len(t) != 36 {
		return "", fmt.Errorf("device: %s %q is not a uuid", what, truncate(s, 64))
	}
	return u.String(), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
