package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it.

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
)

var errSideTable = errors.New("the side table refuses it")

// roleCallbackStore has the roles ADMIN (1) and CLERK (2), and a table of the service that links to role.id.
func roleCallbackStore(t *testing.T) *schemaStore {
	t.Helper()
	s := newSchemaStore(t, nil, "")
	s.fill()
	s.exec(`CREATE TABLE role_side (role_id bigint PRIMARY KEY REFERENCES user_management.role (id), color text NOT NULL)`)
	return s
}

// saveColor gives a callback that writes the parameter "color" to the side table, keeps the role it got in *got, and
// returns result.
func saveColor(got *utils.JSON, result error) func(*api.DXAPIEndPointRequest, *databases.DXDatabaseTx, utils.JSON) error {
	return func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, role utils.JSON) error {
		*got = role
		_, color, err := aepr.GetParameterValueAsString("color")
		if err != nil {
			return err
		}
		_, err = dtx.Exec(`INSERT INTO role_side (role_id, color) VALUES ($1, $2) ON CONFLICT (role_id) DO UPDATE SET color = excluded.color`, role["id"], color)
		if err != nil {
			return err
		}
		return result
	}
}

func wantRole(t *testing.T, got, want utils.JSON) {
	t.Helper()
	for k, v := range want {
		if !reflect.DeepEqual(got[k], v) {
			t.Errorf("the callback got %s = %#v, want %#v", k, got[k], v)
		}
	}
}

// fails runs a handler that must return want and write no answer.
func (s *schemaStore) fails(handler func(*api.DXAPIEndPointRequest) error, want error, params map[string]any) {
	s.t.Helper()
	aepr, rec := organizationRequest(rootOrganizationId, params)
	if err := handler(aepr); !errors.Is(err, want) {
		s.t.Errorf("error %v, want %v", err, want)
	}
	if rec.Body.Len() != 0 {
		s.t.Errorf("answer %d %s, want none from the handler", rec.Code, rec.Body.String())
	}
}

func (s *schemaStore) roles() string {
	s.t.Helper()
	return s.text(`SELECT string_agg(r::text, E'\n' ORDER BY id) FROM user_management.role r`)
}

func TestPostgresRoleAfterCreate(t *testing.T) {
	s := roleCallbackStore(t)
	params := map[string]any{"nameid": "SELLER", "name": "Seller", "description": "Sells", "color": "red",
		"parent_uid": s.text(`SELECT uid FROM user_management.role WHERE id = 1`), "organization_types": []string{"UNIT", "SHOP"}}
	var got utils.JSON

	before := s.roles()
	s.um.OnRoleAfterCreate = saveColor(&got, errSideTable)
	s.fails(s.um.RoleCreate, errSideTable, params)
	if after := s.roles(); after != before {
		t.Errorf("a failed callback changed the roles:\nbefore %s\nafter  %s", before, after)
	}
	s.want("0", `SELECT count(*) FROM role_side`)

	s.um.OnRoleAfterCreate = saveColor(&got, nil)
	answer := s.call(s.um.RoleCreate, params)
	id := s.id(`SELECT id FROM user_management.role WHERE nameid = 'SELLER'`)
	uid := s.text(`SELECT uid FROM user_management.role WHERE id = $1`, id)
	wantRole(t, got, utils.JSON{"id": id, "uid": uid, "nameid": "SELLER", "name": "Seller", "description": "Sells",
		"parent_id": int64(1), "parent_uid": params["parent_uid"], "organization_types_text": "UNIT, SHOP"})
	s.want("red", `SELECT color FROM role_side WHERE role_id = $1`, id)

	// The answer is the one of a create without the callback
	s.um.OnRoleAfterCreate = nil
	params["nameid"], params["name"] = "BUYER", "Buyer"
	plain := s.call(s.um.RoleCreate, params)
	if a, b := answerShape(t, answer), answerShape(t, plain); !reflect.DeepEqual(a, b) {
		t.Errorf("the answer is %s, without the callback %s", answer, plain)
	}
}

// answerShape is an answer without the values that differ for each call.
func answerShape(t *testing.T, answer string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(answer), &v); err != nil {
		t.Fatalf("%s: %v", answer, err)
	}
	var clean func(any)
	clean = func(v any) {
		m, _ := v.(map[string]any)
		for k, child := range m {
			if k == "uid" || k == "last_modified_at" {
				m[k] = "*"
			}
			clean(child)
		}
	}
	clean(v)
	return v
}

func TestPostgresRoleAfterEdit(t *testing.T) {
	for name, edit := range map[string]struct {
		handler func(*DxmUserManagement) func(*api.DXAPIEndPointRequest) error
		key     string
	}{
		"RoleEdit":      {func(um *DxmUserManagement) func(*api.DXAPIEndPointRequest) error { return um.RoleEdit }, "id"},
		"RoleEditByUid": {func(um *DxmUserManagement) func(*api.DXAPIEndPointRequest) error { return um.RoleEditByUid }, "uid"},
	} {
		t.Run(name, func(t *testing.T) {
			s := roleCallbackStore(t)
			handler := edit.handler(s.um)
			clerkUid := s.text(`SELECT uid FROM user_management.role WHERE id = 2`)
			params := func(color string, values utils.JSON) map[string]any {
				p := map[string]any{"id": int64(2), "new": values, "color": color}
				if edit.key == "uid" {
					p = map[string]any{"uid": clerkUid, "new": values, "color": color}
				}
				return p
			}
			values := func() utils.JSON {
				return utils.JSON{"name": "Head clerk", "description": "Leads", "organization_types": []string{"SHOP"}}
			}
			var got utils.JSON

			before := s.roles()
			s.um.OnRoleAfterEdit = saveColor(&got, errSideTable)
			s.fails(handler, errSideTable, params("red", values()))
			if after := s.roles(); after != before {
				t.Errorf("a failed callback changed the roles:\nbefore %s\nafter  %s", before, after)
			}
			s.want("0", `SELECT count(*) FROM role_side`)

			s.um.OnRoleAfterEdit = saveColor(&got, nil)
			answer := s.call(handler, params("red", values()))
			wantRole(t, got, utils.JSON{"id": int64(2), "uid": clerkUid, "nameid": "CLERK", "name": "Head clerk",
				"description": "Leads", "parent_id": int64(1), "organization_types_text": "SHOP"})
			s.want("red", `SELECT color FROM role_side WHERE role_id = 2`)
			s.want("Head clerk Leads", `SELECT name || ' ' || description FROM user_management.role WHERE id = 2`)

			// The answer is the one of the same edit without the callback
			s.um.OnRoleAfterEdit = nil
			plain := s.call(handler, params("red", values()))
			if a, b := answerShape(t, answer), answerShape(t, plain); !reflect.DeepEqual(a, b) {
				t.Errorf("the answer is %s, without the callback %s", answer, plain)
			}

			// An edit that names no column of the role is still an edit of it
			s.um.OnRoleAfterEdit = saveColor(&got, nil)
			s.exec(`UPDATE user_management.role SET last_modified_at = '2001-01-01', last_modified_by_user_nameid = 'earlier' WHERE id = 2`)
			s.call(handler, params("blue", utils.JSON{}))
			s.want("blue", `SELECT color FROM role_side WHERE role_id = 2`)
			s.want("true", `SELECT (last_modified_at > '2001-01-02' AND last_modified_by_user_nameid <> 'earlier')::text FROM user_management.role WHERE id = 2`)
			s.want("Head clerk", `SELECT name FROM user_management.role WHERE id = 2`)

			// A name that another role has is refused before the callback runs
			got = nil
			aepr, rec := organizationRequest(rootOrganizationId, params("green", utils.JSON{"name": "Administrator"}))
			withErr := handler(aepr)
			s.um.OnRoleAfterEdit = nil
			aepr, plainRec := organizationRequest(rootOrganizationId, params("green", utils.JSON{"name": "Administrator"}))
			plainErr := handler(aepr)
			if withErr == nil || plainErr == nil || withErr.Error() != plainErr.Error() || rec.Code != plainRec.Code || rec.Body.String() != plainRec.Body.String() {
				t.Errorf("a name in use: error %v, answer %d %s; without the callback %v, %d %s", withErr, rec.Code, rec.Body, plainErr, plainRec.Code, plainRec.Body)
			}
			if got != nil {
				t.Error("the callback ran for a name in use")
			}
			s.want("blue", `SELECT color FROM role_side WHERE role_id = 2`)
		})
	}
}

// An edit that the database refuses gets the same answer with the callback as without it, and the callback does not run.
// The rules are the service's own, which the check of the unique keys does not know.
func TestPostgresRoleAfterEditRefusedByDatabase(t *testing.T) {
	s := roleCallbackStore(t)
	s.exec(`UPDATE user_management.role SET description = 'Taken' WHERE id = 1`)
	s.exec(`CREATE UNIQUE INDEX role_description_key ON user_management.role (description) WHERE description = 'Taken'`)
	s.exec(`ALTER TABLE user_management.role ADD CONSTRAINT role_description_check CHECK (description <> 'Refused')`)
	clerkUid := s.text(`SELECT uid FROM user_management.role WHERE id = 2`)
	before := s.roles()
	for name, edit := range map[string]struct {
		handler func(*api.DXAPIEndPointRequest) error
		params  map[string]any
	}{
		"RoleEdit":      {s.um.RoleEdit, map[string]any{"id": int64(2)}},
		"RoleEditByUid": {s.um.RoleEditByUid, map[string]any{"uid": clerkUid}},
	} {
		for description, want := range map[string]struct {
			status int
			reason string
		}{
			"Taken":   {http.StatusConflict, tables.InsertRefusedReasonDuplicateKey},
			"Refused": {http.StatusUnprocessableEntity, tables.InsertRefusedReasonConstraintViolation},
		} {
			for _, withCallback := range []bool{true, false} {
				var saved utils.JSON
				s.um.OnRoleAfterEdit = nil
				if withCallback {
					s.um.OnRoleAfterEdit = saveColor(&saved, nil)
				}
				edit.params["new"], edit.params["color"] = utils.JSON{"description": description}, "red"
				aepr, rec := organizationRequest(rootOrganizationId, edit.params)
				err := edit.handler(aepr)
				var got *tables.ErrInsertRefused
				if !errors.As(err, &got) {
					t.Errorf("%s, %s, callback %v: error %v, want a refused write", name, description, withCallback, err)
				} else if got.StatusCode != want.status || got.Reason != want.reason || got.Table != s.um.Role.GetFullTableName() {
					t.Errorf("%s, %s, callback %v: %d %s of %s, want %d %s", name, description, withCallback, got.StatusCode, got.Reason, got.Table, want.status, want.reason)
				}
				if rec.Body.Len() != 0 {
					t.Errorf("%s, %s, callback %v: answer %s, want none from the handler", name, description, withCallback, rec.Body)
				}
				if saved != nil {
					t.Errorf("%s, %s: the callback ran", name, description)
				}
				if after := s.roles(); after != before {
					t.Errorf("%s, %s, callback %v changed the roles:\nbefore %s\nafter  %s", name, description, withCallback, before, after)
				}
			}
		}
	}

	// A row of the service's own table that the database refuses is the service's to answer
	s.um.OnRoleAfterEdit = func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, role utils.JSON) error {
		_, err := dtx.Exec(`INSERT INTO role_side (role_id, color) VALUES ($1, 'red'), ($1, 'blue')`, role["id"])
		return err
	}
	aepr, _ := organizationRequest(rootOrganizationId, map[string]any{"id": int64(2), "new": utils.JSON{"description": "Leads"}})
	err := s.um.RoleEdit(aepr)
	var refused *tables.ErrInsertRefused
	if !databases.IsDuplicateKeyError(err) || errors.As(err, &refused) {
		t.Errorf("a duplicate key in the callback: error %v, want it as it is", err)
	}
	if after := s.roles(); after != before {
		t.Errorf("a refused callback changed the roles:\nbefore %s\nafter  %s", before, after)
	}
}

// An edit of a role that is absent or deleted is answered 404, and the callback does not run.
func TestPostgresRoleAfterEditNotFound(t *testing.T) {
	s := roleCallbackStore(t)
	var got utils.JSON
	s.um.OnRoleAfterEdit = saveColor(&got, nil)
	s.exec(`UPDATE user_management.role SET is_deleted = true WHERE id = 2`)
	for _, id := range []int64{2, 99} {
		aepr, rec := organizationRequest(rootOrganizationId, map[string]any{"id": id, "new": utils.JSON{"name": "X"}, "color": "red"})
		if err := s.um.RoleEdit(aepr); err == nil || rec.Code != http.StatusNotFound {
			t.Errorf("role %d: error %v, status %d, want 404", id, err, rec.Code)
		}
	}
	if got != nil {
		t.Error("the callback ran")
	}
}

// A callback that refuses with a status of its own: the caller gets that answer, and nothing is saved.
func TestPostgresRoleCallbackRefusesWithAStatus(t *testing.T) {
	s := roleCallbackStore(t)
	refuse := func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, role utils.JSON) error {
		if _, err := dtx.Exec(`INSERT INTO role_side (role_id, color) VALUES ($1, 'red')`, role["id"]); err != nil {
			return err
		}
		return aepr.WriteResponseAndNewErrorf(http.StatusConflict, "COLOR_IN_USE", "Another role has this color")
	}
	s.um.OnRoleAfterCreate, s.um.OnRoleAfterEdit = refuse, refuse
	adminUid, clerkUid := s.text(`SELECT uid FROM user_management.role WHERE id = 1`), s.text(`SELECT uid FROM user_management.role WHERE id = 2`)
	before := s.roles()
	for name, c := range map[string]struct {
		handler func(*api.DXAPIEndPointRequest) error
		params  map[string]any
	}{
		"RoleCreate":    {s.um.RoleCreate, map[string]any{"nameid": "SELLER", "name": "Seller", "description": "Sells", "parent_uid": adminUid, "organization_types": []string{"SHOP"}}},
		"RoleEdit":      {s.um.RoleEdit, map[string]any{"id": int64(2), "new": utils.JSON{"name": "Head clerk"}}},
		"RoleEditByUid": {s.um.RoleEditByUid, map[string]any{"uid": clerkUid, "new": utils.JSON{"name": "Head clerk"}}},
	} {
		aepr, rec := organizationRequest(rootOrganizationId, c.params)
		if err := c.handler(aepr); err == nil || rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "COLOR_IN_USE") {
			t.Errorf("%s: error %v, answer %d %s, want 409 COLOR_IN_USE", name, err, rec.Code, rec.Body.String())
		}
		if after := s.roles(); after != before {
			t.Errorf("%s changed the roles:\nbefore %s\nafter  %s", name, before, after)
		}
		s.want("0", `SELECT count(*) FROM role_side`)
	}
}
