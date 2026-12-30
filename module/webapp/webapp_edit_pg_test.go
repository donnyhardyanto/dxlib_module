package webapp

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one:
//
//	DXLIB_MODULE_TEST_POSTGRES=127.0.0.1:<port> DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD=... go test ./module/webapp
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
	"github.com/google/uuid"
)

// AppEdit and PageEdit write the fields a request sends in new, never the columns the library sets itself: a
// request that sends is_deleted, uid, created_* or last_modified_by_* leaves them as they were (BUG-028), in
// any case of the name: PostgreSQL folds the unquoted IS_DELETED that dxlib writes to is_deleted (BUG-031).
func TestEditIgnoresBuiltInFields(t *testing.T) {
	addr := os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	tag := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	nameId := "webapp-edit-test-" + tag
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
	schema := "webapp_" + tag
	columns := `id bigserial PRIMARY KEY,
			uid text NOT NULL,
			nameid text NOT NULL,
			is_deleted boolean NOT NULL DEFAULT false,
			created_at timestamptz NOT NULL DEFAULT '2026-01-01T00:00:00Z',
			created_by_user_nameid text NOT NULL DEFAULT 'creator',
			last_modified_at timestamptz,
			last_modified_by_user_id text,
			last_modified_by_user_nameid text`
	for _, q := range []string{
		"CREATE SCHEMA " + schema,
		"CREATE TABLE " + schema + ".app (" + columns + ")",
		"CREATE TABLE " + schema + ".page (" + columns + ", app_id bigint, content text)",
		"INSERT INTO " + schema + ".app (id, uid, nameid) VALUES (7, 'uid-7', 'app-7')",
		"INSERT INTO " + schema + ".page (id, uid, nameid, app_id, content) VALUES (7, 'uid-7', 'page-7', 7, 'old')",
	} {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() { _, _ = d.Connection.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE") })

	w := &DxmWebapp{
		App: tables.NewDXTableSimple(nameId, schema+".app", schema+".app", schema+".app",
			"id", "uid", "nameid", "data", nil, nil, nil, nil, nil),
		Page: tables.NewDXTableSimple(nameId, schema+".page", schema+".page", schema+".page",
			"id", "uid", "nameid", "data", nil, nil, nil, nil, nil),
	}
	for name, c := range map[string]struct {
		table   string
		handler func(*api.DXAPIEndPointRequest) error
	}{
		"AppEdit":  {"app", w.AppEdit},
		"PageEdit": {"page", w.PageEdit},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			var rw http.ResponseWriter = rec
			aepr := &api.DXAPIEndPointRequest{
				Context:         context.Background(),
				Request:         httptest.NewRequest(http.MethodPost, "/edit", nil),
				ResponseWriter:  &rw,
				EndPoint:        &api.DXAPIEndPoint{EndPointType: api.EndPointTypeHTTPJSON},
				ParameterValues: map[string]*api.DXAPIEndPointRequestParameterValue{},
			}
			aepr.ParameterValues["id"] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: int64(7)}
			aepr.ParameterValues["new"] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: utils.JSON{
				"nameid":                       "renamed",
				"UID":                          "forged-uid",
				"IS_DELETED":                   true,
				"Created_At":                   "2000-01-01T00:00:00Z",
				"created_by_user_nameid":       "forged-creator",
				"last_modified_by_user_id":     "forged-id",
				"Last_Modified_By_User_Nameid": "forged-modifier",
				c.table + ".is_deleted":        true,
			}}
			if err := c.handler(aepr); err != nil {
				t.Fatalf("edit failed: %v (status %d) %s", err, rec.Code, rec.Body.String())
			}
			var nameid, uid, createdBy, createdAt string
			var isDeleted bool
			var lastModifiedBy, lastModifiedById *string
			if err := d.Connection.QueryRow(`SELECT nameid, uid, is_deleted, created_by_user_nameid, last_modified_by_user_nameid,
				to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), last_modified_by_user_id FROM `+schema+`.`+c.table+` WHERE id = 7`).
				Scan(&nameid, &uid, &isDeleted, &createdBy, &lastModifiedBy, &createdAt, &lastModifiedById); err != nil {
				t.Fatal(err)
			}
			if nameid != "renamed" {
				t.Errorf("nameid %q, the allowed field was not written", nameid)
			}
			forged := func(p *string, v string) bool { return p != nil && *p == v }
			if uid != "uid-7" || isDeleted || createdBy != "creator" || createdAt != "2026-01-01" ||
				forged(lastModifiedBy, "forged-modifier") || forged(lastModifiedById, "forged-id") {
				t.Errorf("built-in fields written from the request: uid %q, is_deleted %v, created_by %q, created_at %s, last_modified_by %v, last_modified_by_user_id %v",
					uid, isDeleted, createdBy, createdAt, deref(lastModifiedBy), deref(lastModifiedById))
			}
		})
	}
}

func deref(p *string) string {
	if p == nil {
		return "NULL"
	}
	return *p
}
