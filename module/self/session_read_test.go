package self

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
)

// BUG-038: a session store that does not answer is the server's fault, not the end of the session. Only a session that
// is absent, or that can never be decoded, is answered 401.
func TestSessionReadTellsAStoreFaultFromAnEndedSession(t *testing.T) {
	const faultSecret = "dial tcp 192.0.2.7:6379: connection refused"
	for _, c := range []struct {
		name   string
		store  *memoryStore // nil: the store is not connected
		status int
		reason string
		cause  string // what the returned error, which goes to the log, says
	}{
		{"the store does not answer",
			&memoryStore{values: map[string]string{refreshTestSessionKey: "{}"}, failing: map[string]error{refreshTestSessionKey: errors.New(faultSecret)}},
			http.StatusServiceUnavailable, "SESSION_REFRESH_FAILED", faultSecret},
		{"the store is not connected", nil,
			http.StatusServiceUnavailable, "SESSION_REFRESH_FAILED", "REDIS_NOT_CONNECTED"},
		{"the session is absent",
			&memoryStore{values: map[string]string{}},
			http.StatusUnauthorized, "SESSION_NOT_FOUND", ""},
		{"the stored value is not JSON",
			&memoryStore{values: map[string]string{refreshTestSessionKey: "{"}},
			http.StatusUnauthorized, "SESSION_EXPIRED", ""},
		{"the stored value is not a JSON object",
			&memoryStore{values: map[string]string{refreshTestSessionKey: "[]"}},
			http.StatusUnauthorized, "SESSION_EXPIRED", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			setSystemConfiguration(t, utils.JSON{"sessions": utils.JSON{"session_ttl_in_seconds": 600}})
			um := &user_management.ModuleUserManagement
			saved := um.SessionRedis
			t.Cleanup(func() { um.SessionRedis = saved })
			um.SessionRedis = &redis.DXRedis{NameId: "session"}
			before := ""
			if c.store != nil {
				um.SessionRedis.Connection = c.store
				before = c.store.values[refreshTestSessionKey]
			}

			aepr, rec := signedInRequest(refreshTestKept)
			err := (&DxmSelf{}).MiddlewareUserLoggedAndPrivilegeCheck(aepr)

			if rec.Code != c.status {
				t.Errorf("status %d, want %d", rec.Code, c.status)
			}
			if c.store != nil && c.store.values[refreshTestSessionKey] != before {
				t.Errorf("the stored session changed to %q", c.store.values[refreshTestSessionKey])
			}
			if c.status != http.StatusServiceUnavailable {
				var body utils.JSON
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["reason"] != c.reason {
					t.Errorf("answer %q (%v), want the reason %s", rec.Body.String(), err, c.reason)
				}
				return
			}
			checkRefusalBody(t, rec.Body.String(), c.reason, faultSecret)
			if err == nil {
				t.Fatal("no error: the route handler would run the next middleware")
			}
			if !strings.Contains(err.Error(), c.cause) {
				t.Errorf("the error does not hold the cause %q: %v", c.cause, err)
			}
			if strings.Contains(err.Error(), refreshTestSessionKey) {
				t.Errorf("the error, which goes to the log, holds the session key: %v", err)
			}
		})
	}
}
