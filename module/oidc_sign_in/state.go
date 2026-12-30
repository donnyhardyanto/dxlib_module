package oidc_sign_in

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Connection runs the state commands on Valkey. credentials.RedisConnection implements it: a dxlib redis connection
// made with credentials from the credential provider, reconnecting when they rotate. A nil reply is (nil, nil); op
// names the operation in errors.
type Connection interface {
	Eval(ctx context.Context, op, script string, keys []string, args ...interface{}) (interface{}, error)
}

// stateRecord is what Valkey keeps between Begin and Finish.
type stateRecord struct {
	Provider   string `json:"p"`
	Issuer     string `json:"i"`
	Nonce      string `json:"n"`
	Verifier   string `json:"v"`
	ReturnPath string `json:"r"`
	// Browser is the hex SHA-256 of the cookie's value.
	Browser string `json:"b"`
}

// stateStore keeps the record. The Valkey one is the only one a service gets; tests swap in one in memory.
type stateStore interface {
	put(ctx context.Context, state string, value []byte, ttl time.Duration) error
	// take returns the value and deletes it in one step; (nil, nil) when it is missing or expired.
	take(ctx context.Context, state string) ([]byte, error)
}

// KEYS: state. ARGV: value, ttl ms. SET NX: a state is 256 random bits, so a collision means a bug.
const scriptPut = `
if redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2], 'NX') then return 1 end
return redis.error_reply('OIDC_STATE_COLLISION')
`

// KEYS: state. Returns the value and deletes it, or nil.
const scriptTake = `
local v = redis.call('GET', KEYS[1])
if v then redis.call('DEL', KEYS[1]) end
return v
`

type valkeyStates struct {
	conn   Connection
	prefix string
}

// key is the prefix and the SHA-256 of the state: the state the browser holds is never a key name.
func (v valkeyStates) key(state string) string { return v.prefix + "s:" + hashHex(state) }

func (v valkeyStates) put(ctx context.Context, state string, value []byte, ttl time.Duration) error {
	_, err := v.conn.Eval(ctx, "oidc state store", scriptPut, []string{v.key(state)}, string(value), strconv.FormatInt(ttl.Milliseconds(), 10))
	return err
}

func (v valkeyStates) take(ctx context.Context, state string) ([]byte, error) {
	res, err := v.conn.Eval(ctx, "oidc state take", scriptTake, []string{v.key(state)})
	if err != nil || res == nil {
		return nil, err
	}
	s, ok := res.(string)
	if !ok {
		return nil, fmt.Errorf("oidc state take: unexpected reply from Valkey (%T)", res)
	}
	return []byte(s), nil
}

func hashHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

const randomBytes = 32

// newRandom returns 256 random bits as base64url: 43 characters, which is also a valid PKCE verifier.
func newRandom() (string, error) {
	b := make([]byte, randomBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("oidc_sign_in: reading %d random bytes: %w", randomBytes, err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// checkRandom refuses anything but a value in the form of newRandom before it is used.
func checkRandom(s string) error {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(raw) != randomBytes {
		return errors.New("it is malformed")
	}
	return nil
}
