package self

// These tests run against a real PostgreSQL, see privilege_refresh_pg_test.go. Without it they are skipped.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib/utils/lv"
)

// authenticateTestUser accepts any password for the user of newPrivilegeRefresh.
func authenticateTestUser(*api.DXAPIEndPointRequest, string, string, string) (bool, utils.JSON, utils.JSON, error) {
	return true,
		utils.JSON{"id": refreshTestUserId, "uid": "uid-7", "loginid": "someone", "fullname": "Some One"},
		utils.JSON{"id": int64(3), "uid": "uid-3", "name": "Some Organization", "status": "ACTIVE"},
		nil
}

// signInRequest is a request without a session to a sign-in endpoint.
func signInRequest(parameters map[string]string) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder) {
	aepr, rec := signedInRequest()
	aepr.EffectiveRequestHeader = map[string]string{}
	for name, value := range parameters {
		aepr.ParameterValues[name] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: value}
	}
	return aepr, rec
}

// unpackTo makes the end-to-end encrypted payload of a request decrypt to the given elements.
func unpackTo(t *testing.T, elements ...string) {
	t.Helper()
	var payload []*lv.LV
	for _, element := range elements {
		e, err := lv.NewLV([]byte(element))
		if err != nil {
			t.Fatal(err)
		}
		payload = append(payload, e)
	}
	saved := api.OnE2EEPrekeyUnPack
	t.Cleanup(func() { api.OnE2EEPrekeyUnPack = saved })
	api.OnE2EEPrekeyUnPack = func(*api.DXAPIEndPointRequest, string, string) ([]*lv.LV, []byte, []byte, utils.JSON, error) {
		return payload, nil, nil, utils.JSON{"captcha_id": "c1", "captcha_text": "text"}, nil
	}
}

// BUG-039: when the session cannot be made, every sign-in handler answers a server error without the server's inside,
// and stores no session.
func TestSignInAnswersAServerErrorWhenTheSessionCannotBeMade(t *testing.T) {
	const faultSecret = "fault detail 4711"
	encrypted := map[string]string{"i": "1", "d": "00"}
	base64Of := base64.StdEncoding.EncodeToString
	for _, handler := range []struct {
		name   string
		reason string
		call   func(t *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error)
	}{
		{"SelfLogin", "SESSION_CREATE_FAILED", func(t *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error) {
			unpackTo(t, "someone", "password")
			aepr, rec := signInRequest(encrypted)
			return rec, s.SelfLogin(aepr)
		}},
		{"SelfLoginV2", "SESSION_CREATE_FAILED", func(_ *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error) {
			aepr, rec := signInRequest(map[string]string{"user_login_id": "someone", "user_login_password": "password"})
			return rec, s.SelfLoginV2(aepr)
		}},
		{"SelfLoginCaptcha", "SESSION_CREATE_FAILED", func(t *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error) {
			unpackTo(t, "someone", "password", "", "c1", "text")
			aepr, rec := signInRequest(encrypted)
			return rec, s.SelfLoginCaptcha(aepr)
		}},
		{"SelfLoginCaptchaV2", "SESSION_CREATE_FAILED", func(t *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error) {
			unpackTo(t, base64Of([]byte(`{}`)), base64Of([]byte(
				`{"user_login_id":"someone","user_login_password":"password","organization_uid":"","captcha_id":"c1","captcha_text":"text"}`)))
			aepr, rec := signInRequest(encrypted)
			return rec, s.SelfLoginCaptchaV2(aepr)
		}},
		{"SelfLoginCaptchaV3", "SESSION_CREATE_FAILED", func(_ *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error) {
			aepr, rec := signInRequest(map[string]string{
				"user_login_id": "someone", "user_login_password": "password", "captcha_id": "c1", "captcha_text": "text"})
			aepr.EncryptionParameters = utils.JSON{"PRE_KEY_DATA": utils.JSON{"captcha_id": "c1", "captcha_text": "text"}}
			return rec, s.SelfLoginCaptchaV3(aepr)
		}},
		// The user of SelfLoginToken has a session already and keeps it.
		{"SelfLoginToken", "SESSION_REFRESH_FAILED", func(t *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error) {
			aepr, rec := signedInRequest()
			if _, err := SessionKeyToSessionObject(aepr, refreshTestSessionKey); err != nil {
				t.Fatal(err)
			}
			return rec, s.SelfLoginToken(aepr)
		}},
	} {
		for _, fault := range []struct {
			name string
			make func(t *testing.T, s *DxmSelf, store *memoryStore)
		}{
			{"the rights cannot be read", func(t *testing.T, _ *DxmSelf, _ *memoryStore) {
				execSQL(t, "DROP TABLE %s.role_privilege")
			}},
			{"the privilege version cannot be read", func(_ *testing.T, _ *DxmSelf, store *memoryStore) {
				store.failing[refreshTestVersionKey] = errors.New(faultSecret)
			}},
			{"OnCreateSessionObject returns an error", func(_ *testing.T, s *DxmSelf, _ *memoryStore) {
				s.OnCreateSessionObject = func(*api.DXAPIEndPointRequest, utils.JSON, utils.JSON, utils.JSON) (utils.JSON, error) {
					return nil, errors.New(faultSecret)
				}
			}},
		} {
			t.Run(handler.name+", "+fault.name, func(t *testing.T) {
				s, store := newPrivilegeRefresh(t, "'en'")
				s.OnAuthenticateUser = authenticateTestUser
				before := maps.Clone(store.values)
				fault.make(t, s, store)

				rec, err := handler.call(t, s)

				if err == nil {
					t.Error("no error")
				}
				if rec.Code != http.StatusServiceUnavailable {
					t.Errorf("status %d, want 503", rec.Code)
				}
				checkRefusalBody(t, rec.Body.String(), handler.reason, faultSecret)
				if !maps.Equal(store.values, before) {
					t.Errorf("the session store changed from %v to %v", before, store.values)
				}
			})
		}
	}
}

// BUG-040: a right that is taken away while a sign-in reads the rights is refused on the next request, whether the change
// comes just before the sign-in reads the version of the rights or just after it.
func TestSignInDuringAChangeOfRightsDoesNotKeepTheRemovedRight(t *testing.T) {
	for _, when := range []string{"before the version is read", "after the version is read"} {
		t.Run(when, func(t *testing.T) {
			s, store := newPrivilegeRefresh(t, "'en'")
			s.OnAuthenticateUser = authenticateTestUser
			execSQL(t, "INSERT INTO %s.role_privilege VALUES (2, 'uid-2', 5, 12, '"+refreshTestRemoved+"')")
			changed := false
			change := func(key string) {
				if key != refreshTestVersionKey || changed {
					return
				}
				changed = true
				execSQL(t, "DELETE FROM %s.role_privilege WHERE id = 2")
				store.values[refreshTestVersionKey] = "3"
			}
			if when == "before the version is read" {
				store.beforeGet = change
			} else {
				store.afterGet = change
			}

			aepr, rec := signInRequest(map[string]string{"user_login_id": "someone", "user_login_password": "password"})
			if err := s.SelfLoginV2(aepr); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("sign-in: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
			}
			if !changed {
				t.Fatal("the sign-in did not read the privilege version")
			}
			var answer struct {
				SessionObject struct {
					SessionKey string `json:"session_key"`
				} `json:"session_object"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || answer.SessionObject.SessionKey == "" {
				t.Fatalf("answer %s: no session key (%v)", rec.Body.String(), err)
			}

			for _, c := range []struct {
				privilege string
				status    int
			}{{refreshTestRemoved, http.StatusForbidden}, {refreshTestKept, http.StatusOK}} {
				aepr, rec := signedInRequest(c.privilege)
				aepr.EffectiveRequestHeader["Authorization"] = "Bearer " + answer.SessionObject.SessionKey
				err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
				if rec.Code != c.status || (err == nil) != (c.status == http.StatusOK) {
					t.Errorf("%s after the sign-in: error %v, status %d, want %d", c.privilege, err, rec.Code, c.status)
				}
			}
		})
	}
}
