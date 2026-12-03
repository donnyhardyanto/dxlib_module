package device

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"time"
)

// Verifier is a way to prove that an enrolled install belongs to its user. The manager calls Start when the app
// asks for the step and Check with the user's answer; a nil error from Check verifies the device.
//
// Methods that need no answer from the device itself (an administrator's approval, an approval from another
// enrolled device of the user, a QR code shown in a signed-in web session) are decided by the service, which then
// calls Manager.Approve with the method's name.
type Verifier interface {
	// Method names the method in the device record and the audit ("one_time_code"): lower-case letters, digits,
	// _ and -.
	Method() string
	// Start begins the step for a device (sends a code). The Prompt goes to the app.
	Start(ctx context.Context, d Device) (Prompt, error)
	// Check decides an answer: nil verifies the device. ErrAttemptsExhausted ends the step, and is reported.
	Check(ctx context.Context, d Device, answer string) error
}

// Prompt is what the app shows the user for a verification step.
type Prompt struct {
	// Message is for the user ("We sent a code to a***@example.com").
	Message string
	// ExpiresAt is when the step runs out; zero when it does not.
	ExpiresAt time.Time
}

// ErrAttemptsExhausted: the step was answered wrongly too often and has ended. For OneTimeCode the device is then
// locked out: no new code is sent until its TTL has passed since the last wrong answer.
var ErrAttemptsExhausted = errors.New("device: the verification was answered wrongly too often; no new code is sent until the lock-out ends (the code TTL after the last wrong answer)")

// CodeSender delivers a one-time code to the user through the service's own channel (an email to the address on
// the account, a message to an enrolled device). It returns the Prompt message for the app, never the code.
type CodeSender func(ctx context.Context, d Device, code string) (message string, err error)

// OneTimeCode verifies a device with a numeric code sent through Send. Only a SHA-256 of the code and the device
// id is kept, in Valkey, under KeyPrefix (give it one apart from the manager's, such as Config.KeyPrefix + "otp:").
type OneTimeCode struct {
	Conn      Connection
	KeyPrefix string
	Send      CodeSender
	// Digits is the code's length. Default 6.
	Digits int
	// TTL is the code's life. Default 10 minutes.
	TTL time.Duration
	// MaxAttempts is how many wrong answers a device may give before it is locked out: the step ends, and Start
	// sends no new code until TTL has passed since the last wrong answer. The count is per device and survives a
	// new Start (a new code does not buy new guesses); a right answer clears it. Default 5.
	MaxAttempts int
}

// OneTimeCodeMethod is OneTimeCode's method name.
const OneTimeCodeMethod = "one_time_code"

// Method returns "one_time_code".
func (o *OneTimeCode) Method() string { return OneTimeCodeMethod }

func (o *OneTimeCode) settings() (digits int, ttl time.Duration, max int, err error) {
	digits, ttl, max = o.Digits, o.TTL, o.MaxAttempts
	if digits == 0 {
		digits = 6
	}
	if ttl == 0 {
		ttl = 10 * time.Minute
	}
	if max == 0 {
		max = 5
	}
	if o.Conn == nil || o.Send == nil || !keyPrefixPattern.MatchString(o.KeyPrefix) {
		return 0, 0, 0, errors.New("device: OneTimeCode needs Conn, Send and a KeyPrefix of 1 to 64 letters, digits or : _ . -")
	}
	if digits < 6 || digits > 10 || max < 1 || max > 20 || ttl < time.Second {
		return 0, 0, 0, fmt.Errorf("device: OneTimeCode Digits %d (6 to 10), MaxAttempts %d (1 to 20) or TTL %s (1s or more) out of range", digits, max, ttl)
	}
	return digits, ttl, max, nil
}

func (o *OneTimeCode) key(deviceID string) string        { return o.KeyPrefix + "o:" + deviceID }
func (o *OneTimeCode) failureKey(deviceID string) string { return o.KeyPrefix + "f:" + deviceID }

// KEYS: code, the device's wrong-answer count. ARGV: hash, ttl ms, max attempts. A new Start replaces the code but
// not the count. Returns {1}, or {0, ms left} while the device is locked out (no code stored).
const scriptCodePut = `
local n = tonumber(redis.call('HGET', KEYS[2], 'n')) or 0
if n >= tonumber(ARGV[3]) then return {0, redis.call('PTTL', KEYS[2])} end
redis.call('DEL', KEYS[1])
redis.call('HSET', KEYS[1], 'h', ARGV[1])
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return {1}
`

// KEYS: code, the device's wrong-answer count. ARGV: hash, max attempts, ttl ms. Returns 1 (right: code and count
// deleted), 0 (wrong), -1 (no code: none was sent, it expired, or the attempts ran out and it was deleted), -2
// (wrong and the attempts ran out: code deleted). Each wrong answer keeps the count for ttl from then. While locked
// out no code exists (Start stores none), so a later answer is -1, reported once only, when the limit was reached.
const scriptCodeCheck = `
local h = redis.call('HGET', KEYS[1], 'h')
if not h then return -1 end
local max = tonumber(ARGV[2])
local n = tonumber(redis.call('HGET', KEYS[2], 'n')) or 0
if n >= max then redis.call('DEL', KEYS[1]); return -2 end
if h == ARGV[1] then redis.call('DEL', KEYS[1], KEYS[2]); return 1 end
n = n + 1
redis.call('HSET', KEYS[2], 'n', tostring(n))
redis.call('PEXPIRE', KEYS[2], ARGV[3])
if n >= max then redis.call('DEL', KEYS[1]); return -2 end
return 0
`

// Start makes a code, keeps its hash and sends it. While the device is locked out it sends nothing and returns an
// error wrapping ErrAttemptsExhausted that says when a code can be sent again.
func (o *OneTimeCode) Start(ctx context.Context, d Device) (Prompt, error) {
	digits, ttl, max, err := o.settings()
	if err != nil {
		return Prompt{}, err
	}
	n, err := rand.Int(rand.Reader, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil))
	if err != nil {
		return Prompt{}, fmt.Errorf("device: making a one-time code: %w", err)
	}
	code := fmt.Sprintf("%0*d", digits, n)
	res, err := o.Conn.Eval(ctx, "device code store", scriptCodePut, []string{o.key(d.ID), o.failureKey(d.ID)},
		hashText(d.ID+":"+code), strconv.FormatInt(ttl.Milliseconds(), 10), strconv.Itoa(max))
	if err != nil {
		return Prompt{}, fmt.Errorf("device: storing the one-time code of device %s: %w", d.ID, err)
	}
	v, _ := res.([]interface{})
	if len(v) == 0 {
		return Prompt{}, fmt.Errorf("device code store: unexpected reply from Valkey (%T)", res)
	}
	if v[0] != int64(1) {
		left := time.Duration(0)
		if len(v) > 1 {
			if msLeft, ok := v[1].(int64); ok && msLeft > 0 {
				left = time.Duration(msLeft) * time.Millisecond
			}
		}
		return Prompt{}, fmt.Errorf("%w: device %s gave %d wrong answers; no code was sent, and one can be sent again in %s",
			ErrAttemptsExhausted, d.ID, max, left.Round(time.Second))
	}
	msg, err := o.Send(ctx, d, code)
	if err != nil {
		return Prompt{}, fmt.Errorf("device: sending the one-time code of device %s: %w", d.ID, err)
	}
	return Prompt{Message: msg, ExpiresAt: time.Now().Add(ttl)}, nil
}

// Check compares the answer with the code's hash.
func (o *OneTimeCode) Check(ctx context.Context, d Device, answer string) error {
	_, ttl, max, err := o.settings()
	if err != nil {
		return err
	}
	if len(answer) > 32 {
		answer = answer[:32]
	}
	res, err := o.Conn.Eval(ctx, "device code check", scriptCodeCheck, []string{o.key(d.ID), o.failureKey(d.ID)},
		hashText(d.ID+":"+answer), strconv.Itoa(max), strconv.FormatInt(ttl.Milliseconds(), 10))
	if err != nil {
		return fmt.Errorf("device: checking the one-time code of device %s: %w", d.ID, err)
	}
	switch res {
	case int64(1):
		return nil
	case int64(0):
		return errors.New("the code is wrong")
	case int64(-1):
		return errors.New("there is no code for this device: none was sent, it expired, or the attempts ran out; start the step again (refused while the device is locked out, until the code TTL after its last wrong answer has passed)")
	case int64(-2):
		return ErrAttemptsExhausted
	}
	return fmt.Errorf("device code check: unexpected reply from Valkey (%v)", res)
}
