package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it (see
// user_management_rehash_pg_test.go).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
)

// The organization tree of these tests:
//
//	1 root
//	├── 2 a          (the caller's organization in most cases)
//	│   └── 3 a-child
//	│       └── 4 a-grandchild
//	└── 5 b
func newOrganizationScopeStore(t *testing.T) (*DxmUserManagement, *databases.DXDatabase, string) {
	t.Helper()
	nameId, d, schema := newPGTestDatabase(t, "organization")
	ddl := []string{
		`CREATE TABLE ` + schema + `.organization (
			id bigserial PRIMARY KEY,
			uid text NOT NULL DEFAULT gen_random_uuid()::text,
			code text NOT NULL,
			name text NOT NULL,
			type text NOT NULL DEFAULT 'UNIT',
			parent_id bigint,
			status text NOT NULL DEFAULT 'ACTIVE',
			utag text,
			is_deleted boolean NOT NULL DEFAULT false,
			created_at timestamptz NOT NULL DEFAULT now(),
			created_by_user_id text,
			created_by_user_nameid text,
			last_modified_at timestamptz,
			last_modified_by_user_id text,
			last_modified_by_user_nameid text)`,
		"CREATE VIEW " + schema + ".v_organization AS SELECT * FROM " + schema + ".organization",
		`INSERT INTO ` + schema + `.organization (id, uid, code, name, parent_id) VALUES
			(1, 'uid-root', 'root', 'Root', NULL),
			(2, 'uid-a', 'a', 'A', 1),
			(3, 'uid-a-child', 'a-child', 'A child', 2),
			(4, 'uid-a-grandchild', 'a-grandchild', 'A grandchild', 3),
			(5, 'uid-b', 'b', 'B', 1)`,
		"SELECT setval(pg_get_serial_sequence('" + schema + ".organization', 'id'), 5)",
	}
	for _, q := range ddl {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	um := &DxmUserManagement{}
	um.DatabaseNameId = nameId
	um.Organization = tables.NewDXTableSimple(nameId,
		schema+".organization", schema+".organization", schema+".v_organization",
		"id", "uid", "code", "data", nil, [][]string{{"code"}, {"name"}}, nil, nil, nil)
	return um, d, schema
}

// organizationRequest is a request of a session of callerOrganizationId with the given parameter values.
func organizationRequest(callerOrganizationId int64, params map[string]any) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	var w http.ResponseWriter = rec
	aepr := &api.DXAPIEndPointRequest{
		Context:         context.Background(),
		Request:         httptest.NewRequest(http.MethodPost, "/organization", nil),
		ResponseWriter:  &w,
		EndPoint:        &api.DXAPIEndPoint{EndPointType: api.EndPointTypeHTTPJSON},
		ParameterValues: map[string]*api.DXAPIEndPointRequestParameterValue{},
		LocalData:       utils.JSON{"organization_id": callerOrganizationId},
	}
	for k, v := range params {
		aepr.ParameterValues[k] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: v}
	}
	return aepr, rec
}

func organizationColumn(t *testing.T, d *databases.DXDatabase, schema string, id int64, column string) any {
	t.Helper()
	var v any
	if err := d.Connection.QueryRow(`SELECT `+column+` FROM `+schema+`.organization WHERE id = $1`, id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// A member of a non-root organization reaches that organization and its direct children only, as
// OrganizationSearchPaging lists them; any other organization is answered 404 as if absent, by id, uid and code,
// for read, edit and delete. Before the fix every one of these endpoints served any organization (BUG-015).
func TestOrganizationEndpointsAreScopedToTheCallersOrganization(t *testing.T) {
	um, d, schema := newOrganizationScopeStore(t)

	type call struct {
		name   string
		caller int64
		do     func(*api.DXAPIEndPointRequest) error
		params map[string]any
		want   int
	}
	calls := []call{
		{"read own", 2, um.OrganizationRead, map[string]any{"id": int64(2)}, 200},
		{"read child", 2, um.OrganizationRead, map[string]any{"id": int64(3)}, 200},
		{"read grandchild", 2, um.OrganizationRead, map[string]any{"id": int64(4)}, 404},
		{"read sibling", 2, um.OrganizationRead, map[string]any{"id": int64(5)}, 404},
		{"read parent", 2, um.OrganizationRead, map[string]any{"id": int64(1)}, 404},
		{"read absent", 2, um.OrganizationRead, map[string]any{"id": int64(99)}, 404},
		{"root reads any", 1, um.OrganizationRead, map[string]any{"id": int64(4)}, 200},
		{"read by uid child", 2, um.OrganizationReadByUid, map[string]any{"uid": "uid-a-child"}, 200},
		{"read by uid sibling", 2, um.OrganizationReadByUid, map[string]any{"uid": "uid-b"}, 404},
		{"read by code child", 2, um.OrganizationReadByName, map[string]any{"code": "a-child"}, 200},
		{"read by code sibling", 2, um.OrganizationReadByName, map[string]any{"code": "b"}, 404},
		{"edit sibling", 2, um.OrganizationEdit, map[string]any{"id": int64(5), "new": utils.JSON{"name": "taken over"}}, 404},
		{"edit by uid sibling", 2, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-b", "new": utils.JSON{"name": "taken over"}}, 404},
		{"move child under sibling", 2, um.OrganizationEdit, map[string]any{"id": int64(3), "new": utils.JSON{"parent_id": float64(5)}}, 404},
		{"move child under sibling by uid", 2, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a-child", "new": utils.JSON{"parent_uid": "uid-b"}}, 404},
		{"move child under sibling by uid, parent_id sent raw", 2, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a-child", "new": utils.JSON{"parent_id": float64(5)}}, 404},
		{"move child under sibling by uid, parent_id beside parent_uid", 2, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a-child", "new": utils.JSON{"parent_uid": "uid-a", "parent_id": float64(5)}}, 200},
		{"delete sibling", 2, um.OrganizationDelete, map[string]any{"id": int64(5)}, 404},
		{"delete grandchild", 2, um.OrganizationDelete, map[string]any{"id": int64(4)}, 404},
		{"edit child", 2, um.OrganizationEdit, map[string]any{"id": int64(3), "new": utils.JSON{"name": "A child renamed"}}, 200},
	}
	for _, c := range calls {
		t.Run(c.name, func(t *testing.T) {
			aepr, rec := organizationRequest(c.caller, c.params)
			err := c.do(aepr)
			if c.want == 200 && err != nil {
				t.Fatalf("want 200, got error %v (status %d)", err, rec.Code)
			}
			if c.want != 200 && err == nil {
				t.Fatalf("want %d, got no error (status %d)", c.want, rec.Code)
			}
			if rec.Code != c.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, c.want, rec.Body.String())
			}
		})
	}

	if got := organizationColumn(t, d, schema, 5, "name"); got != "B" {
		t.Errorf("sibling organization renamed to %v", got)
	}
	if got := organizationColumn(t, d, schema, 3, "parent_id"); got != int64(2) {
		t.Errorf("child moved to parent %v", got)
	}
	for _, id := range []int64{4, 5} {
		if got := organizationColumn(t, d, schema, id, "is_deleted"); got != false {
			t.Errorf("organization %d deleted by a caller outside its scope", id)
		}
	}
	if got := organizationColumn(t, d, schema, 3, "name"); got != "A child renamed" {
		t.Errorf("in-scope edit not applied: name %v", got)
	}
}

// A new parent that is the organization itself or one of its descendants would make the organization its own
// ancestor; edit by uid and by id refuse it with 400 CIRCULAR_REFERENCE, as RoleEditByUid does. Before the fix
// edit by uid stored it (BUG-016).
func TestOrganizationEditRefusesAParentThatMakesACycle(t *testing.T) {
	um, d, schema := newOrganizationScopeStore(t)

	type call struct {
		name   string
		do     func(*api.DXAPIEndPointRequest) error
		params map[string]any
		want   int
	}
	for _, c := range []call{
		{"by uid: itself", um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a", "new": utils.JSON{"parent_uid": "uid-a"}}, 400},
		{"by uid: its child", um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a", "new": utils.JSON{"parent_uid": "uid-a-child"}}, 400},
		{"by uid: its grandchild", um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a", "new": utils.JSON{"parent_uid": "uid-a-grandchild"}}, 400},
		{"by id: its grandchild", um.OrganizationEdit, map[string]any{"id": int64(2), "new": utils.JSON{"parent_id": float64(4)}}, 400},
		{"by uid, parent_id sent raw: its grandchild", um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a", "new": utils.JSON{"parent_id": float64(4)}}, 400},
		{"by uid: another branch", um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a-grandchild", "new": utils.JSON{"parent_uid": "uid-b"}}, 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			aepr, rec := organizationRequest(1, c.params)
			err := c.do(aepr)
			if (err == nil) != (c.want == 200) || rec.Code != c.want {
				t.Fatalf("status %d (err %v), want %d: %s", rec.Code, err, c.want, rec.Body.String())
			}
		})
	}
	if got := organizationColumn(t, d, schema, 2, "parent_id"); got != int64(1) {
		t.Errorf("organization a now has parent %v, want 1", got)
	}
	if got := organizationColumn(t, d, schema, 4, "parent_id"); got != int64(5) {
		t.Errorf("valid move not applied: parent %v, want 5", got)
	}
}

// A client that sends the row back as it read it, its own parent included, can edit the caller's own
// organization, whose parent is outside the caller's scope: an unchanged parent is not checked, by id, by uid,
// and as null for an organization without a parent. Only a changed parent is checked (round 1 of the review of
// the BUG-015/BUG-018 fixes found them refusing it with 404 or 400).
func TestOrganizationEditAcceptsTheRowsOwnParentSentBack(t *testing.T) {
	um, d, schema := newOrganizationScopeStore(t)
	if _, err := d.Connection.Exec(`INSERT INTO ` + schema + `.organization (id, uid, code, name, parent_id) VALUES
		(6, 'uid-top', 'top', 'Top', NULL)`); err != nil {
		t.Fatal(err)
	}

	type call struct {
		name   string
		caller int64
		do     func(*api.DXAPIEndPointRequest) error
		params map[string]any
		want   int
	}
	for _, c := range []call{
		{"own by id, parent_id echoed", 2, um.OrganizationEdit, map[string]any{"id": int64(2), "new": utils.JSON{"name": "A1", "parent_id": float64(1)}}, 200},
		{"own by uid, parent_uid echoed", 2, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a", "new": utils.JSON{"name": "A2", "parent_uid": "uid-root"}}, 200},
		{"own by uid, parent_id echoed", 2, um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-a", "new": utils.JSON{"name": "A3", "parent_id": float64(1)}}, 200},
		{"own without parent by id, null echoed", 6, um.OrganizationEdit, map[string]any{"id": int64(6), "new": utils.JSON{"name": "Top1", "parent_id": nil}}, 200},
		{"own by id, moved under sibling", 2, um.OrganizationEdit, map[string]any{"id": int64(2), "new": utils.JSON{"parent_id": float64(5)}}, 404},
		{"child by id, null sent", 2, um.OrganizationEdit, map[string]any{"id": int64(3), "new": utils.JSON{"parent_id": nil}}, 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			aepr, rec := organizationRequest(c.caller, c.params)
			err := c.do(aepr)
			if (err == nil) != (c.want == 200) || rec.Code != c.want {
				t.Fatalf("status %d (err %v), want %d: %s", rec.Code, err, c.want, rec.Body.String())
			}
		})
	}
	if got := organizationColumn(t, d, schema, 2, "name"); got != "A3" {
		t.Errorf("own organization's name %v, want A3", got)
	}
	if got := organizationColumn(t, d, schema, 2, "parent_id"); got != int64(1) {
		t.Errorf("own organization's parent %v, want 1", got)
	}
	if got := organizationColumn(t, d, schema, 6, "name"); got != "Top1" {
		t.Errorf("parentless organization's name %v, want Top1", got)
	}
}

// Edit by uid refuses a deleted organization as a new parent with 404, as if absent, whatever the database
// returns for is_deleted: the deleted filter is the table's own, in SQL. The row's own parent, deleted since, sent
// back unchanged, passes.
func TestOrganizationEditByUidRefusesADeletedParent(t *testing.T) {
	um, d, schema := newOrganizationScopeStore(t)
	if _, err := d.Connection.Exec(`INSERT INTO ` + schema + `.organization (id, uid, code, name, parent_id, is_deleted) VALUES
		(7, 'uid-gone', 'gone', 'Gone', 2, true),
		(8, 'uid-orphan', 'orphan', 'Orphan', 7, false)`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		params map[string]any
		want   int
	}{
		{"new parent deleted", map[string]any{"uid": "uid-a-child", "new": utils.JSON{"parent_uid": "uid-gone"}}, 404},
		{"own deleted parent sent back", map[string]any{"uid": "uid-orphan", "new": utils.JSON{"name": "Orphan1", "parent_uid": "uid-gone"}}, 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			aepr, rec := organizationRequest(1, c.params)
			err := um.OrganizationEditByUidHandler(aepr)
			if (err == nil) != (c.want == 200) || rec.Code != c.want {
				t.Fatalf("status %d (err %v), want %d: %s", rec.Code, err, c.want, rec.Body.String())
			}
		})
	}
	if got := organizationColumn(t, d, schema, 3, "parent_id"); got != int64(2) {
		t.Errorf("child moved under a deleted organization: parent %v", got)
	}
	if got := organizationColumn(t, d, schema, 8, "name"); got != "Orphan1" {
		t.Errorf("edit sending its own deleted parent back not applied: name %v", got)
	}
}

// forgedBuiltInFields are values a request might send in new for columns the library sets itself.
func forgedBuiltInFields() utils.JSON {
	return utils.JSON{
		"id":                           float64(99),
		"uid":                          "forged-uid",
		"is_deleted":                   true,
		"created_at":                   "2000-01-01T00:00:00Z",
		"created_by_user_nameid":       "forged-creator",
		"last_modified_by_user_id":     "forged-id",
		"last_modified_by_user_nameid": "forged-modifier",
	}
}

// Edit by id and edit by uid write only the values a request may set: the row's id, uid, soft-delete flag and
// audit fields sent in new are ignored, whatever the endpoint declares or passes through. Before the fix they
// were written as sent (BUG-017).
func TestOrganizationEditIgnoresBuiltInFields(t *testing.T) {
	um, d, schema := newOrganizationScopeStore(t)
	for _, c := range []struct {
		name   string
		do     func(*api.DXAPIEndPointRequest) error
		params map[string]any
		id     int64
		uid    string
	}{
		{"by id", um.OrganizationEdit, map[string]any{"id": int64(3)}, 3, "uid-a-child"},
		{"by uid", um.OrganizationEditByUidHandler, map[string]any{"uid": "uid-b"}, 5, "uid-b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			createdAt := organizationColumn(t, d, schema, c.id, "created_at")
			newData := forgedBuiltInFields()
			newData["name"] = "renamed " + c.name
			c.params["new"] = newData
			aepr, rec := organizationRequest(1, c.params)
			if err := c.do(aepr); err != nil {
				t.Fatalf("edit failed: %v (status %d) %s", err, rec.Code, rec.Body.String())
			}
			if got := organizationColumn(t, d, schema, c.id, "name"); got != "renamed "+c.name {
				t.Errorf("name %v, the allowed field was not written", got)
			}
			if got := organizationColumn(t, d, schema, c.id, "uid"); got != c.uid {
				t.Errorf("uid rewritten to %v", got)
			}
			if got := organizationColumn(t, d, schema, c.id, "is_deleted"); got != false {
				t.Errorf("is_deleted written from the request")
			}
			if got := organizationColumn(t, d, schema, c.id, "created_at"); !reflect.DeepEqual(got, createdAt) {
				t.Errorf("created_at rewritten to %v", got)
			}
			for _, col := range []string{"last_modified_by_user_id", "last_modified_by_user_nameid"} {
				if got := organizationColumn(t, d, schema, c.id, col); got != nil && strings.HasPrefix(got.(string), "forged") {
					t.Errorf("%s written from the request: %v", col, got)
				}
			}
			var n int
			if err := d.Connection.QueryRow(`SELECT count(*) FROM ` + schema + `.organization WHERE id = 99`).Scan(&n); err != nil || n != 0 {
				t.Errorf("a row was re-keyed to id 99 (count %d, err %v)", n, err)
			}
		})
	}
}

// DoUserEdit (UserEdit, UserEditByUid) ignores the same built-in fields (BUG-017).
func TestDoUserEditIgnoresBuiltInFields(t *testing.T) {
	nameId, d, schema := newPGTestDatabase(t, "user-edit")
	for _, q := range []string{
		`CREATE TABLE ` + schema + `.user (
			id bigserial PRIMARY KEY,
			uid text NOT NULL,
			loginid text NOT NULL,
			fullname text NOT NULL,
			is_deleted boolean NOT NULL DEFAULT false,
			created_at timestamptz NOT NULL DEFAULT '2026-01-01T00:00:00Z',
			created_by_user_nameid text NOT NULL DEFAULT 'creator',
			last_modified_at timestamptz,
			last_modified_by_user_id text,
			last_modified_by_user_nameid text)`,
		"CREATE VIEW " + schema + ".v_user AS SELECT * FROM " + schema + ".user",
		`INSERT INTO ` + schema + `.user (id, uid, loginid, fullname, is_deleted) VALUES (7, 'uid-7', 'someone', 'Some One', false)`,
	} {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	um := &DxmUserManagement{}
	um.DatabaseNameId = nameId
	um.User = tables.NewDXTableSimple(nameId, schema+".user", schema+".user", schema+".v_user",
		"id", "uid", "loginid", "data", nil, nil, nil, nil, nil)

	newData := forgedBuiltInFields()
	newData["fullname"] = "Renamed"
	aepr, rec := organizationRequest(1, map[string]any{"new": newData})
	if _, _, err := um.DoUserEdit(aepr, 7); err != nil {
		t.Fatalf("edit failed: %v (status %d) %s", err, rec.Code, rec.Body.String())
	}
	var fullname, uid, createdBy string
	var isDeleted bool
	var lastModifiedBy *string
	if err := d.Connection.QueryRow(`SELECT fullname, uid, is_deleted, created_by_user_nameid, last_modified_by_user_nameid FROM `+schema+`.user WHERE id = 7`).
		Scan(&fullname, &uid, &isDeleted, &createdBy, &lastModifiedBy); err != nil {
		t.Fatalf("user 7 not found after the edit (re-keyed?): %v", err)
	}
	if fullname != "Renamed" {
		t.Errorf("fullname %q, the allowed field was not written", fullname)
	}
	if uid != "uid-7" || isDeleted || createdBy != "creator" || (lastModifiedBy != nil && *lastModifiedBy == "forged-modifier") {
		t.Errorf("built-in fields written from the request: uid %q, is_deleted %v, created_by %q, last_modified_by %v",
			uid, isDeleted, createdBy, lastModifiedBy)
	}
}

func organizationCountByCode(t *testing.T, d *databases.DXDatabase, schema, code string) int {
	t.Helper()
	var n int
	if err := d.Connection.QueryRow(`SELECT count(*) FROM `+schema+`.organization WHERE code = $1`, code).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A new organization's parent must be in the caller's scope, as for an edit that moves one: a member of a
// non-root organization creates under that organization or its direct children only, by id, by uid and in a bulk
// upload; any other parent is answered 404 PARENT_ORGANIZATION_NOT_FOUND as if absent, and nothing is created.
// Only a member of the root organization may create an organization without a parent, or send null as an edited
// one's parent (400 PARENT_ID_REQUIRED otherwise; dxlib drops that null before the update, so it never detached
// anything, and the 400 says so instead of answering 200 for nothing). A bulk upload checks every row before it creates any.
// Before the fix every create took any parent the request named, or none (BUG-018).
func TestOrganizationCreateParentIsScopedToTheCaller(t *testing.T) {
	um, d, schema := newOrganizationScopeStore(t)

	fields := func(code string, extra map[string]any) map[string]any {
		m := map[string]any{"code": code, "name": "N " + code, "type": "UNIT"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	type call struct {
		name   string
		caller int64
		do     func(*api.DXAPIEndPointRequest) error
		params map[string]any
		want   int
	}
	for _, c := range []call{
		{"by id under sibling", 2, um.OrganizationCreate, fields("c-sibling", map[string]any{"parent_id": int64(5)}), 404},
		{"by id under grandchild", 2, um.OrganizationCreate, fields("c-grandchild", map[string]any{"parent_id": int64(4)}), 404},
		{"by id under absent", 2, um.OrganizationCreate, fields("c-absent", map[string]any{"parent_id": int64(99)}), 404},
		{"by id under own", 2, um.OrganizationCreate, fields("c-own", map[string]any{"parent_id": int64(2)}), 200},
		{"by id under child", 2, um.OrganizationCreate, fields("c-child", map[string]any{"parent_id": int64(3)}), 200},
		{"root under sibling", 1, um.OrganizationCreate, fields("c-root", map[string]any{"parent_id": int64(5)}), 200},
		{"by uid under sibling", 2, um.OrganizationCreateByUid, fields("u-sibling", map[string]any{"parent_uid": "uid-b"}), 404},
		{"by uid under own", 2, um.OrganizationCreateByUid, fields("u-own", map[string]any{"parent_uid": "uid-a"}), 200},
		{"by uid under absent", 2, um.OrganizationCreateByUid, fields("u-absent", map[string]any{"parent_uid": "uid-none"}), 404},
		{"no parent", 2, um.OrganizationCreate, fields("c-none", nil), 400},
		{"null parent", 2, um.OrganizationCreate, fields("c-null", map[string]any{"parent_id": nil}), 400},
		{"root without parent", 1, um.OrganizationCreate, fields("c-root-none", nil), 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			aepr, rec := organizationRequest(c.caller, c.params)
			err := c.do(aepr)
			if (err == nil) != (c.want == 200) || (c.want != 200 && rec.Code != c.want) {
				t.Fatalf("status %d (err %v), want %d: %s", rec.Code, err, c.want, rec.Body.String())
			}
			created := organizationCountByCode(t, d, schema, c.params["code"].(string))
			if c.want == 200 && created != 1 {
				t.Errorf("in-scope create stored %d rows", created)
			}
			if c.want != 200 && created != 0 {
				t.Errorf("out-of-scope create stored %d rows", created)
			}
		})
	}

	bulk := func(caller int64, body string) (error, *httptest.ResponseRecorder) {
		aepr, rec := organizationRequest(caller, nil)
		aepr.Request = httptest.NewRequest(http.MethodPost, "/organization/bulk", strings.NewReader(body))
		aepr.EffectiveRequestHeader = map[string]string{"Content-Type": "text/csv"}
		return um.OrganizationCreateBulk(aepr), rec
	}
	for _, c := range []struct{ name, body, refused string }{
		{"bulk csv under sibling", "code;name;type;parent_id\nb-own;B own;UNIT;2\nb-sibling;B sibling;UNIT;5\n", "b-sibling"},
		{"bulk csv without parent", "code;name;type;parent_id\nb-own2;B own;UNIT;2\nb-none;B none;UNIT;\n", "b-none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err, rec := bulk(2, c.body); err == nil {
				t.Fatalf("bulk create accepted (status %d)", rec.Code)
			}
			for _, code := range []string{c.refused, "b-own", "b-own2"} {
				if n := organizationCountByCode(t, d, schema, code); n != 0 {
					t.Errorf("refused upload stored %d rows of %s", n, code)
				}
			}
		})
	}
	t.Run("bulk csv in scope", func(t *testing.T) {
		if err, rec := bulk(2, "code;name;type;parent_id\nb-ok1;B ok;UNIT;2\nb-ok2;B ok;UNIT;3\n"); err != nil {
			t.Fatalf("in-scope bulk refused: %v (status %d) %s", err, rec.Code, rec.Body.String())
		}
		for _, code := range []string{"b-ok1", "b-ok2"} {
			if n := organizationCountByCode(t, d, schema, code); n != 1 {
				t.Errorf("in-scope bulk stored %d rows of %s", n, code)
			}
		}
	})

	// dxlib drops a null from new before the update, so the child was never detached, before the fix either: this
	// case fails on the old code only because the 400 the owner chose for it was missing.
	t.Run("edit sets null parent", func(t *testing.T) {
		aepr, rec := organizationRequest(2, map[string]any{"id": int64(3), "new": utils.JSON{"parent_id": nil}})
		if err := um.OrganizationEdit(aepr); err == nil || rec.Code != 400 {
			t.Fatalf("status %d (err %v), want 400", rec.Code, err)
		}
		if got := organizationColumn(t, d, schema, 3, "parent_id"); got != int64(2) {
			t.Errorf("child detached: parent %v", got)
		}
	})
}
