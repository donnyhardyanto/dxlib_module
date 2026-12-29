package self

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/configuration"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib/utils/crypto/datablock"
	"github.com/donnyhardyanto/dxlib/utils/crypto/x25519"
	"github.com/donnyhardyanto/dxlib/utils/lv"
	"github.com/donnyhardyanto/dxlib_module/v2/base"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
)

// preKeyClient is the client side of one pre-key.
type preKeyClient struct {
	index       string
	signingKey  ed25519.PrivateKey
	sharedKey1  []byte
	storedValue func() (string, bool)
}

// message is a new encrypted message of the client that holds the given elements.
func (c *preKeyClient) message(t *testing.T, elements ...string) string {
	t.Helper()
	var payload []*lv.LV
	for _, element := range elements {
		e, err := lv.NewLV([]byte(element))
		if err != nil {
			t.Fatal(err)
		}
		payload = append(payload, e)
	}
	message, err := datablock.PackLVPayload(c.index, c.signingKey, c.sharedKey1, payload...)
	if err != nil {
		t.Fatal(err)
	}
	return message
}

// newPreKeyStore points the module at an empty pre-key store.
func newPreKeyStore(t *testing.T) *memoryStore {
	t.Helper()
	setSystemConfiguration(t, utils.JSON{"sessions": utils.JSON{
		"prekey_ttl_in_seconds": 300, "prekey_ttl_captcha_in_seconds": 300, "session_ttl_in_seconds": 300}})
	store := &memoryStore{values: map[string]string{}, failing: map[string]error{}}
	um := &user_management.ModuleUserManagement
	saved := um.PreKeyRedis
	t.Cleanup(func() { um.PreKeyRedis = saved })
	um.PreKeyRedis = &redis.DXRedis{NameId: "prekey", Connection: store, Connected: true}
	return store
}

// newPreKeyClient gets a pre-key from SelfPrelogin, or from SelfPreloginCaptcha, as a client does.
func newPreKeyClient(t *testing.T, store *memoryStore, captcha bool) *preKeyClient {
	t.Helper()
	a0Public, a0Private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	a1Public, a1Private, err := x25519.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	a2Public, _, err := x25519.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	aepr, rec := signInRequest(map[string]string{
		"a0": hex.EncodeToString(a0Public), "a1": hex.EncodeToString(a1Public), "a2": hex.EncodeToString(a2Public)})
	s := &DxmSelf{}
	if captcha {
		err = s.SelfPreloginCaptcha(aepr)
	} else {
		err = s.SelfPrelogin(aepr)
	}
	if err != nil || rec.Code != http.StatusOK {
		t.Fatalf("pre-login: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
	}
	answerText := rec.Body.Bytes()
	if captcha {
		answerText = []byte(rec.Header().Get("X-Var"))
	}
	var answer struct {
		Index string `json:"i"`
		B1    string `json:"b1"`
	}
	if err := json.Unmarshal(answerText, &answer); err != nil {
		t.Fatalf("pre-login answer %q: %v", answerText, err)
	}
	b1Public, err := hex.DecodeString(answer.B1)
	if err != nil {
		t.Fatal(err)
	}
	sharedKey1, err := x25519.ComputeSharedSecret(a1Private, b1Public)
	if err != nil {
		t.Fatal(err)
	}
	return &preKeyClient{index: answer.Index, signingKey: a0Private, sharedKey1: sharedKey1,
		storedValue: func() (string, bool) { v, ok := store.values[answer.Index]; return v, ok }}
}

// preKeyUnpackers are the two functions that open a message with a pre-key.
var preKeyUnpackers = []struct {
	name    string
	captcha bool
	unpack  func(index, message string) ([]*lv.LV, error)
}{
	{"PreKeyUnpack", false, func(index, message string) ([]*lv.LV, error) {
		elements, _, _, err := user_management.ModuleUserManagement.PreKeyUnpack(context.Background(), index, message)
		return elements, err
	}},
	{"PreKeyUnpackCaptcha", true, func(index, message string) ([]*lv.LV, error) {
		elements, _, _, _, _, err := user_management.ModuleUserManagement.PreKeyUnpackCaptcha(context.Background(), index, message)
		return elements, err
	}},
}

// isPreKeyNotFound says that err is the refusal of a pre-key that is used up, not a refusal for another reason.
func isPreKeyNotFound(err error) bool {
	return errors.Is(err, &base.NotFoundError{Code: "PREKEY_NOT_FOUND"})
}

// BUG-048: a pre-key opens one message: a copy of the message, and another message with the same pre-key, are refused.
func TestPreKeyOpensOneMessageOnly(t *testing.T) {
	for _, u := range preKeyUnpackers {
		for _, second := range []string{"a copy of the message", "another message"} {
			t.Run(u.name+", "+second, func(t *testing.T) {
				client := newPreKeyClient(t, newPreKeyStore(t), u.captcha)
				message := client.message(t, "someone", "password")
				elements, err := u.unpack(client.index, message)
				if err != nil || len(elements) != 2 || string(elements[0].Value) != "someone" {
					t.Fatalf("first use: %d elements, error %v", len(elements), err)
				}
				if second == "another message" {
					message = client.message(t, "someone", "another password")
				}
				if elements, err := u.unpack(client.index, message); err == nil {
					t.Errorf("the second use of the pre-key was accepted and gave %d elements", len(elements))
				} else if !isPreKeyNotFound(err) {
					t.Errorf("the second use of the pre-key: error %v, want PREKEY_NOT_FOUND", err)
				}
			})
		}
	}
}

// Of two requests that read the pre-key at the same time, one is accepted.
func TestPreKeyOpensOneOfTwoMessagesAtTheSameTime(t *testing.T) {
	for _, u := range preKeyUnpackers {
		t.Run(u.name, func(t *testing.T) {
			store := newPreKeyStore(t)
			client := newPreKeyClient(t, store, u.captcha)
			message := client.message(t, "someone", "password")
			accepted, inner := 0, false
			count := func(err error) {
				if err == nil {
					accepted++
				} else if !isPreKeyNotFound(err) {
					t.Errorf("the refused request: error %v, want PREKEY_NOT_FOUND", err)
				}
			}
			// The other request runs whole between the read of the pre-key by the first one and its next step.
			store.afterGet = func(key string) {
				if key != client.index || inner {
					return
				}
				inner = true
				_, err := u.unpack(client.index, message)
				count(err)
			}
			_, err := u.unpack(client.index, message)
			count(err)
			if !inner {
				t.Fatal("the pre-key was not read with Get")
			}
			if accepted != 1 {
				t.Errorf("%d of two requests with one pre-key were accepted, want 1", accepted)
			}
		})
	}
}

// A message that is not of the client does not use up the pre-key of the client.
func TestPreKeyStaysAfterAMessageOfAnotherSigner(t *testing.T) {
	for _, u := range preKeyUnpackers {
		t.Run(u.name, func(t *testing.T) {
			client := newPreKeyClient(t, newPreKeyStore(t), u.captcha)
			_, otherKey, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			other := *client
			other.signingKey = otherKey
			if _, err := u.unpack(client.index, other.message(t, "someone", "password")); err == nil {
				t.Fatal("a message with the signature of another key was accepted")
			}
			if _, ok := client.storedValue(); !ok {
				t.Fatal("the message of another signer removed the pre-key")
			}
			if _, err := u.unpack(client.index, client.message(t, "someone", "password")); err != nil {
				t.Errorf("the message of the client was refused: %v", err)
			}
		})
	}
}

// A message whose pre-key cannot be deleted is refused.
func TestPreKeyThatCannotBeDeletedOpensNoMessage(t *testing.T) {
	for _, u := range preKeyUnpackers {
		t.Run(u.name, func(t *testing.T) {
			store := newPreKeyStore(t)
			client := newPreKeyClient(t, store, u.captcha)
			store.failWrites = errors.New("no permission to run DEL")
			elements, err := u.unpack(client.index, client.message(t, "someone", "password"))
			if err == nil || elements != nil {
				t.Fatalf("%d elements, error %v, want no elements and an error", len(elements), err)
			}
			if !strings.Contains(err.Error(), "PREKEY_NOT_DELETED") || !strings.Contains(err.Error(), "no permission to run DEL") {
				t.Errorf("error %q does not name the step and its cause", err)
			}
			if strings.Contains(err.Error(), client.index) {
				t.Errorf("error %q holds the index of the pre-key", err)
			}
		})
	}
}

// A copied request to SelfConfiguration is refused with 422.
func TestSelfConfigurationRefusesACopiedMessage(t *testing.T) {
	client := newPreKeyClient(t, newPreKeyStore(t), false)
	saved, had := configuration.Manager.Configurations["external_system"]
	t.Cleanup(func() {
		if had {
			configuration.Manager.Configurations["external_system"] = saved
		} else {
			delete(configuration.Manager.Configurations, "external_system")
		}
	})
	configuration.Manager.Configurations["external_system"] = &configuration.DXConfiguration{NameId: "external_system", Data: &utils.JSON{
		"MOBILE_APP1": utils.JSON{"api_key_google_map": "map key", "api_key_firebase": "firebase key"}}}
	parameters := map[string]string{"i": client.index, "d": client.message(t, "MOBILE_APP1")}

	aepr, rec := signInRequest(parameters)
	if err := (&DxmSelf{}).SelfConfiguration(aepr); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("first request: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
	}
	aepr, rec = signInRequest(parameters)
	if err := (&DxmSelf{}).SelfConfiguration(aepr); err == nil || rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(err.Error(), "PREKEY_NOT_FOUND") {
		t.Errorf("copied request: error %v, status %d, want 422 and PREKEY_NOT_FOUND", err, rec.Code)
	}
}

// A service that opens the sign-in message with PreKeyUnpack signs in once for one message. It needs PostgreSQL, see
// privilege_refresh_pg_test.go.
func TestSignInRefusesACopiedMessage(t *testing.T) {
	s, sessions := newPrivilegeRefresh(t, "'en'")
	s.OnAuthenticateUser = authenticateTestUser
	client := newPreKeyClient(t, newPreKeyStore(t), false)
	savedUnpack, savedPack := api.OnE2EEPrekeyUnPack, api.OnE2EEPrekeyPack
	t.Cleanup(func() { api.OnE2EEPrekeyUnPack, api.OnE2EEPrekeyPack = savedUnpack, savedPack })
	api.OnE2EEPrekeyUnPack = func(aepr *api.DXAPIEndPointRequest, index, message string) ([]*lv.LV, []byte, []byte, utils.JSON, error) {
		elements, key2, b0, err := user_management.ModuleUserManagement.PreKeyUnpack(aepr.Context, index, message)
		return elements, key2, b0, nil, err
	}
	api.OnE2EEPrekeyPack = func(_ *api.DXAPIEndPointRequest, index string, b0, key2 []byte, payloads ...*lv.LV) (string, error) {
		return datablock.PackLVPayload(index, b0, key2, payloads...)
	}
	parameters := map[string]string{"i": client.index, "d": client.message(t, "someone", "password")}

	aepr, rec := signInRequest(parameters)
	if err := s.SelfLogin(aepr); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("first sign-in: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
	}
	stored := len(sessions.values)
	aepr, rec = signInRequest(parameters)
	if err := s.SelfLogin(aepr); err == nil || rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(err.Error(), "PREKEY_NOT_FOUND") {
		t.Errorf("sign-in with the copied message: error %v, status %d, want 422 and PREKEY_NOT_FOUND", err, rec.Code)
	}
	if len(sessions.values) != stored {
		t.Errorf("the copied message made a session: %d stored values, %d before", len(sessions.values), stored)
	}
}
