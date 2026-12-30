package self

// The tests with newPrivilegeRefresh run against a real PostgreSQL, as tools/test-postgres.sh starts one; they are
// skipped without it.

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/configuration"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib/utils/lv"
	"github.com/donnyhardyanto/dxlib_module/v2/base"
	"github.com/donnyhardyanto/dxlib_module/v2/lib"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
	goredis "github.com/go-redis/redis/v8"
)

// SetXX writes a key only when it is there.
func (m *memoryStore) SetXX(ctx context.Context, key string, value any, expiration time.Duration) *goredis.BoolCmd {
	if m.failWrites == nil {
		if _, ok := m.values[key]; !ok {
			return goredis.NewBoolResult(false, nil)
		}
	}
	if err := m.Set(ctx, key, value, expiration).Err(); err != nil {
		return goredis.NewBoolResult(false, err)
	}
	return goredis.NewBoolResult(true, nil)
}

// expiryStore records the keys whose lifetime is set by a read.
type expiryStore struct {
	*memoryStore
	extended []string
}

func (m *expiryStore) GetEx(ctx context.Context, key string, expiration time.Duration) *goredis.StringCmd {
	m.extended = append(m.extended, key)
	return m.memoryStore.GetEx(ctx, key, expiration)
}

// warningsOf gives the warnings and errors in the log while do runs.
func warningsOf(do func()) string {
	var lines []string
	saved := log.OnError
	defer func() { log.OnError = saved }()
	log.OnError = func(_ *log.DXLog, err error, severity log.DXLogLevel, _ string, text string, _ string) error {
		if severity == log.DXLogLevelWarn || severity == log.DXLogLevelError {
			lines = append(lines, fmt.Sprintf("%s %v", text, err))
		}
		return nil
	}
	do()
	return strings.Join(lines, "\n")
}

// noPanic runs a handler and makes a panic a failure of the test.
func noPanic(t *testing.T, h func(*api.DXAPIEndPointRequest) error, aepr *api.DXAPIEndPointRequest) (err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("the handler panics: %v", r)
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return h(aepr)
}

// The version of a user's rights is in the store of the sessions. A request that names its key as a session key is
// refused before the store is read: a read would give the version the lifetime of a session, and after its end the
// version starts at 1 again, so an old session with a right that was taken away would be current again.
func TestAVersionKeyIsNotASessionKey(t *testing.T) {
	s, store := newPrivilegeRefresh(t, "'en'")
	recording := &expiryStore{memoryStore: store}
	user_management.ModuleUserManagement.SessionRedis.Connection = recording
	aepr, rec := signedInRequest(refreshTestKept)
	aepr.EffectiveRequestHeader["Authorization"] = "Bearer " + refreshTestVersionKey
	_ = s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", rec.Code)
	}
	if len(recording.extended) != 0 {
		t.Errorf("the request set the lifetime of %v", recording.extended)
	}
	aepr, rec = signedInRequest(refreshTestKept)
	if err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr); err != nil || rec.Code != http.StatusOK || len(recording.extended) != 1 {
		t.Errorf("a session key: error %v, status %d, lifetime set of %d keys, want none, 200, 1", err, rec.Code, len(recording.extended))
	}
}

// newPasswordTable gives the store of newPrivilegeRefresh a password table with no row, as a user has who signs in with
// an OpenID Connect provider only.
func newPasswordTable(t *testing.T) {
	t.Helper()
	execSQL(t, "CREATE TABLE %s.user_password (id bigint, uid text, user_id bigint, value text, is_deleted boolean DEFAULT false)")
	um := &user_management.ModuleUserManagement
	schema, _, _ := strings.Cut(um.User.GetFullTableName(), ".")
	savedTable, savedName := um.UserPassword, um.DatabaseNameId
	t.Cleanup(func() { um.UserPassword, um.DatabaseNameId = savedTable, savedName })
	name := schema + ".user_password"
	um.DatabaseNameId = um.User.DatabaseNameId
	um.UserPassword = tables.NewDXTableSimple(um.DatabaseNameId, name, name, name, "id", "uid", "", "data", nil, nil, nil, nil, nil)
}

// A user without a password gets the answer of a wrong password, from each handler that checks one.
func TestAUserWithoutAPasswordIsRefusedAsForAWrongOne(t *testing.T) {
	check := func(t *testing.T, rec *httptest.ResponseRecorder, err error) {
		t.Helper()
		if err == nil {
			t.Error("no error")
		}
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), base.MsgInvalidCredential) {
			t.Errorf("answer %d %s, error %v, want 401 %s", rec.Code, rec.Body.String(), err, base.MsgInvalidCredential)
		}
	}
	for _, handler := range signInHandlers() {
		if handler.name == "SelfLoginToken" {
			continue // it checks no password
		}
		t.Run(handler.name, func(t *testing.T) {
			s, _ := newPrivilegeRefresh(t, "'en'")
			newPasswordTable(t)
			rec, err := handler.call(t, s)
			check(t, rec, err)
		})
	}
	t.Run("SelfPasswordChange", func(t *testing.T) {
		s, _ := newPrivilegeRefresh(t, "'en'")
		newPasswordTable(t)
		client := newPreKeyClient(t, newPreKeyStore(t), false)
		aepr, rec := signInRequest(map[string]string{"i": client.index, "d": client.message(t, "new password", "old password")})
		aepr.LocalData["user_id"] = refreshTestUserId
		check(t, rec, s.SelfPasswordChange(aepr))
	})
	t.Run("SelfPasswordChangeV2", func(t *testing.T) {
		s, _ := newPrivilegeRefresh(t, "'en'")
		newPasswordTable(t)
		aepr, rec := signInRequest(map[string]string{"user_login_password_new": "new password", "user_login_password_old": "old password"})
		aepr.LocalData["user_id"] = refreshTestUserId
		check(t, rec, s.SelfPasswordChangeV2(aepr))
	})
}

// A session that cannot be stored or deleted during a refresh is in the log, without the session key.
func TestPrivilegeRefreshLogsAStoreThatDoesNotWrite(t *testing.T) {
	const faultSecret = "fault detail 4711"
	for name, prepare := range map[string]func(t *testing.T){
		"the new session cannot be stored":  func(*testing.T) {},
		"the ended session cannot be ended": func(t *testing.T) { execSQL(t, "UPDATE %s.user SET status = 'SUSPENDED'") },
	} {
		t.Run(name, func(t *testing.T) {
			s, store := newPrivilegeRefresh(t, "'en'")
			prepare(t)
			store.failWrites = errors.New(faultSecret + " " + refreshTestSessionKey)
			text := warningsOf(func() {
				aepr, _ := signedInRequest(refreshTestKept)
				_ = s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
			})
			if !strings.Contains(text, faultSecret) {
				t.Errorf("the log does not hold the cause: %q", text)
			}
			if strings.Contains(text, refreshTestSessionKey) {
				t.Errorf("the log holds the session key: %q", text)
			}
		})
	}
}

// A session that ends while a request makes it new stays ended.
func TestAnEndedSessionIsNotStoredAgain(t *testing.T) {
	ended := func(t *testing.T, store *memoryStore) {
		t.Helper()
		if _, ok := store.values[refreshTestSessionKey]; ok {
			t.Error("the session lives again after the sign-out")
		}
	}
	t.Run("refresh of the rights", func(t *testing.T) {
		s, store := newPrivilegeRefresh(t, "'en'")
		made := s.OnCreateSessionObject
		s.OnCreateSessionObject = func(aepr *api.DXAPIEndPointRequest, user, organization, session utils.JSON) (utils.JSON, error) {
			delete(store.values, refreshTestSessionKey)
			return made(aepr, user, organization, session)
		}
		aepr, _ := signedInRequest(refreshTestKept)
		_ = s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
		ended(t, store)
	})
	t.Run("SelfLoginToken", func(t *testing.T) {
		s, store := newPrivilegeRefresh(t, "'en'")
		made := s.OnCreateSessionObject
		s.OnCreateSessionObject = func(aepr *api.DXAPIEndPointRequest, user, organization, session utils.JSON) (utils.JSON, error) {
			delete(store.values, refreshTestSessionKey)
			return made(aepr, user, organization, session)
		}
		aepr, rec := signedInRequest()
		if _, err := SessionKeyToSessionObject(aepr, refreshTestSessionKey); err != nil {
			t.Fatal(err)
		}
		_ = s.SelfLoginToken(aepr)
		ended(t, store)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status %d, want 401", rec.Code)
		}
	})
	t.Run("SelfUpdateLanguage", func(t *testing.T) {
		s, store := newPrivilegeRefresh(t, "'en'")
		execSQL(t, "ALTER TABLE %s.user ADD last_modified_at timestamptz, ADD last_modified_by_user_id text, ADD last_modified_by_user_nameid text")
		store.afterGet = func(key string) {
			if key == refreshTestSessionKey {
				delete(store.values, key)
			}
		}
		aepr, rec := signInRequest(map[string]string{"language": "id"})
		aepr.LocalData["user_id"] = refreshTestUserId
		aepr.LocalData["session_key"] = refreshTestSessionKey
		_ = s.SelfUpdateLanguage(aepr)
		ended(t, store)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status %d, want 401", rec.Code)
		}
	})
}

// A public key that a client cannot have made is a fault of the request, not of the server.
func TestPreLoginRefusesAKeyThatIsNotOne(t *testing.T) {
	good := hex.EncodeToString([]byte(strings.Repeat("k", 32)))
	for _, handler := range []struct {
		name string
		call func(*api.DXAPIEndPointRequest) error
	}{{"SelfPrelogin", (&DxmSelf{}).SelfPrelogin}, {"SelfPreloginCaptcha", (&DxmSelf{}).SelfPreloginCaptcha}} {
		for name, bad := range map[string]string{"not hexadecimal": "zz", "too short": "0102", "all zero": strings.Repeat("00", 32)} {
			for _, parameter := range []string{"a1", "a2"} {
				t.Run(handler.name+", "+parameter+" "+name, func(t *testing.T) {
					newPreKeyStore(t)
					parameters := map[string]string{"a0": good, "a1": good, "a2": good}
					parameters[parameter] = bad
					aepr, rec := signInRequest(parameters)
					if err := noPanic(t, handler.call, aepr); err == nil || rec.Code != http.StatusBadRequest {
						t.Errorf("error %v, status %d, want 400", err, rec.Code)
					}
				})
			}
		}
	}
}

// A service that did not load a configuration gets an error that names it.
func TestAMissingConfigurationIsAnError(t *testing.T) {
	good := hex.EncodeToString([]byte(strings.Repeat("k", 32)))
	for name, call := range map[string]func(*api.DXAPIEndPointRequest) error{
		"SelfPrelogin": (&DxmSelf{}).SelfPrelogin, "SelfPreloginCaptcha": (&DxmSelf{}).SelfPreloginCaptcha,
	} {
		t.Run(name, func(t *testing.T) {
			newPreKeyStore(t)
			delete(configuration.Manager.Configurations, "system")
			aepr, _ := signInRequest(map[string]string{"a0": good, "a1": good, "a2": good})
			if err := noPanic(t, call, aepr); err == nil || !strings.Contains(err.Error(), "system") {
				t.Errorf("error %v, want one that names the configuration system", err)
			}
		})
	}
	t.Run("SelfConfiguration", func(t *testing.T) {
		client := newPreKeyClient(t, newPreKeyStore(t), false)
		aepr, _ := signInRequest(map[string]string{"i": client.index, "d": client.message(t, "app")})
		if err := noPanic(t, (&DxmSelf{}).SelfConfiguration, aepr); err == nil || !strings.Contains(err.Error(), "external_system") {
			t.Errorf("error %v, want one that names the configuration external_system", err)
		}
	})
}

// A picture that the storage cannot give is answered as before, and the error holds the cause.
func TestAvatarDownloadKeepsTheCause(t *testing.T) {
	const storage = "a-storage-that-is-not-there"
	picture := lib.ProcessedImageObjectStorage{ObjectStorageNameId: storage}
	s := &DxmSelf{Avatar: lib.NewImageObjectStorage(storage, 1<<20, 4000, 4000, 1<<20, 4000*4000, 10,
		map[string]lib.ProcessedImageObjectStorage{"small": picture, "medium": picture, "big": picture})}
	for name, call := range map[string]func(*api.DXAPIEndPointRequest) error{
		"source": s.SelfAvatarDownloadSource, "small": s.SelfAvatarDownloadSmall,
		"medium": s.SelfAvatarDownloadMedium, "big": s.SelfAvatarDownloadBig,
	} {
		aepr, _ := signInRequest(nil)
		aepr.LocalData["user"] = utils.JSON{"uid": "uid-7"}
		if err := noPanic(t, call, aepr); err == nil || !strings.Contains(err.Error(), "SELF_AVATAR_NOT_FOUND") || !strings.Contains(err.Error(), storage) {
			t.Errorf("%s: error %v, want SELF_AVATAR_NOT_FOUND with the cause", name, err)
		}
	}
}

// A global store that does not answer is in the log: the service then cannot know that it is in maintenance.
func TestMaintenanceModeLogsAStoreThatDoesNotAnswer(t *testing.T) {
	const faultSecret = "fault detail 4711"
	store := &memoryStore{values: map[string]string{}, failing: map[string]error{"system": errors.New(faultSecret)}}
	s, _ := newPrivilegeRefresh(t, "'en'")
	s.KeyGlobalStoreSystem = "system"
	s.GlobalStoreRedis.Connection = store
	systemModeWarnings = &rateLimitWarningThrottle{interval: time.Minute}
	for name, call := range map[string]func(){
		"CheckMaintenanceMode": func() {
			aepr, _ := signedInRequest(refreshTestKept)
			_ = s.CheckMaintenanceMode(aepr, utils.JSON{refreshTestKept: 11})
		},
		"SystemModeIsMaintenance": func() { s.SystemModeIsMaintenance(context.Background()) },
	} {
		if text := warningsOf(call); !strings.Contains(text, faultSecret) {
			t.Errorf("%s: the log does not hold the cause: %q", name, text)
		}
		if text := warningsOf(call); text != "" {
			t.Errorf("%s: the second warning in a minute: %q", name, text)
		}
	}
}

// With RefuseWhenSystemModeUnknown, a global store that does not answer refuses each request and each sign-in with 503.
// Without it, they go on. A mode that is not set is the normal mode in both.
func TestAnUnknownSystemModeRefusesWhenAServiceSaysSo(t *testing.T) {
	const faultSecret = "fault detail 4711"
	savedPack := api.OnE2EEPrekeyPack
	t.Cleanup(func() { api.OnE2EEPrekeyPack = savedPack })
	api.OnE2EEPrekeyPack = func(*api.DXAPIEndPointRequest, string, []byte, []byte, ...*lv.LV) (string, error) {
		return "00", nil
	}
	handlers := append(signInHandlers(),
		signInHandler{name: "a request", call: func(_ *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error) {
			aepr, rec := signedInRequest(refreshTestKept)
			return rec, s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
		}},
		signInHandler{name: "SelfSystemModeIsMaintenance", call: func(_ *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error) {
			aepr, rec := signedInRequest()
			return rec, s.SelfSystemModeIsMaintenance(aepr)
		}})
	for _, handler := range handlers {
		for _, c := range []struct {
			name           string
			refuse, failed bool
			status         int
		}{
			{"the setting is on, the store fails", true, true, http.StatusServiceUnavailable},
			{"the setting is on, no mode is set", true, false, http.StatusOK},
			{"the setting is off, the store fails", false, true, http.StatusOK},
		} {
			t.Run(handler.name+", "+c.name, func(t *testing.T) {
				s, sessions := newPrivilegeRefresh(t, "'en'")
				s.OnAuthenticateUser = authenticateTestUser
				s.KeyGlobalStoreSystem = "system"
				s.RefuseWhenSystemModeUnknown = c.refuse
				global := &memoryStore{values: map[string]string{}, failing: map[string]error{}}
				if c.failed {
					global.failing["system"] = errors.New(faultSecret)
				}
				s.GlobalStoreRedis.Connection = global
				rec, err := handler.call(t, s)
				if rec.Code != c.status || (err != nil) != (c.status != http.StatusOK) {
					t.Fatalf("status %d, error %v, want %d", rec.Code, err, c.status)
				}
				if c.status != http.StatusOK {
					checkRefusalBody(t, rec.Body.String(), "SYSTEM_MODE_UNKNOWN", faultSecret)
					if !strings.Contains(err.Error(), faultSecret) {
						t.Errorf("the error does not hold the cause: %v", err)
					}
					if len(sessions.values) != 2 {
						t.Errorf("the refused sign-in stored a session: %d keys, want 2", len(sessions.values))
					}
				}
			})
		}
	}
}
