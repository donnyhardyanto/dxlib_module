package self

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one:
//
//	DXLIB_MODULE_TEST_POSTGRES=127.0.0.1:<port> DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD=... go test ./module/self
//
// Without the variables it is skipped.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
	"github.com/google/uuid"
)

// SelfProfileEdit lets a user change their own profile, never the columns the library sets itself: a request
// that sends is_deleted, uid, created_* or last_modified_by_* in new leaves them as they were (BUG-017).
func TestSelfProfileEditIgnoresBuiltInFields(t *testing.T) {
	addr := os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	tag := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	nameId := "self-profile-edit-test-" + tag
	d := databases.Manager.NewDatabase(nameId, false, false)
	d.DatabaseType = base.DXDatabaseTypePostgreSQL
	d.Address = addr
	d.UserName = "postgres"
	d.UserPassword = os.Getenv("DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD")
	d.DatabaseName = "postgres"
	d.ConnectionOptions = "sslmode=disable"
	d.IsConfigured = true
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString = cs
	d.NonSensitiveConnectionString = "test"
	if err := d.Connect(); err != nil {
		t.Fatal(err)
	}
	schema := "self_" + tag
	for _, q := range []string{
		"CREATE SCHEMA " + schema,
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
		`INSERT INTO ` + schema + `.user (id, uid, loginid, fullname) VALUES (7, 'uid-7', 'someone', 'Some One')`,
	} {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() {
		_, _ = d.Connection.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		_ = d.Disconnect() // the server takes 100 connections, fewer than all tests together hold open
	})

	saved := user_management.ModuleUserManagement.User
	user_management.ModuleUserManagement.User = tables.NewDXTableSimple(nameId, schema+".user", schema+".user",
		schema+".v_user", "id", "uid", "loginid", "data", nil, nil, nil, nil, nil)
	t.Cleanup(func() { user_management.ModuleUserManagement.User = saved })

	rec := httptest.NewRecorder()
	var w http.ResponseWriter = rec
	aepr := &api.DXAPIEndPointRequest{
		Context:         context.Background(),
		Request:         httptest.NewRequest(http.MethodPost, "/self/profile/edit", nil),
		ResponseWriter:  &w,
		EndPoint:        &api.DXAPIEndPoint{EndPointType: api.EndPointTypeHTTPJSON},
		ParameterValues: map[string]*api.DXAPIEndPointRequestParameterValue{},
		LocalData:       utils.JSON{"user_id": int64(7)},
	}
	aepr.ParameterValues["new"] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: utils.JSON{
		"fullname":                     "Renamed",
		"uid":                          "forged-uid",
		"is_deleted":                   true,
		"created_at":                   "2000-01-01T00:00:00Z",
		"created_by_user_nameid":       "forged-creator",
		"last_modified_by_user_id":     "forged-id",
		"last_modified_by_user_nameid": "forged-modifier",
	}}
	if err := (&DxmSelf{}).SelfProfileEdit(aepr); err != nil {
		t.Fatalf("edit failed: %v (status %d) %s", err, rec.Code, rec.Body.String())
	}

	var fullname, uid, createdBy string
	var isDeleted bool
	var lastModifiedBy *string
	if err := d.Connection.QueryRow(`SELECT fullname, uid, is_deleted, created_by_user_nameid, last_modified_by_user_nameid FROM `+schema+`.user WHERE id = 7`).
		Scan(&fullname, &uid, &isDeleted, &createdBy, &lastModifiedBy); err != nil {
		t.Fatal(err)
	}
	if fullname != "Renamed" {
		t.Errorf("fullname %q, the allowed field was not written", fullname)
	}
	if uid != "uid-7" || isDeleted || createdBy != "creator" || (lastModifiedBy != nil && *lastModifiedBy == "forged-modifier") {
		t.Errorf("built-in fields written from the request: uid %q, is_deleted %v, created_by %q, last_modified_by %v",
			uid, isDeleted, createdBy, lastModifiedBy)
	}
}
