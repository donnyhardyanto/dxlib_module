package self

// These tests run against a real PostgreSQL, see privilege_refresh_pg_test.go. Without it they are skipped.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib/utils/lv"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
	goredis "github.com/go-redis/redis/v8"
)

// A suspended organization can read, also when the name of the privilege is in small letters, and it can not write.
func TestASuspendedOrganizationReadsWithEachFormOfAPrivilegeName(t *testing.T) {
	for _, c := range []struct {
		privilege string
		status    int
	}{
		{"JOB.READ", http.StatusOK},
		{"JOB.LIST", http.StatusOK},
		{"JOB.DOWNLOAD", http.StatusOK},
		{"JOB.READ_BY_UID", http.StatusOK},
		{"JOB.CREATE", http.StatusForbidden},
		{"app-a.job.read", http.StatusOK},
		{"app-a.job.list", http.StatusOK},
		{"app-a.job.download", http.StatusOK},
		{"app-a.job.read_by_uid", http.StatusOK},
		{"app-a.job.create", http.StatusForbidden},
		{"app-a.read.delete", http.StatusForbidden},
		{"app-a.message.mark_as_read", http.StatusForbidden},
		{"app-a.user.blacklist", http.StatusForbidden},
		{"app-a.job.report_download", http.StatusForbidden},
		{"MESSAGE.MARK_AS_READ", http.StatusOK}, // capitals work as before
	} {
		t.Run(c.privilege, func(t *testing.T) {
			s, _ := newPrivilegeRefresh(t, "'en'")
			execSQL(t, "UPDATE %s.organization SET status = 'SUSPENDED'")
			execSQL(t, "INSERT INTO %s.role_privilege VALUES (2, 'uid-2', 5, 13, '"+c.privilege+"')")
			aepr, rec := signedInRequest(c.privilege)
			err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
			if rec.Code != c.status {
				t.Errorf("status %d, error %v, answer %s, want %d", rec.Code, err, rec.Body.String(), c.status)
			}
		})
	}
}

// exampleReader makes the user ann, who can read jobs in the place north, and gives a client without a session and the id
// of ann.
func exampleReader(t *testing.T) (nobody exampleClient, annId int64) {
	t.Helper()
	address, d := startExampleService(t)
	nobody = exampleClient{t: t, address: address}
	superadmin, _ := nobody.signIn("superadmin", exampleSuperadminPassword)
	var reader int64
	if err := d.Connection.QueryRow(`SELECT id FROM user_management.role WHERE nameid = 'JOB_READER'`).Scan(&reader); err != nil {
		t.Fatal(err)
	}
	superadmin.want(http.StatusOK, "/user/create", utils.JSON{"loginid": "ann", "email": "ann@example.test", "fullname": "Ann", "phonenumber": "0800",
		"password": "a password of ann", "organization_id": 1, "role_id": reader, "place": "north"})
	if err := d.Connection.QueryRow(`SELECT id FROM user_management.user WHERE loginid = 'ann'`).Scan(&annId); err != nil {
		t.Fatal(err)
	}
	return nobody, annId
}

// resetPassword gives the user a new password with UserResetPassword, as an administrator does, and returns it.
func resetPassword(t *testing.T, userId int64) (password string) {
	t.Helper()
	um := &user_management.ModuleUserManagement
	um.OnUserResetPassword = func(_ *api.DXAPIEndPointRequest, _ *databases.DXDatabaseTx, _ utils.JSON, userPassword string) error {
		password = userPassword
		return nil
	}
	aepr, rec := signInRequest(nil)
	aepr.ParameterValues["user_id"] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: userId}
	if err := um.UserResetPassword(aepr); err != nil || rec.Code != http.StatusOK || password == "" {
		t.Fatalf("the reset: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
	}
	return password
}

// A user who must change the password can sign in, see the profile and change the password, and works only after it.
func TestAUserWhoMustChangeThePasswordCannotWorkBefore(t *testing.T) {
	nobody, annId := exampleReader(t)
	job := utils.JSON{"place": "north"}
	password := resetPassword(t, annId)
	ann, _ := nobody.signIn("ann", password)
	if answer := ann.want(http.StatusForbidden, "/job/read", job); !strings.Contains(fmt.Sprint(answer), "PASSWORD_CHANGE_REQUIRED") {
		t.Errorf("the answer does not name the reason: %v", answer)
	}
	ann.want(http.StatusOK, "/profile", nil)
	ann.want(http.StatusOK, "/password/change", utils.JSON{"user_login_password_new": "a new password of ann", "user_login_password_old": password})
	ann.want(http.StatusOK, "/job/read", job)
}

// RefuseUntilPasswordChanged is off by default. It holds for a session that is reloaded, for the one that is stored then,
// and for one of an earlier version of this module, which has the mark only in its user. A database without a boolean type
// gives the column as a number or a text.
func TestTheRefusalUntilThePasswordChangeIsASetting(t *testing.T) {
	for _, column := range []struct {
		definition string
		isMarked   bool
	}{
		{"boolean DEFAULT true", true},
		{"boolean DEFAULT false", false},
		{"boolean", false}, // NULL
		{"bigint DEFAULT 1", true},
		{"bigint DEFAULT 0", false},
		{"text DEFAULT '1'", true},
		{"text DEFAULT '0'", false},
	} {
		for _, isOn := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, setting %t", column.definition, isOn), func(t *testing.T) {
				s, store := newPrivilegeRefresh(t, "'en'")
				if s.RefuseUntilPasswordChanged {
					t.Fatal("the setting is on by default")
				}
				s.RefuseUntilPasswordChanged = isOn
				execSQL(t, "ALTER TABLE %s.user ADD must_change_password "+column.definition)
				request := func(what string, isRefused bool, privileges ...string) {
					t.Helper()
					aepr, rec := signedInRequest(privileges...)
					err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
					status := http.StatusOK
					if isRefused {
						status = http.StatusForbidden
					}
					if err != nil || rec.Code != status || strings.Contains(rec.Body.String(), "PASSWORD_CHANGE_REQUIRED") != isRefused {
						t.Errorf("%s: error %v, status %d, answer %s, want %d", what, err, rec.Code, rec.Body.String(), status)
					}
				}
				isRefused := isOn && column.isMarked
				request("the reload", isRefused, refreshTestKept)
				request("the stored session", isRefused, refreshTestKept)
				request("an endpoint without a privilege", false)

				session := store.session(t)
				if session[sessionMustChangePassword] != column.isMarked {
					t.Errorf("%s of the session is %v, want %t", sessionMustChangePassword, session[sessionMustChangePassword], column.isMarked)
				}
				delete(session, sessionMustChangePassword)
				storeRefreshTestSession(t, store, session)
				request("a session of an earlier version", isRefused, refreshTestKept)
			})
		}
	}
}

func storeRefreshTestSession(t *testing.T, store *memoryStore, session utils.JSON) {
	t.Helper()
	text, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	store.values[refreshTestSessionKey] = string(text)
}

// With RefuseUntilPasswordChanged, a user's row that does not say whether the password must change gives no session and no
// access, and the error for the log names the column. Without the setting nothing changes.
func TestAMarkOfAPasswordChangeThatCannotBeRead(t *testing.T) {
	savedPack := api.OnE2EEPrekeyPack
	t.Cleanup(func() { api.OnE2EEPrekeyPack = savedPack })
	api.OnE2EEPrekeyPack = func(*api.DXAPIEndPointRequest, string, []byte, []byte, ...*lv.LV) (string, error) {
		return "00", nil
	}
	const unreadable = "ALTER TABLE %s.user ADD must_change_password text DEFAULT 'unknown'"
	check := func(t *testing.T, isOn bool, rec *httptest.ResponseRecorder, err error, reason string) {
		t.Helper()
		if !isOn {
			if err != nil || rec.Code != http.StatusOK {
				t.Errorf("without the setting: error %v, status %d, answer %s, want 200", err, rec.Code, rec.Body.String())
			}
			return
		}
		if err == nil || !strings.Contains(err.Error(), "must_change_password") {
			t.Errorf("the error does not name the column: %v", err)
		}
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), reason) {
			t.Errorf("status %d, answer %s, want 503 %s", rec.Code, rec.Body.String(), reason)
		}
	}
	for _, isOn := range []bool{false, true} {
		for name, change := range map[string]string{"no column": "", "a text that is no boolean": unreadable} {
			t.Run(fmt.Sprintf("the reload, %s, setting %t", name, isOn), func(t *testing.T) {
				s, _ := newPrivilegeRefresh(t, "'en'")
				s.RefuseUntilPasswordChanged = isOn
				if change != "" {
					execSQL(t, change)
				}
				aepr, rec := signedInRequest(refreshTestKept)
				err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
				check(t, isOn, rec, err, "SESSION_REFRESH_FAILED")
			})
		}
		t.Run(fmt.Sprintf("a stored session, setting %t", isOn), func(t *testing.T) {
			s, store := newPrivilegeRefresh(t, "'en'")
			s.RefuseUntilPasswordChanged = isOn
			session := store.session(t)
			session["privilege_version"] = 2
			session["user"].(utils.JSON)["must_change_password"] = "unknown"
			storeRefreshTestSession(t, store, session)
			aepr, rec := signedInRequest(refreshTestKept)
			err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
			check(t, isOn, rec, err, "SESSION_REFRESH_FAILED")
		})
		for _, handler := range signInHandlers() {
			t.Run(fmt.Sprintf("%s, setting %t", handler.name, isOn), func(t *testing.T) {
				s, _ := newPrivilegeRefresh(t, "'en'")
				s.RefuseUntilPasswordChanged = isOn
				s.OnAuthenticateUser = authenticateTestUser
				execSQL(t, unreadable)
				rec, err := handler.call(t, s)
				check(t, isOn, rec, err, handler.reason)
			})
		}
	}
}

// The mark comes from the user's row, also when OnAuthenticateUser gives a user without it.
func TestTheMarkOfAPasswordChangeDoesNotComeFromOnAuthenticateUser(t *testing.T) {
	savedPack := api.OnE2EEPrekeyPack
	t.Cleanup(func() { api.OnE2EEPrekeyPack = savedPack })
	api.OnE2EEPrekeyPack = func(*api.DXAPIEndPointRequest, string, []byte, []byte, ...*lv.LV) (string, error) {
		return "00", nil
	}
	for _, handler := range signInHandlers() {
		t.Run(handler.name, func(t *testing.T) {
			s, store := newPrivilegeRefresh(t, "'en'")
			s.OnAuthenticateUser = authenticateTestUser
			execSQL(t, "ALTER TABLE %s.user ADD must_change_password boolean DEFAULT true")
			if rec, err := handler.call(t, s); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("sign-in: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
			}
			var session utils.JSON
			if err := json.Unmarshal([]byte(store.values[store.lastWritten]), &session); err != nil {
				t.Fatal(err)
			}
			if session[sessionMustChangePassword] != true {
				t.Error("the session does not say that the user must change the password")
			}
		})
	}
}

// After a new password, a session that was made with the old one is over.
func TestANewPasswordEndsTheOtherSessionsOfTheUser(t *testing.T) {
	const oldPassword, newPassword = "a password of ann", "another password of ann"
	// own runs a password change of module/self for the signed-in client.
	own := func(t *testing.T, client exampleClient, change func(*api.DXAPIEndPointRequest) error, parameters map[string]string) {
		t.Helper()
		aepr, rec := signInRequest(parameters)
		if _, err := SessionKeyToSessionObject(aepr, client.bearer); err != nil {
			t.Fatal(err)
		}
		if err := change(aepr); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("the change: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
		}
	}
	for name, change := range map[string]func(t *testing.T, client exampleClient, annId int64){
		"SelfPasswordChange": func(t *testing.T, client exampleClient, _ int64) {
			preKey := newPreKeyClient(t, newPreKeyStore(t), false)
			own(t, client, (&DxmSelf{}).SelfPasswordChange, map[string]string{"i": preKey.index, "d": preKey.message(t, newPassword, oldPassword)})
		},
		"SelfPasswordChangeV2": func(t *testing.T, client exampleClient, _ int64) {
			own(t, client, (&DxmSelf{}).SelfPasswordChangeV2, map[string]string{"user_login_password_new": newPassword, "user_login_password_old": oldPassword})
		},
		"UserResetPassword": func(t *testing.T, _ exampleClient, annId int64) { resetPassword(t, annId) },
	} {
		t.Run(name, func(t *testing.T) {
			nobody, annId := exampleReader(t)
			stolen, _ := nobody.signIn("ann", oldPassword)
			ann, _ := nobody.signIn("ann", oldPassword)
			stolen.want(http.StatusOK, "/job/read", utils.JSON{"place": "north"})
			change(t, ann, annId)
			stolen.want(http.StatusUnauthorized, "/job/read", utils.JSON{"place": "north"})
			stolen.want(http.StatusUnauthorized, "/profile", nil)
		})
	}
}

// ownPasswordChange is SelfPasswordChangeV2 with the session of the client, and gives the status and the error.
func ownPasswordChange(t *testing.T, client exampleClient, passwordNew, passwordOld string) (int, error) {
	t.Helper()
	aepr, rec := signInRequest(map[string]string{"user_login_password_new": passwordNew, "user_login_password_old": passwordOld})
	if _, err := SessionKeyToSessionObject(aepr, client.bearer); err != nil {
		t.Fatal(err)
	}
	err := (&DxmSelf{}).SelfPasswordChangeV2(aepr)
	return rec.Code, err
}

// exampleSessionStore is the session store of startExampleService.
func exampleSessionStore() exampleStore {
	return user_management.ModuleUserManagement.SessionRedis.Connection.(exampleStore)
}

// The session that made the change goes on, and so does each session that is made with the new password. A change of the
// rights ends no session.
func TestANewPasswordKeepsTheSessionThatMadeIt(t *testing.T) {
	nobody, annId := exampleReader(t)
	job := utils.JSON{"place": "north"}
	ann, _ := nobody.signIn("ann", "a password of ann")
	user_management.ModuleUserManagement.IncrementUserPrivilegeVersion(t.Context(), annId)
	ann.want(http.StatusOK, "/job/read", job)
	if status, err := ownPasswordChange(t, ann, "another password of ann", "a password of ann"); err != nil || status != http.StatusOK {
		t.Fatalf("the change: error %v, status %d", err, status)
	}
	ann.want(http.StatusOK, "/job/read", job)
	again, _ := nobody.signIn("ann", "another password of ann")
	user_management.ModuleUserManagement.IncrementUserPrivilegeVersion(t.Context(), annId)
	ann.want(http.StatusOK, "/job/read", job)
	again.want(http.StatusOK, "/job/read", job)
	if status, err := ownPasswordChange(t, again, "a third password of ann", "another password of ann"); err != nil || status != http.StatusOK {
		t.Fatalf("the second change: error %v, status %d", err, status)
	}
	again.want(http.StatusOK, "/job/read", job)
	ann.want(http.StatusUnauthorized, "/job/read", job)
}

// A session of an earlier version of this module has no id of a password. The upgrade does not end it, and a new
// password does.
func TestASessionWithoutAPasswordIdEndsWithANewPassword(t *testing.T) {
	nobody, annId := exampleReader(t)
	job := utils.JSON{"place": "north"}
	ann, _ := nobody.signIn("ann", "a password of ann")
	forget := func() {
		t.Helper()
		store := exampleSessionStore()
		var session utils.JSON
		if err := json.Unmarshal([]byte(store.values[ann.bearer]), &session); err != nil {
			t.Fatal(err)
		}
		if _, ok := session[sessionPasswordId]; !ok {
			t.Fatalf("the session has no %s", sessionPasswordId)
		}
		delete(session, sessionPasswordId)
		text, err := json.Marshal(session)
		if err != nil {
			t.Fatal(err)
		}
		store.values[ann.bearer] = string(text)
	}
	forget()
	ann.want(http.StatusOK, "/job/read", job)

	// SelfLoginToken keeps such a session, and gives it the id
	aepr, rec := signInRequest(nil)
	if _, err := SessionKeyToSessionObject(aepr, ann.bearer); err != nil {
		t.Fatal(err)
	}
	s := &DxmSelf{GlobalStoreRedis: user_management.ModuleUserManagement.SessionRedis}
	if err := s.SelfLoginToken(aepr); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("SelfLoginToken: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
	}
	forget()
	resetPassword(t, annId)
	ann.want(http.StatusUnauthorized, "/job/read", job)
	if _, ok := exampleSessionStore().values[ann.bearer]; ok {
		t.Error("the session is still in the store")
	}
}

// SelfLoginToken gives no new session to a session that was made with an earlier password.
func TestSelfLoginTokenRefusesASessionOfAnEarlierPassword(t *testing.T) {
	nobody, annId := exampleReader(t)
	ann, _ := nobody.signIn("ann", "a password of ann")
	aepr, rec := signInRequest(nil)
	if _, err := SessionKeyToSessionObject(aepr, ann.bearer); err != nil {
		t.Fatal(err)
	}
	resetPassword(t, annId)
	s := &DxmSelf{GlobalStoreRedis: user_management.ModuleUserManagement.SessionRedis}
	if err := s.SelfLoginToken(aepr); err == nil || rec.Code != http.StatusUnauthorized {
		t.Errorf("error %v, status %d, want 401", err, rec.Code)
	}
	if _, ok := exampleSessionStore().values[ann.bearer]; ok {
		t.Error("the session is still in the store")
	}
}

// A sign-in that checked the old password just before the change gets no session.
func TestASignInWithTheOldPasswordDuringAChangeGetsNoSession(t *testing.T) {
	_, annId := exampleReader(t)
	store := exampleSessionStore()
	versionKey := "privilege_version:" + strconv.FormatInt(annId, 10)
	changed := false
	store.beforeGet = func(key string) {
		if key == versionKey && !changed {
			changed = true
			resetPassword(t, annId)
		}
	}
	aepr, rec := signInRequest(map[string]string{"user_login_id": "ann", "user_login_password": "a password of ann"})
	s := &DxmSelf{GlobalStoreRedis: user_management.ModuleUserManagement.SessionRedis}
	err := s.SelfLoginV2(aepr)
	if !changed {
		t.Fatal("the sign-in did not read the privilege version")
	}
	if err == nil || rec.Code != http.StatusUnauthorized {
		t.Errorf("error %v, status %d, answer %s, want 401", err, rec.Code, rec.Body.String())
	}
}

// failingRaise is an exampleStore whose INCR gives an error, from the call with the number from.
type failingRaise struct {
	exampleStore
	calls *int
	from  int
}

func (f failingRaise) Incr(ctx context.Context, key string) *goredis.IntCmd {
	if *f.calls++; *f.calls >= f.from {
		return goredis.NewIntResult(0, errors.New("fault detail 4711"))
	}
	return f.exampleStore.Incr(ctx, key)
}

// When the session store does not answer, the new password is not saved and the hook that sends it does not run. When it
// stops to answer after the commit, the answer says that the password is saved.
func TestANewPasswordIsRefusedWhenTheSessionsCannotEnd(t *testing.T) {
	nobody, annId := exampleReader(t)
	ann, _ := nobody.signIn("ann", "a password of ann")
	um := &user_management.ModuleUserManagement
	store := exampleSessionStore()
	sent := false
	um.OnUserResetPassword = func(*api.DXAPIEndPointRequest, *databases.DXDatabaseTx, utils.JSON, string) error {
		sent = true
		return nil
	}
	reset := func() error {
		aepr, _ := signInRequest(nil)
		aepr.ParameterValues["user_id"] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: annId}
		return um.UserResetPassword(aepr)
	}
	own := func() error {
		_, err := ownPasswordChange(t, ann, "another password of ann", "a password of ann")
		return err
	}
	passwordId := func() int64 {
		id, err := um.UserPasswordId(t.Context(), &log.Log, annId)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, c := range []struct {
		name    string
		do      func() error
		from    int
		reason  string
		isSaved bool
	}{
		{"own change, before the commit", own, 1, "ACCESS_CHANGE_NOT_SAVED", false},
		{"reset, before the commit", reset, 1, "ACCESS_CHANGE_NOT_SAVED", false},
		{"own change, after the commit", own, 2, "ACCESS_CHANGE_SAVED_SESSIONS_NOT_ENDED", true},
		{"reset, after the commit", reset, 2, "ACCESS_CHANGE_SAVED_SESSIONS_NOT_ENDED", true},
	} {
		sent = false
		before := passwordId()
		um.SessionRedis.Connection = failingRaise{store, new(int), c.from}
		err := c.do()
		um.SessionRedis.Connection = store
		var answer *api.DXAPIError
		if !errors.As(err, &answer) || answer.StatusCode != http.StatusServiceUnavailable || answer.Code != c.reason {
			t.Errorf("%s: error %v, want 503 %s", c.name, err, c.reason)
		} else if strings.Contains(answer.Error(), "4711") || !strings.Contains(err.Error(), "4711") {
			t.Errorf("%s: the cause must be in the error for the log and not in the answer: %v", c.name, err)
		}
		if isSaved := passwordId() != before; isSaved != c.isSaved {
			t.Errorf("%s: a new password is saved: %v, want %v", c.name, isSaved, c.isSaved)
		}
		if sent && !c.isSaved {
			t.Errorf("%s: the password was sent", c.name)
		}
	}
}
