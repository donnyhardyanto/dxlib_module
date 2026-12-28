package self

// These tests run against a real PostgreSQL, see privilege_refresh_pg_test.go. Without it they are skipped.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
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

type signInHandler struct {
	name string
	// reason is the reason code of the answer when the session cannot be made.
	reason string
	call   func(t *testing.T, s *DxmSelf) (*httptest.ResponseRecorder, error)
}

// signInHandlers are the six handlers that make a session.
func signInHandlers() []signInHandler {
	encrypted := map[string]string{"i": "1", "d": "00"}
	base64Of := base64.StdEncoding.EncodeToString
	return []signInHandler{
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
	}
}

// BUG-039, BUG-042, BUG-043: when the session cannot be made or stored, every sign-in handler answers a server error without the server's inside,
// and stores no session.
func TestSignInAnswersAServerErrorWhenTheSessionCannotBeMade(t *testing.T) {
	const faultSecret = "fault detail 4711"
	for _, handler := range signInHandlers() {
		for _, fault := range []struct {
			name string
			make func(t *testing.T, s *DxmSelf, store *memoryStore)
		}{
			{"the rights cannot be read", func(t *testing.T, _ *DxmSelf, _ *memoryStore) {
				execSQL(t, "DROP TABLE %s.role_privilege")
			}},
			{"the role cannot be read", func(t *testing.T, _ *DxmSelf, _ *memoryStore) {
				execSQL(t, "DROP TABLE %s.role")
			}},
			{"the privilege version cannot be read", func(_ *testing.T, _ *DxmSelf, store *memoryStore) {
				store.failing[refreshTestVersionKey] = errors.New(faultSecret)
			}},
			{"OnCreateSessionObject returns an error", func(_ *testing.T, s *DxmSelf, _ *memoryStore) {
				s.OnCreateSessionObject = func(*api.DXAPIEndPointRequest, utils.JSON, utils.JSON, utils.JSON) (utils.JSON, error) {
					return nil, errors.New(faultSecret)
				}
			}},
			{"OnCreateSessionObject returns no session and no error", func(_ *testing.T, s *DxmSelf, _ *memoryStore) {
				s.OnCreateSessionObject = func(*api.DXAPIEndPointRequest, utils.JSON, utils.JSON, utils.JSON) (utils.JSON, error) {
					return nil, nil
				}
			}},
			{"the session cannot be stored", func(_ *testing.T, _ *DxmSelf, store *memoryStore) {
				store.failWrites = errors.New(faultSecret)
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
				if key := store.lastWritten; key != "" && (strings.Contains(rec.Body.String(), key) || strings.Contains(fmt.Sprintf("%+v", err), key)) {
					t.Errorf("the answer or the error, which goes to the log, holds the session key: %s, %+v", rec.Body.String(), err)
				}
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

// BUG-044: a user or an organization that is suspended or deleted while a sign-in is under way gets no session that
// looks current, whether the change comes just before the sign-in reads the version of the rights or just after it.
func TestSignInDuringASuspensionMakesNoCurrentSession(t *testing.T) {
	for _, handler := range signInHandlers() {
		for _, change := range []struct {
			name string
			sql  string
			// signIn is the status and reason of the sign-in when the change comes first. 200: a session is made.
			signIn int
			reason string
			// request is the status of a request that writes with a session made by that sign-in.
			request int
		}{
			{"the user is suspended", "UPDATE %s.user SET status = 'SUSPENDED'", http.StatusForbidden, "USER_SUSPENDED", http.StatusForbidden},
			{"the organization is deleted", "UPDATE %s.organization SET is_deleted = true", http.StatusForbidden, "ORGANIZATION_DELETED", http.StatusForbidden},
			{"the organization is suspended", "UPDATE %s.organization SET status = 'SUSPENDED'", http.StatusOK, "OK", http.StatusForbidden},
		} {
			for _, when := range []string{"before the version is read", "after the version is read"} {
				t.Run(handler.name+", "+change.name+" "+when, func(t *testing.T) {
					s, store := newPrivilegeRefresh(t, "'en'")
					s.OnAuthenticateUser = authenticateTestUser
					execSQL(t, "INSERT INTO %s.role_privilege VALUES (2, 'uid-2', 5, 13, 'REPORT.CREATE')")
					savedPack := api.OnE2EEPrekeyPack
					t.Cleanup(func() { api.OnE2EEPrekeyPack = savedPack })
					api.OnE2EEPrekeyPack = func(*api.DXAPIEndPointRequest, string, []byte, []byte, ...*lv.LV) (string, error) {
						return "00", nil
					}
					changed := false
					apply := func(key string) {
						if key != refreshTestVersionKey || changed {
							return
						}
						changed = true
						execSQL(t, change.sql)
						store.values[refreshTestVersionKey] = "3"
					}
					if when == "before the version is read" {
						store.beforeGet = apply
					} else {
						store.afterGet = apply
					}

					rec, _ := handler.call(t, s)
					if !changed {
						t.Fatal("the sign-in did not read the privilege version")
					}
					var body utils.JSON
					_ = json.Unmarshal(rec.Body.Bytes(), &body)
					if reason, _ := body["reason"].(string); rec.Code != change.signIn || reason != change.reason {
						t.Errorf("sign-in: status %d, reason %q, want %d %q", rec.Code, reason, change.signIn, change.reason)
					}
					if rec.Code != http.StatusOK {
						return
					}

					aepr, rec := signedInRequest("REPORT.CREATE")
					aepr.EffectiveRequestHeader["Authorization"] = "Bearer " + store.lastWritten
					_ = s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
					if rec.Code != change.request {
						t.Errorf("a request with the new session: status %d, want %d", rec.Code, change.request)
					}
				})
			}
		}
	}
}

// BUG-044: the fields a service's OnAuthenticateUser adds to the user and the organization stay in the session.
func TestSignInKeepsTheFieldsOfOnAuthenticateUser(t *testing.T) {
	s, store := newPrivilegeRefresh(t, "'en'")
	s.OnAuthenticateUser = func(aepr *api.DXAPIEndPointRequest, a string, b string, c string) (bool, utils.JSON, utils.JSON, error) {
		ok, user, organization, err := authenticateTestUser(aepr, a, b, c)
		user["from_hook"], organization["from_hook"] = "user", "organization"
		return ok, user, organization, err
	}
	aepr, rec := signInRequest(map[string]string{"user_login_id": "someone", "user_login_password": "password"})
	if err := s.SelfLoginV2(aepr); err != nil {
		t.Fatalf("sign-in: %v, answer %s", err, rec.Body.String())
	}
	var session struct {
		User         utils.JSON `json:"user"`
		Organization utils.JSON `json:"organization"`
	}
	if err := json.Unmarshal([]byte(store.values[store.lastWritten]), &session); err != nil {
		t.Fatal(err)
	}
	if session.User["from_hook"] != "user" || session.Organization["from_hook"] != "organization" {
		t.Errorf("user %v, organization %v: a field of the hook is missing", session.User, session.Organization)
	}
}
