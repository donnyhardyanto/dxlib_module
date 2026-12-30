package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it (see
// user_management_rehash_pg_test.go).

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/tealeg/xlsx"
)

// answer runs a handler and gives the status and the body that the client gets, and the error. An error of the handler
// is answered with the two functions that the route handler of dxlib uses for it. A panic is a failure of the test.
func (s *schemaStore) answer(aepr *api.DXAPIEndPointRequest, body func() (int, string), h handler) (status int, text string, err error) {
	s.t.Helper()
	defer func() {
		if r := recover(); r != nil {
			s.t.Errorf("the handler panics: %v", r)
			status, text, err = 0, "", fmt.Errorf("panic: %v", r)
		}
	}()
	if err = h(aepr); err != nil {
		var domainErr api.DXAPIDomainError
		if errors.As(err, &domainErr) {
			aepr.WriteResponseAsDomainError(domainErr)
		} else {
			aepr.WriteResponseAsInternalServerError("EXECUTE_ERROR", err)
		}
	}
	status, text = body()
	return status, text, err
}

// send is answer for a request of the root organization with these parameters.
func (s *schemaStore) send(h handler, params map[string]any) (int, string, error) {
	s.t.Helper()
	aepr, rec := organizationRequest(rootOrganizationId, params)
	return s.answer(aepr, func() (int, string) { return rec.Code, rec.Body.String() }, h)
}

// sendFile is answer for an upload of a file.
func (s *schemaStore) sendFile(h handler, contentType string, file []byte) (int, string, error) {
	s.t.Helper()
	aepr, rec := organizationRequest(rootOrganizationId, nil)
	aepr.LocalData["user_id"] = int64(1)
	aepr.EffectiveRequestHeader = map[string]string{"Content-Type": contentType}
	aepr.Request.Body = io.NopCloser(bytes.NewReader(file))
	return s.answer(aepr, func() (int, string) { return rec.Code, rec.Body.String() }, h)
}

// The checks of an organization edit look for parent_id, parent_uid and status. The database takes a column name in any
// letter case, so a name in capitals must not go around them.
func TestPostgresOrganizationEditChecksANameInCapitals(t *testing.T) {
	um, d, schema := newOrganizationScopeStore(t)
	for _, c := range []struct {
		name   string
		caller int64
		do     handler
		params map[string]any
	}{
		{"by id: under an organization outside the scope", 2, um.OrganizationEdit, map[string]any{"id": int64(3), "new": utils.JSON{"PARENT_ID": float64(5)}}},
		{"by id: under its own descendant", 1, um.OrganizationEdit, map[string]any{"id": int64(2), "new": utils.JSON{"Parent_Id": float64(4)}}},
		{"by uid: under an organization outside the scope", 2, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a-child", "new": utils.JSON{"PARENT_ID": float64(5)}}},
		{"by uid: beside a parent_uid that is allowed", 2, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a-child", "new": utils.JSON{"parent_uid": "uid-a", "PARENT_ID": float64(5)}}},
		{"by id: a quoted name", 1, um.OrganizationEdit, map[string]any{"id": int64(2), "new": utils.JSON{`"parent_id"`: float64(4)}}},
		{"by id: a name with a space", 1, um.OrganizationEdit, map[string]any{"id": int64(2), "new": utils.JSON{"parent_id ": float64(4)}}},
		{"by id: two columns in one name", 1, um.OrganizationEdit, map[string]any{"id": int64(2), "new": utils.JSON{"name = 'x', parent_id": float64(4)}}},
		{"by id: a quoted name without a value", 1, um.OrganizationEdit, map[string]any{"id": int64(2), "new": utils.JSON{`"parent_id"`: nil}}},
		{"by id: the table name in front", 2, um.OrganizationEdit, map[string]any{"id": int64(3), "new": utils.JSON{"organization.parent_id": float64(5)}}},
		{"by uid: the table name in front", 2, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a-child", "new": utils.JSON{"Organization.Parent_Id": float64(5)}}},
		{"by uid: the table name in front of the status", 1, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-b", "new": utils.JSON{"organization.status": "SUSPENDED"}}},
		{"by uid: a quoted status", 1, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-b", "new": utils.JSON{`"status"`: "SUSPENDED"}}},
		{"by uid: the status", 1, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-b", "new": utils.JSON{"STATUS": "SUSPENDED"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			aepr, _ := organizationRequest(c.caller, c.params)
			_ = c.do(aepr)
			for id, parent := range map[int64]int64{2: 1, 3: 2, 5: 1} {
				if got := organizationColumn(t, d, schema, id, "parent_id"); got != parent {
					t.Errorf("organization %d has parent %v, want %d", id, got, parent)
				}
			}
			if got := organizationColumn(t, d, schema, 5, "status"); got != "ACTIVE" {
				t.Errorf("organization 5 has status %v, want ACTIVE", got)
			}
			if _, err := d.Connection.Exec(`UPDATE ` + schema + `.organization SET status = 'ACTIVE',
				parent_id = CASE id WHEN 2 THEN 1 WHEN 3 THEN 2 WHEN 5 THEN 1 ELSE parent_id END`); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A parent that is allowed is saved, also when the table name is in front of the column.
func TestPostgresOrganizationEditSavesANameWithTheTable(t *testing.T) {
	um, d, schema := newOrganizationScopeStore(t)
	for _, c := range []struct {
		name   string
		do     handler
		params map[string]any
		parent int64
	}{
		{"by id", um.OrganizationEdit, map[string]any{"id": int64(5), "new": utils.JSON{"organization.parent_id": float64(2)}}, 2},
		{"by uid", um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-b", "new": utils.JSON{"organization.parent_id": float64(3)}}, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			aepr, rec := organizationRequest(1, c.params)
			if err := c.do(aepr); err != nil || rec.Code != http.StatusOK {
				t.Errorf("error %v, answer %d %s, want 200", err, rec.Code, rec.Body.String())
			}
			if got := organizationColumn(t, d, schema, 5, "parent_id"); got != c.parent {
				t.Errorf("organization 5 has parent %v, want %d", got, c.parent)
			}
		})
	}
}

// DoUserEdit treats membership_number, identity_number and loginid_sync_to in a way of their own, in any letter case.
func TestPostgresUserEditKnowsANameInCapitals(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	s.exec(`UPDATE user_management.user SET email = 'first@example.com', identity_number = '123' WHERE id = 1`)
	s.exec(`INSERT INTO user_management.user_organization_membership (user_id, organization_id, membership_number) VALUES (1, 1, 'M-1')`)
	for _, c := range []struct{ name, value, want, query string }{
		{"MEMBERSHIP_NUMBER", "M-2", "M-2", `SELECT membership_number FROM user_management.user_organization_membership WHERE user_id = 1`},
		{"IDENTITY_NUMBER", "", "<null>", `SELECT identity_number FROM user_management.user WHERE id = 1`},
		{"LOGINID_SYNC_TO", string(DXMUserLoginIdSyncToEmail), "first@example.com", `SELECT loginid FROM user_management.user WHERE id = 1`},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &schemaStore{t, s.um, s.d}
			status, body, _ := s.send(s.um.UserEdit, map[string]any{"id": int64(1), "new": utils.JSON{c.name: c.value}})
			if status != http.StatusOK {
				t.Errorf("answer %d %s, want 200", status, body)
			}
			s.want(c.want, c.query)
		})
	}
}

// A deleted user comes back with UserUndelete.
func TestPostgresUserUndelete(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	s.exec(`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id) VALUES (1, 1, 2)`)
	const state = `SELECT status || ' ' || is_deleted FROM user_management.user WHERE id = 1`
	s.exec(`UPDATE user_management.user SET status = 'DELETED', is_deleted = true WHERE id = 1`)
	if status, body, _ := s.send(s.um.UserUndelete, map[string]any{"id": int64(1)}); status != http.StatusOK {
		t.Errorf("answer %d %s, want 200", status, body)
	}
	s.want("ACTIVE false", state)
	s.want("1", `SELECT count(*) FROM user_management.user_role_membership WHERE user_id = 1 AND NOT is_deleted`)

	status, body, _ := s.send(s.um.UserUndelete, map[string]any{"id": int64(99)})
	s.wantAnswer("a user that is not there", status, body, http.StatusNotFound, "USER_NOT_FOUND")
	if _, _, err := s.send(s.um.UserUndelete, map[string]any{"id": int64(1)}); err == nil || !strings.Contains(err.Error(), "USER_IS_NOT_DELETED") {
		t.Errorf("a user that is not deleted: error %v, want USER_IS_NOT_DELETED", err)
	}
}

// An endpoint of a consumer may leave out a parameter that it does not use. The handler answers, and does not panic.
func TestPostgresCreateWithoutAParameter(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	without := func(params map[string]any, names ...string) map[string]any {
		for _, name := range names {
			delete(params, name)
		}
		return params
	}
	optional := []string{"attribute", "identity_number", "identity_type", "gender", "address_on_identity_card", "membership_number"}
	inRoot := func(loginId string) map[string]any {
		return userParameters(loginId, map[string]any{"organization_id": int64(1), "role_id": int64(1), "membership_number": nil})
	}

	_, more := newUserCreatePreKey(t, s.um)
	if status, body, _ := s.send(s.um.UserCreate, without(userParameters("ana", more), optional...)); status != http.StatusOK {
		t.Errorf("UserCreate without the optional parameters: answer %d %s, want 200", status, body)
	}
	if status, body, _ := s.send(s.um.UserCreateV2, without(inRoot("budi"), optional...)); status != http.StatusOK {
		t.Errorf("UserCreateV2 without the optional parameters: answer %d %s, want 200", status, body)
	}
	s.want("2", `SELECT count(*) FROM user_management.user WHERE id > 1`)

	for name, reason := range map[string]string{"organization_id": "ORGANIZATION_ID_MISSING", "role_id": "ROLE_ID_MISSING"} {
		_, more = newUserCreatePreKey(t, s.um)
		status, body, _ := s.send(s.um.UserCreate, without(userParameters("citra", more), name))
		s.wantAnswer("UserCreate without "+name, status, body, http.StatusBadRequest, reason)
	}
	// UserCreateV2 makes a user with no organization when there is no organization_id
	status, body, _ := s.send(s.um.UserCreateV2, without(inRoot("citra"), "role_id"))
	s.wantAnswer("UserCreateV2 without role_id", status, body, http.StatusBadRequest, "ROLE_ID_MISSING_WHEN_ORGANIZATION_ID_PROVIDED")
	status, body, _ = s.send(s.um.UserCreateV2, without(inRoot("citra"), "password"))
	s.wantAnswer("UserCreateV2 without password", status, body, http.StatusBadRequest, "PASSWORD_MISSING")
	s.want("0", `SELECT count(*) FROM user_management.user WHERE loginid = 'citra'`)

	if status, body, _ := s.send(s.um.PrivilegeCreate, map[string]any{"nameid": "ORDER.CLOSE", "name": "Close orders"}); status != http.StatusOK {
		t.Errorf("PrivilegeCreate without description: answer %d %s, want 200", status, body)
	}
	s.want("1", `SELECT count(*) FROM user_management.privilege WHERE nameid = 'ORDER.CLOSE'`)
}

// A database that does not answer the question is not an organization or a role that is not there.
func TestPostgresUserCreateSaysWhenTheDatabaseFails(t *testing.T) {
	for _, c := range []struct{ view, table, reason string }{
		{"v_organization", "organization", "ORGANIZATION_NOT_FOUND"},
		{"v_role", "role", "ROLE_NOT_FOUND"},
	} {
		t.Run(c.view, func(t *testing.T) {
			s := newSchemaStore(t, passwordKey(t), "")
			s.fill()
			_, more := newUserCreatePreKey(t, s.um)
			more["organization_id"], more["role_id"] = int64(1), int64(99)
			if c.table == "organization" {
				more["organization_id"], more["role_id"] = int64(99), int64(1)
			}
			for name, h := range map[string]handler{"UserCreate": s.um.UserCreate, "UserCreateV2": s.um.UserCreateV2} {
				status, body, _ := s.send(h, userParameters("ana", more))
				s.wantAnswer(name+" with an id that is not there", status, body, http.StatusBadRequest, c.reason)
			}
			s.exec(`DROP VIEW user_management.` + c.view + ` CASCADE`)
			more["organization_id"], more["role_id"] = int64(1), int64(1)
			for name, h := range map[string]handler{"UserCreate": s.um.UserCreate, "UserCreateV2": s.um.UserCreateV2} {
				status, body, err := s.send(h, userParameters("ana", more))
				if status != http.StatusInternalServerError {
					t.Errorf("%s: answer %d %s, want 500", name, status, body)
				}
				if err == nil || !strings.Contains(err.Error(), c.view) {
					t.Errorf("%s: the error does not hold the cause: %v", name, err)
				}
			}
		})
	}
}

// A column without a name in the header line of a CSV file is left out, and the columns after it keep their names.
func TestPostgresBulkCSVWithAnEmptyHeader(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	status, body, _ := s.sendFile(s.um.UserCreateBulk, "text/csv", []byte(
		"loginid;;email;fullname;phonenumber;organization_id;role_id;\n"+
			"ana;note;ana@example.com;Ana;0800;2;2;\n"))
	if status != http.StatusOK {
		t.Errorf("users: answer %d %s, want 200", status, body)
	}
	s.want("1", `SELECT count(*) FROM user_management.user WHERE loginid = 'ana' AND email = 'ana@example.com' AND fullname = 'Ana' AND phonenumber = '0800'`)

	status, body, _ = s.sendFile(s.um.OrganizationCreateBulk, "text/csv", []byte(
		"code;;name;type;parent_id;\neast;note;East;UNIT;1;\n"))
	if status != http.StatusOK {
		t.Errorf("organizations: answer %d %s, want 200", status, body)
	}
	s.want("1", `SELECT count(*) FROM user_management.organization WHERE code = 'east' AND name = 'East'`)
}

// An empty CSV file is answered with the reason, with no format mark in it.
func TestPostgresBulkCSVWithoutAHeader(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	for name, h := range map[string]handler{"users": s.um.UserCreateBulk, "organizations": s.um.OrganizationCreateBulk} {
		status, body, err := s.sendFile(h, "text/csv", nil)
		s.wantAnswer(name, status, body, http.StatusUnprocessableEntity, "FAILED_TO_READ_CSV_HEADERS")
		if strings.Contains(body, "%s") || err == nil || !strings.Contains(err.Error(), "FAILED_TO_READ_CSV_HEADERS") || !strings.Contains(err.Error(), "EOF") {
			t.Errorf("%s: answer %s, error %v, want FAILED_TO_READ_CSV_HEADERS with the cause EOF", name, body, err)
		}
	}
}

// An id with a fraction in an XLSX file is refused. It is not the id of another row.
func TestPostgresBulkXLSXRefusesAnIdWithAFraction(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	for _, c := range []struct {
		organizationId, roleId float64
		column                 string
	}{{1.7, 1, "organization_id"}, {1, 2.7, "role_id"}} {
		t.Run(c.column, func(t *testing.T) {
			s := &schemaStore{t, s.um, s.d}
			file := xlsx.NewFile()
			sheet, err := file.AddSheet("users")
			if err != nil {
				t.Fatal(err)
			}
			header, row := sheet.AddRow(), sheet.AddRow()
			for _, name := range []string{"loginid", "email", "fullname", "phonenumber", "organization_id", "role_id"} {
				header.AddCell().SetString(name)
			}
			for _, value := range []string{"ana", "ana@example.com", "Ana", "0800"} {
				row.AddCell().SetString(value)
			}
			row.AddCell().SetFloat(c.organizationId)
			row.AddCell().SetFloat(c.roleId)
			var buf bytes.Buffer
			if err = file.Write(&buf); err != nil {
				t.Fatal(err)
			}
			status, body, err := s.sendFile(s.um.UserCreateBulk, "application/vnd.ms-excel", buf.Bytes())
			if status != http.StatusUnprocessableEntity || err == nil || !strings.Contains(err.Error(), c.column) {
				t.Errorf("answer %d %s, error %v, want 422 that names %s", status, body, err, c.column)
			}
			s.want("0", `SELECT count(*) FROM user_management.user WHERE loginid = 'ana'`)
			s.exec(`TRUNCATE user_management.user RESTART IDENTITY CASCADE`)
			s.exec(`INSERT INTO user_management.user (loginid) VALUES ('first')`)
		})
	}
}

// A user cannot get a deleted organization or a deleted role, from a request or from a file.
func TestPostgresNoNewUserInADeletedOrganizationOrRole(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	s.exec(`INSERT INTO user_management.organization (code, name, type, parent_id, is_deleted) VALUES ('gone', 'Gone', 'UNIT', 1, true)`)
	s.exec(`INSERT INTO user_management.role (nameid, name, is_deleted) VALUES ('GONE', 'Gone', true)`)
	for _, c := range []struct {
		reason                 string
		organizationId, roleId int64
	}{{"ORGANIZATION_NOT_FOUND", 3, 1}, {"ROLE_NOT_FOUND", 1, 3}} {
		t.Run(c.reason, func(t *testing.T) {
			s := &schemaStore{t, s.um, s.d}
			_, more := newUserCreatePreKey(t, s.um)
			more["organization_id"], more["role_id"] = c.organizationId, c.roleId
			for name, h := range map[string]handler{"UserCreate": s.um.UserCreate, "UserCreateV2": s.um.UserCreateV2} {
				status, body, _ := s.send(h, userParameters("by-"+name, more))
				s.wantAnswer(name, status, body, http.StatusBadRequest, c.reason)
			}
			status, body, _ := s.sendFile(s.um.UserCreateBulk, "text/csv", []byte(fmt.Sprintf(
				"loginid;email;fullname;phonenumber;organization_id;role_id\nby-file;b@example.com;B;0800;%d;%d\n", c.organizationId, c.roleId)))
			s.wantAnswer("UserCreateBulk", status, body, http.StatusUnprocessableEntity, c.reason)
			s.want("0", `SELECT count(*) FROM user_management.user WHERE id > 1`)
			s.exec(`DELETE FROM user_management.user_password; DELETE FROM user_management.user_role_membership;
				DELETE FROM user_management.user_organization_membership; DELETE FROM user_management.user WHERE id > 1`)
		})
	}
}

// A deleted role is not given to a user, and is not the parent of a role.
func TestPostgresADeletedRoleIsNotGiven(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	s.exec(`INSERT INTO user_management.role (nameid, name, is_deleted) VALUES ('GONE', 'Gone', true)`)
	s.exec(`INSERT INTO user_management.organization_role (organization_id, role_id) VALUES (1, 3)`)
	uid := func(id int64) string { return s.text(`SELECT uid FROM user_management.role WHERE id = $1`, id) }

	status, body, _ := s.send(s.um.UserRoleMembershipCreate, map[string]any{"user_id": int64(1), "organization_id": int64(1), "role_id": int64(3)})
	s.wantAnswer("UserRoleMembershipCreate", status, body, http.StatusNotFound, "ROLE_NOT_FOUND")
	s.want("0", `SELECT count(*) FROM user_management.user_role_membership`)

	status, body, _ = s.send(s.um.RoleCreate, map[string]any{"nameid": "NEW", "name": "New", "description": "", "parent_uid": uid(3), "organization_types": []string{"UNIT"}})
	s.wantAnswer("RoleCreate", status, body, http.StatusNotFound, "PARENT_ROLE_NOT_FOUND")
	s.want("0", `SELECT count(*) FROM user_management.role WHERE nameid = 'NEW'`)

	status, body, _ = s.send(s.um.RoleEditByUid, map[string]any{"uid": uid(2), "new": utils.JSON{"parent_uid": uid(3)}})
	s.wantAnswer("RoleEditByUid", status, body, http.StatusNotFound, "PARENT_ROLE_NOT_FOUND")
	s.want("1", `SELECT parent_id FROM user_management.role WHERE id = 2`)

	// A role whose own parent was deleted since can still be edited by a client that sends the parent back
	s.exec(`UPDATE user_management.role SET parent_id = 3 WHERE id = 2`)
	status, body, _ = s.send(s.um.RoleEditByUid, map[string]any{"uid": uid(2), "new": utils.JSON{"parent_uid": uid(3), "name": "Renamed"}})
	if status != http.StatusOK {
		t.Errorf("RoleEditByUid with the own deleted parent: answer %d %s, want 200", status, body)
	}
	s.want("Renamed", `SELECT name FROM user_management.role WHERE id = 2`)
	s.want("3", `SELECT parent_id FROM user_management.role WHERE id = 2`)
}

// The check for a circle does not depend on absolute_path, which a view of a consumer may not have.
func TestPostgresRoleEditByUidFindsACircleWithoutAPath(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	s.exec(`INSERT INTO user_management.role (nameid, name) VALUES ('OTHER', 'Other')`)
	under := func(id, parentId int64) (int, string) {
		uid := func(id int64) string { return s.text(`SELECT uid FROM user_management.role WHERE id = $1`, id) }
		status, body, _ := s.send(s.um.RoleEditByUid, map[string]any{"uid": uid(id), "new": utils.JSON{"parent_uid": uid(parentId)}})
		return status, body
	}
	check := func(what string) {
		t.Helper()
		status, body := under(1, 2)
		s.wantAnswer(what+": under its child", status, body, http.StatusBadRequest, "CIRCULAR_REFERENCE")
		status, body = under(1, 1)
		s.wantAnswer(what+": under itself", status, body, http.StatusBadRequest, "CIRCULAR_REFERENCE")
		s.want("<null>", `SELECT parent_id FROM user_management.role WHERE id = 1`)
		if status, body = under(2, 3); status != http.StatusOK {
			t.Errorf("%s: under another role: answer %d %s, want 200", what, status, body)
		}
		s.want("3", `SELECT parent_id FROM user_management.role WHERE id = 2`)
		s.exec(`UPDATE user_management.role SET parent_id = CASE id WHEN 2 THEN 1 END`)
	}
	check("with absolute_path")
	s.exec(`DROP VIEW user_management.v_role CASCADE`)
	s.exec(`CREATE VIEW user_management.v_role AS SELECT * FROM user_management.role`)
	check("without absolute_path")
}

// The organization types of a role are saved in the form that a passthrough "new" gives them too.
func TestPostgresRoleEditSavesOrganizationTypes(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	uid := s.text(`SELECT uid FROM user_management.role WHERE id = 1`)
	for _, c := range []struct {
		name   string
		h      handler
		params map[string]any
	}{
		{"by id", s.um.RoleEdit, map[string]any{"id": int64(1), "new": utils.JSON{"organization_types": []any{"UNIT"}}}},
		{"by uid", s.um.RoleEditByUid, map[string]any{"uid": uid, "new": utils.JSON{"organization_types": []any{"UNIT"}}}},
	} {
		s.exec(`UPDATE user_management.role SET organization_types = NULL WHERE id = 1`)
		status, body, _ := s.send(c.h, c.params)
		if status != http.StatusOK {
			t.Errorf("%s: answer %d %s, want 200", c.name, status, body)
		}
		s.want(`["UNIT"]`, `SELECT organization_types FROM user_management.role WHERE id = 1`)
	}
}

// Two fields for one column and an organization type that is not a text are answered 400, and nothing is saved.
func TestPostgresAnEditThatIsNotClearIsRefused(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	roleUid := s.text(`SELECT uid FROM user_management.role WHERE id = 1`)
	organizationUid := s.text(`SELECT uid FROM user_management.organization WHERE id = 2`)
	types := utils.JSON{"organization_types": []any{"UNIT", float64(1)}}
	const parent, roleTypes = `SELECT parent_id FROM user_management.organization WHERE id = 2`, `SELECT organization_types FROM user_management.role WHERE id = 1`
	for _, c := range []struct {
		name, reason string
		h            handler
		params       map[string]any
		query        string
	}{
		{"organization by id", "FIELD_SENT_TWICE", s.um.OrganizationEdit, map[string]any{"id": int64(2), "new": utils.JSON{"parent_id": float64(1), "PARENT_ID": float64(2)}}, parent},
		{"organization by uid", "FIELD_SENT_TWICE", s.um.OrganizationEditByUidHandler, map[string]any{"uid": organizationUid, "new": utils.JSON{"Parent_Id": float64(1), "PARENT_ID": float64(2)}}, parent},
		{"user", "FIELD_SENT_TWICE", s.um.UserEdit, map[string]any{"id": int64(1), "new": utils.JSON{"status": "ACTIVE", "STATUS": "SUSPENDED"}}, `SELECT status FROM user_management.user WHERE id = 1`},
		{"role by id", "INVALID_ORGANIZATION_TYPES", s.um.RoleEdit, map[string]any{"id": int64(1), "new": types}, roleTypes},
		{"role by uid", "INVALID_ORGANIZATION_TYPES", s.um.RoleEditByUid, map[string]any{"uid": roleUid, "new": types}, roleTypes},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &schemaStore{t, s.um, s.d}
			before := s.text(c.query)
			status, body, _ := s.send(c.h, c.params)
			s.wantAnswer(c.name, status, body, http.StatusBadRequest, c.reason)
			s.want(before, c.query)
		})
	}
}

// A deleted organization, user, role or privilege gets no new link. The link of an absent one keeps the answer of the
// database, see TestPostgresCallerMustHoldAnAddedPrivilege.
func TestPostgresNoNewLinkToADeletedRow(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	s.exec(`INSERT INTO user_management.organization (code, name, type, parent_id, is_deleted) VALUES ('gone', 'Gone', 'UNIT', 1, true)`)
	s.exec(`INSERT INTO user_management.user (loginid, status, is_deleted) VALUES ('gone', 'DELETED', true)`)
	s.exec(`INSERT INTO user_management.role (nameid, name, is_deleted) VALUES ('GONE', 'Gone', true)`)
	s.exec(`INSERT INTO user_management.privilege (nameid, name, is_deleted) VALUES ('GONE', 'Gone', true)`)
	s.exec(`INSERT INTO user_management.organization_role (organization_id, role_id) VALUES (1, 2), (3, 2)`)
	membership := func(userId, organizationId int64) map[string]any {
		return map[string]any{"user_id": userId, "organization_id": organizationId, "role_id": int64(2)}
	}
	privilege := func(roleId, privilegeId string) map[string]any {
		return map[string]any{"role_id": roleId, "privilege_id": privilegeId}
	}
	const memberships, privileges = `SELECT count(*) FROM user_management.user_role_membership`, `SELECT count(*) FROM user_management.role_privilege`
	for _, c := range []struct {
		name   string
		h      handler
		params map[string]any
		status int
		reason string
		count  string
	}{
		{"a role in a deleted organization", s.um.UserRoleMembershipCreate, membership(1, 3), http.StatusNotFound, "ORGANIZATION_NOT_FOUND", memberships},
		{"a role for a deleted user", s.um.UserRoleMembershipCreate, membership(2, 1), http.StatusNotFound, "USER_NOT_FOUND", memberships},
		{"a privilege for a deleted role", s.um.RolePrivilegeCreate, privilege("3", "1"), http.StatusUnprocessableEntity, "ROLE_NOT_FOUND", privileges},
		{"a deleted privilege for a role", s.um.RolePrivilegeCreate, privilege("2", "2"), http.StatusUnprocessableEntity, "PRIVILEGE_NOT_FOUND", privileges},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &schemaStore{t, s.um, s.d}
			before := s.text(c.count)
			status, body, _ := s.send(c.h, c.params)
			s.wantAnswer(c.name, status, body, c.status, c.reason)
			s.want(before, c.count)
		})
	}
	s.call(s.um.UserRoleMembershipCreate, membership(1, 1))
	s.call(s.um.RolePrivilegeCreate, privilege("2", "1"))
}

// With CallerMustHoldGivenPrivileges, a caller does not add a deleted role or privilege either, and does not restore a
// user whose roles hold more than the caller has. A deleted role of that user does not count.
func TestPostgresCallerMustHoldWhatARestoredUserHas(t *testing.T) {
	s := guardStore(t)
	const isDeleted = `SELECT is_deleted FROM user_management.user WHERE id = 3`
	remove := func() { s.exec(`UPDATE user_management.user SET is_deleted = true, status = 'DELETED' WHERE id = 3`) }
	params := map[string]any{"id": int64(3)}
	restore := func(caller int64) error { _, err := s.as(caller, s.um.UserUndelete, params); return err }

	remove()
	s.um.CallerMustHoldGivenPrivileges = true
	s.guarded("more than the caller has", 1, s.um.UserUndelete, params, http.StatusForbidden, ReasonPrivilegeNotHeldByCaller)
	s.want("true", isDeleted)
	if err := restore(2); err != nil {
		t.Errorf("a caller with EVERYTHING: %v", err)
	}
	s.want("false", isDeleted)

	remove()
	s.exec(`UPDATE user_management.role SET is_deleted = true WHERE id IN (SELECT role_id FROM user_management.user_role_membership WHERE user_id = 3)`)
	if err := restore(1); err != nil {
		t.Errorf("the roles of the user are deleted: %v", err)
	}
	s.exec(`UPDATE user_management.role SET is_deleted = false`)

	remove()
	s.um.CallerMustHoldGivenPrivileges = false
	if err := restore(1); err != nil {
		t.Errorf("the rule is off: %v", err)
	}

	s.um.CallerMustHoldGivenPrivileges = true
	add := map[string]any{"role_id": "4", "privilege_id": "2"}
	s.exec(`UPDATE user_management.privilege SET is_deleted = true WHERE id = 2`)
	s.guarded("a deleted privilege", 2, s.um.RolePrivilegeCreate, add, http.StatusUnprocessableEntity, "PRIVILEGE_NOT_FOUND")
	s.exec(`UPDATE user_management.privilege SET is_deleted = false WHERE id = 2`)
	s.exec(`UPDATE user_management.role SET is_deleted = true WHERE id = 4`)
	s.guarded("a deleted role", 2, s.um.RolePrivilegeCreate, add, http.StatusUnprocessableEntity, "ROLE_NOT_FOUND")
}
