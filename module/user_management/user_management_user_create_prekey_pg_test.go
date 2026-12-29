package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it (see
// user_management_rehash_pg_test.go).

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib/utils/crypto/datablock"
	"github.com/donnyhardyanto/dxlib/utils/lv"
	goredis "github.com/go-redis/redis/v8"
)

// preKeyStore holds pre-keys in memory. Any command but Get, Set and Del panics on the nil client inside.
type preKeyStore struct {
	goredis.UniversalClient
	values map[string]string
	// failDel, when set, is the error of every Del.
	failDel error
}

func (s *preKeyStore) Get(_ context.Context, key string) *goredis.StringCmd {
	v, ok := s.values[key]
	if !ok {
		return goredis.NewStringResult("", goredis.Nil)
	}
	return goredis.NewStringResult(v, nil)
}

func (s *preKeyStore) Set(_ context.Context, key string, value any, _ time.Duration) *goredis.StatusCmd {
	s.values[key] = string(value.([]byte))
	return goredis.NewStatusResult("OK", nil)
}

func (s *preKeyStore) Del(_ context.Context, keys ...string) *goredis.IntCmd {
	if s.failDel != nil {
		return goredis.NewIntResult(0, s.failDel)
	}
	var deleted int64
	for _, key := range keys {
		if _, ok := s.values[key]; ok {
			delete(s.values, key)
			deleted++
		}
	}
	return goredis.NewIntResult(deleted, nil)
}

const createTestPreKey = "a pre-key index"

// newUserCreatePreKey stores a pre-key and gives the encrypted password of a new user, as the client of UserCreate
// makes it.
func newUserCreatePreKey(t *testing.T, um *DxmUserManagement) (*preKeyStore, map[string]any) {
	t.Helper()
	a0Public, a0Private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sharedKey := []byte(strings.Repeat("k", 32))
	store := &preKeyStore{values: map[string]string{}}
	um.PreKeyRedis = &redis.DXRedis{NameId: "prekey", Connection: store, Connected: true}
	if err := um.PreKeyRedis.Set(context.Background(), createTestPreKey, utils.JSON{
		"shared_key_1":   hex.EncodeToString(sharedKey),
		"shared_key_2":   hex.EncodeToString(sharedKey),
		"a0_public_key":  hex.EncodeToString(a0Public),
		"b0_private_key": hex.EncodeToString(a0Private),
	}, time.Minute); err != nil {
		t.Fatal(err)
	}
	password, err := lv.NewLV([]byte("correct horse"))
	if err != nil {
		t.Fatal(err)
	}
	message, err := datablock.PackLVPayload(createTestPreKey, a0Private, sharedKey, password)
	if err != nil {
		t.Fatal(err)
	}
	return store, map[string]any{"organization_id": int64(1), "role_id": int64(1),
		"membership_number": nil, "password_i": createTestPreKey, "password_d": message}
}

// createUser sends the request to UserCreate and gives the answer of the client. An error of the handler is answered
// with the two functions that the route handler of dxlib uses for it.
func (s *schemaStore) createUser(loginId string, more map[string]any) (int, string) {
	s.t.Helper()
	aepr, rec := organizationRequest(rootOrganizationId, userParameters(loginId, more))
	if err := s.um.UserCreate(aepr); err != nil {
		var domainErr api.DXAPIDomainError
		if errors.As(err, &domainErr) {
			aepr.WriteResponseAsDomainError(domainErr)
		} else {
			aepr.WriteResponseAsInternalServerError("EXECUTE_ERROR", err)
		}
	}
	return rec.Code, rec.Body.String()
}

// wantAnswer checks the status of an answer and that it names the reason.
func (s *schemaStore) wantAnswer(request string, status int, body string, wantStatus int, wantReason string) {
	s.t.Helper()
	if status != wantStatus || !strings.Contains(body, wantReason) {
		s.t.Errorf("%s: answer %d %s, want %d %s", request, status, body, wantStatus, wantReason)
	}
}

// BUG-048: the encrypted password of one UserCreate request makes one user. The login id is not in the encrypted
// message, so a copy with another login id would make a second user with the same password.
func TestUserCreateRefusesACopiedPassword(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	_, params := newUserCreatePreKey(t, s.um)
	if status, body := s.createUser("ana", params); status != http.StatusOK {
		t.Fatalf("first request: answer %d %s, want 200", status, body)
	}
	status, body := s.createUser("budi", params)
	s.wantAnswer("copied password", status, body, http.StatusNotFound, "PREKEY_NOT_FOUND")
	s.want("0", `SELECT count(*) FROM user_management.user WHERE loginid = 'budi'`)
}

// A request that UserCreate refuses after it opened the password has used up the pre-key.
func TestUserCreateNeedsANewPreKeyAfterARefusal(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	for _, c := range []struct {
		reason  string
		loginId string
		status  int
		refuse  error
	}{
		{"INVALID_PASSWORD_FORMAT", "ana", http.StatusUnprocessableEntity, errors.New("too simple")},
		{"USER_ALREADY_EXISTS", "first", http.StatusBadRequest, nil},
	} {
		t.Run(c.reason, func(t *testing.T) {
			s := &schemaStore{t, s.um, s.d}
			_, params := newUserCreatePreKey(t, s.um)
			s.um.OnUserFormatPasswordValidation = func(string) error { return c.refuse }
			status, body := s.createUser(c.loginId, params)
			s.wantAnswer("first request", status, body, c.status, c.reason)
			s.um.OnUserFormatPasswordValidation = nil
			status, body = s.createUser("ana", params)
			s.wantAnswer("again with the same pre-key", status, body, http.StatusNotFound, "PREKEY_NOT_FOUND")
			_, params = newUserCreatePreKey(t, s.um)
			if status, body = s.createUser("new-"+strings.ToLower(c.reason), params); status != http.StatusOK {
				t.Errorf("again with a new pre-key: answer %d %s, want 200", status, body)
			}
		})
	}
}

// When the pre-key cannot be deleted, UserCreate makes no user.
func TestUserCreateRefusesWhenThePreKeyCannotBeDeleted(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	store, params := newUserCreatePreKey(t, s.um)
	store.failDel = errors.New("no permission to run DEL")
	status, body := s.createUser("ana", params)
	s.wantAnswer("request", status, body, http.StatusInternalServerError, "PREKEY_NOT_DELETED")
	s.want("0", `SELECT count(*) FROM user_management.user WHERE loginid = 'ana'`)
}
