package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it. The tests with the sign-in
// itself are in module/oidc_sign_in/store_db_test.go.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/utils"
)

const testObjectId = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

// identityStore is guardStore with two providers: 1 GOOGLE, 2 MICROSOFT.
func identityStore(t *testing.T) *schemaStore {
	t.Helper()
	s := guardStore(t)
	s.exec(`INSERT INTO user_management.user_identity_provider (nameid, name, issuer_address, user_claim_name, organization_claim_name) VALUES
		('GOOGLE', 'Google', 'https://google.example.test', 'sub', 'hd'), ('MICROSOFT', 'Microsoft 365', 'https://microsoft.example.test', 'oid', 'tid')`)
	return s
}

// answerOf is answer for a request of the user callerId, who is also the user of the audit columns.
func (s *schemaStore) answerOf(callerId int64, h handler, params map[string]any) (int, string) {
	s.t.Helper()
	aepr, rec := organizationRequest(rootOrganizationId, params)
	aepr.LocalData["user_id"] = callerId
	aepr.CurrentUser.Id, aepr.CurrentUser.LoginId = text(callerId), "caller"+text(callerId)
	status, body, _ := s.answer(aepr, func() (int, string) { return rec.Code, rec.Body.String() }, h)
	return status, body
}

func (s *schemaStore) answers(what string, h handler, params map[string]any, status int, reason string) {
	s.t.Helper()
	got, body := s.answerOf(2, h, params)
	s.wantAnswer(what, got, body, status, reason)
}

func linkOf(userId int64, provider, providerUserId string) map[string]any {
	return map[string]any{"user_id": userId, "provider": provider, "provider_user_id": providerUserId}
}

const countIdentities = `SELECT count(*) FROM user_management.user_identity`

func withoutPassword(loginId string, more map[string]any) map[string]any {
	params := userParameters(loginId, more)
	delete(params, "password")
	return params
}

func TestPostgresUserCreateWithoutPassword(t *testing.T) {
	s := guardStore(t)
	const passwords = `SELECT count(*) FROM user_management.user_password w JOIN user_management.user u ON u.id = w.user_id WHERE u.loginid = $1`
	var given []string
	formatChecks := 0
	s.um.OnUserAfterCreate = func(_ *api.DXAPIEndPointRequest, _ *databases.DXDatabaseTx, user utils.JSON, password string) error {
		given = append(given, user["loginid"].(string)+"="+password)
		return nil
	}
	s.um.OnUserFormatPasswordValidation = func(string) error { formatChecks++; return nil }

	s.answers("with a role", s.um.UserCreateWithoutPassword, withoutPassword("ana", map[string]any{"organization_id": int64(1), "role_id": int64(2)}), http.StatusOK, "uid")
	s.answers("a password that is sent", s.um.UserCreateWithoutPassword, userParameters("budi", nil), http.StatusOK, "uid")
	for _, loginId := range []string{"ana", "budi"} {
		s.want("0", passwords, loginId)
	}
	s.want("ACTIVE ana@example.com 2 2", `SELECT concat_ws(' ', u.status, u.email, m.role_id, u.created_by_user_id)
		FROM user_management.user u JOIN user_management.user_role_membership m ON m.user_id = u.id WHERE u.loginid = 'ana'`)
	s.want("1", `SELECT count(*) FROM user_management.user_organization_membership m JOIN user_management.user u ON u.id = m.user_id WHERE u.loginid = 'ana'`)
	if formatChecks != 0 {
		t.Errorf("the format of a password was checked %d times, and there is none", formatChecks)
	}
	s.answers("the same loginid", s.um.UserCreateWithoutPassword, withoutPassword("ana", nil), http.StatusBadRequest, "USER_ALREADY_EXISTS")

	if _, err := s.as(2, s.um.UserResetPassword, map[string]any{"user_id": s.id(`SELECT id FROM user_management.user WHERE loginid = 'budi'`)}); err != nil {
		t.Errorf("UserResetPassword of a user without a password: %v", err)
	}
	s.want("1", passwords, "budi")

	// UserCreateV2 is as before: it needs the parameter, and an empty password is a password
	s.answers("UserCreateV2 without a password", s.um.UserCreateV2, withoutPassword("cici", nil), http.StatusBadRequest, "PASSWORD_MISSING")
	s.want("0", `SELECT count(*) FROM user_management.user WHERE loginid = 'cici'`)
	s.answers("UserCreateV2", s.um.UserCreateV2, userParameters("dedi", nil), http.StatusOK, "uid")
	s.answers("UserCreateV2 with an empty password", s.um.UserCreateV2, userParameters("euis", map[string]any{"password": ""}), http.StatusOK, "uid")
	for _, loginId := range []string{"dedi", "euis"} {
		s.want("1", passwords, loginId)
	}
	if formatChecks != 2 {
		t.Errorf("UserCreateV2 checked the format of a password %d times, want 2", formatChecks)
	}
	if got, want := strings.Join(given, " "), "ana= budi= dedi=correct horse euis="; got != want {
		t.Errorf("OnUserAfterCreate got %q, want %q", got, want)
	}

	// The role of the new user has the rule of the other handlers
	s.um.CallerMustHoldGivenPrivileges = true
	params := withoutPassword("fani", map[string]any{"organization_id": int64(1), "role_id": int64(3)})
	s.guarded("a role with a privilege more than the caller", 1, s.um.UserCreateWithoutPassword, params, http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
	s.want("0", `SELECT count(*) FROM user_management.user WHERE loginid = 'fani'`)
	s.allowed("a role the caller has", 3, s.um.UserCreateWithoutPassword, params)
}

// A service without a password key can make users.
func TestPostgresUserCreateWithoutPasswordNeedsNoKey(t *testing.T) {
	s := newSchemaStore(t, nil, "")
	s.fill()
	s.answers("without a key", s.um.UserCreateWithoutPassword, withoutPassword("ana", nil), http.StatusOK, "uid")
	s.want("0", `SELECT count(*) FROM user_management.user_password`)
}

func TestPostgresUserIdentityCreateStoresTheLink(t *testing.T) {
	s := identityStore(t)
	const link = `SELECT concat_ws('|', user_id, user_identity_provider_id, provider_user_id, coalesce(provider_organization, 'NULL'), is_deleted,
		created_by_user_id, created_by_user_nameid, last_modified_by_user_id) FROM user_management.user_identity WHERE user_id = $1 AND user_identity_provider_id = $2`

	params := linkOf(4, "GOOGLE", "s-4")
	params["provider_organization"] = "example.test"
	_, body := s.answerOf(2, s.um.UserIdentityCreate, params)
	s.want("4|1|s-4|example.test|f|2|caller2|2", link, 4, 1)
	if uid := s.text(`SELECT uid FROM user_management.user_identity`); !strings.Contains(body, `"uid":"`+uid+`"`) {
		t.Errorf("the answer %s does not have the uid %s of the link", body, uid)
	}

	// The same user at another provider, and no organization in three ways
	s.answers("Microsoft 365", s.um.UserIdentityCreate, linkOf(4, "MICROSOFT", testObjectId), http.StatusOK, "uid")
	s.want("4|2|"+testObjectId+"|NULL|f|2|caller2|2", link, 4, 2)
	for userId, organization := range map[int64]any{1: "", 2: "  ", 3: nil} {
		params := linkOf(userId, "GOOGLE", "s-"+text(userId))
		params["provider_organization"] = organization
		s.answers("no organization", s.um.UserIdentityCreate, params, http.StatusOK, "uid")
		s.want("1", `SELECT count(*) FROM user_management.user_identity WHERE user_id = $1 AND provider_organization IS NULL`, userId)
	}
}

func TestPostgresUserIdentityCreateRefusals(t *testing.T) {
	s := identityStore(t)
	refused := func(what string, params map[string]any, status int, reason string) {
		t.Helper()
		before := s.text(countIdentities)
		s.answers(what, s.um.UserIdentityCreate, params, status, reason)
		s.want(before, countIdentities)
	}
	without := func(name string) map[string]any {
		params := linkOf(4, "GOOGLE", "s-4")
		delete(params, name)
		return params
	}
	refused("no user", without("user_id"), http.StatusBadRequest, "USER_ID_MISSING")
	refused("no provider", without("provider"), http.StatusBadRequest, "PROVIDER_MISSING")
	refused("a blank provider", linkOf(4, " ", "s-4"), http.StatusBadRequest, "PROVIDER_MISSING")
	refused("no account", without("provider_user_id"), http.StatusBadRequest, "PROVIDER_USER_ID_MISSING")
	refused("an empty account", linkOf(4, "GOOGLE", ""), http.StatusBadRequest, "PROVIDER_USER_ID_MISSING")
	for _, account := range []string{" s-4", "s-4\n", " "} {
		refused("a space around the account", linkOf(4, "GOOGLE", account), http.StatusBadRequest, "INVALID_PROVIDER_USER_ID")
	}
	refused("256 bytes", linkOf(4, "GOOGLE", strings.Repeat("s", 256)), http.StatusBadRequest, "INVALID_PROVIDER_USER_ID")
	for _, account := range []string{"s-4", strings.ToUpper(testObjectId), strings.ReplaceAll(testObjectId, "-", ""), "{" + testObjectId + "}", "00000000-0000-0000-0000-000000000000"} {
		refused("not an object id", linkOf(4, "MICROSOFT", account), http.StatusBadRequest, "INVALID_PROVIDER_USER_ID")
	}

	refused("no such user", linkOf(99, "GOOGLE", "s-4"), http.StatusNotFound, "USER_NOT_FOUND")
	refused("no such provider", linkOf(4, "google", "s-4"), http.StatusNotFound, "USER_IDENTITY_PROVIDER_NOT_FOUND")
	s.exec(`UPDATE user_management.user SET is_deleted = true WHERE id = 4`)
	refused("a deleted user", linkOf(4, "GOOGLE", "s-4"), http.StatusNotFound, "USER_NOT_FOUND")
	s.exec(`UPDATE user_management.user SET is_deleted = false WHERE id = 4`)
	s.exec(`UPDATE user_management.user_identity_provider SET is_deleted = true WHERE id = 1`)
	refused("a deleted provider", linkOf(4, "GOOGLE", "s-4"), http.StatusNotFound, "USER_IDENTITY_PROVIDER_NOT_FOUND")
	s.exec(`UPDATE user_management.user_identity_provider SET is_deleted = false WHERE id = 1`)

	s.answers("255 bytes", s.um.UserIdentityCreate, linkOf(3, "GOOGLE", strings.Repeat("s", 255)), http.StatusOK, "uid")
	s.answers("the link", s.um.UserIdentityCreate, linkOf(4, "GOOGLE", "s-4"), http.StatusOK, "uid")
	refused("the same link again", linkOf(4, "GOOGLE", "s-4"), http.StatusConflict, ReasonUserIdentityExists)
	refused("a second account of the user", linkOf(4, "GOOGLE", "s-5"), http.StatusConflict, ReasonUserIdentityExists)
	refused("the account of another user", linkOf(1, "GOOGLE", "s-4"), http.StatusConflict, ReasonIdentityOfAnotherUser)
}

// Another transaction gives the account to another user after the checks: the unique index stops the second link.
func TestPostgresUserIdentityCreateMeetsALinkOfAnotherUserAtTheSameTime(t *testing.T) {
	s := identityStore(t)
	tx, err := s.d.Connection.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec(`INSERT INTO user_management.user_identity (user_id, user_identity_provider_id, provider_user_id) VALUES (3, 1, 's-1')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.as(2, s.um.UserIdentityCreate, linkOf(4, "GOOGLE", "s-1")); done <- err }()
	s.waitForLocks("1")
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "the second link", <-done, http.StatusConflict, ReasonIdentityOfAnotherUser)
	s.want("3", `SELECT string_agg(user_id::text, ' ') FROM user_management.user_identity`)
}

func TestPostgresCallerMustHoldTheRightsOfALinkedUser(t *testing.T) {
	s := identityStore(t)
	add := s.um.UserIdentityCreate
	remove := func() { s.exec(`DELETE FROM user_management.user_identity`) }

	s.allowed("rule off", 1, add, linkOf(2, "GOOGLE", "s-2"))
	remove()
	s.um.CallerMustHoldGivenPrivileges = true
	refused := func(what string, callerId, userId int64) string {
		t.Helper()
		text := s.guarded(what, callerId, add, linkOf(userId, "GOOGLE", "s-1"), http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
		s.want("0", countIdentities)
		return text
	}
	if text := refused("a user with more rights", 1, 3); !strings.Contains(text, "ORDER.APPROVE") || strings.Contains(text, "choose a role") {
		t.Errorf("the answer must name the missing privilege and no step about a role: %s", text)
	}
	refused("an administrator", 3, 2)
	refused("no user in the session", 0, 1)
	// A suspended user can be active again, with the same link
	s.exec(`UPDATE user_management.user SET status = 'SUSPENDED' WHERE id = 2`)
	refused("a suspended administrator", 3, 2)
	s.exec(`UPDATE user_management.user SET status = 'ACTIVE' WHERE id = 2`)

	for _, c := range []struct{ callerId, userId int64 }{{1, 4}, {3, 1}, {3, 3}, {2, 3}, {2, 2}} {
		s.allowed("a user without more rights", c.callerId, add, linkOf(c.userId, "GOOGLE", "s-1"))
		remove()
	}
}

func TestPostgresUserIdentitySoftDelete(t *testing.T) {
	s := identityStore(t)
	remove := s.um.UserIdentitySoftDelete
	key := map[string]any{"user_id": int64(4), "provider": "GOOGLE"}
	const removed = `SELECT string_agg(is_deleted::text, ' ' ORDER BY id) FROM user_management.user_identity WHERE user_id = 4`

	s.answers("no user", remove, map[string]any{"provider": "GOOGLE"}, http.StatusBadRequest, "USER_ID_MISSING")
	s.answers("no provider", remove, map[string]any{"user_id": int64(4)}, http.StatusBadRequest, "PROVIDER_MISSING")
	s.answers("no such user", remove, map[string]any{"user_id": int64(99), "provider": "GOOGLE"}, http.StatusNotFound, "USER_NOT_FOUND")
	s.answers("no such provider", remove, map[string]any{"user_id": int64(4), "provider": "NONE"}, http.StatusNotFound, "USER_IDENTITY_PROVIDER_NOT_FOUND")
	s.answers("no link", remove, key, http.StatusNotFound, "USER_IDENTITY_NOT_FOUND")

	// The links of another user and at another provider stay
	s.allowed("another user", 2, s.um.UserIdentityCreate, linkOf(3, "GOOGLE", "s-3"))
	s.allowed("another provider", 2, s.um.UserIdentityCreate, linkOf(4, "MICROSOFT", testObjectId))
	s.answers("the link", s.um.UserIdentityCreate, linkOf(4, "GOOGLE", "s-4"), http.StatusOK, "uid")
	status, body := s.answerOf(3, remove, key)
	s.wantAnswer("remove", status, body, http.StatusOK, s.text(`SELECT uid FROM user_management.user_identity WHERE provider_user_id = 's-4'`))
	s.want("false true", removed)
	s.want("false", `SELECT is_deleted::text FROM user_management.user_identity WHERE user_id = 3`)
	s.want("2 3 caller3 s-4", `SELECT concat_ws(' ', created_by_user_id, last_modified_by_user_id, last_modified_by_user_nameid, provider_user_id)
		FROM user_management.user_identity WHERE is_deleted`)
	s.answers("again", remove, key, http.StatusNotFound, "USER_IDENTITY_NOT_FOUND")

	// The link can be added again: a new row, and the removed one stays
	s.answers("add again", s.um.UserIdentityCreate, linkOf(4, "GOOGLE", "s-4"), http.StatusOK, "uid")
	s.want("false true false", removed)

	// A deleted user and a deleted provider do not stop it
	s.exec(`UPDATE user_management.user SET is_deleted = true, status = 'DELETED' WHERE id = 4`)
	s.exec(`UPDATE user_management.user_identity_provider SET is_deleted = true WHERE id = 1`)
	s.answers("a deleted user and provider", remove, key, http.StatusOK, "uid")
	s.want("false true true", removed)

	// The table lets a user have two links at a provider: both go
	s.exec(`INSERT INTO user_management.user_identity (user_id, user_identity_provider_id, provider_user_id) VALUES (4, 1, 's-6'), (4, 1, 's-7')`)
	s.answers("two links", remove, key, http.StatusOK, "uid")
	s.want("false true true true true", removed)
}
