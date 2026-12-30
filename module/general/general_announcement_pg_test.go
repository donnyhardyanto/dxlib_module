package general

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one:
//
//	DXLIB_MODULE_TEST_POSTGRES=127.0.0.1:<port> DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD=... go test ./module/general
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
	"github.com/google/uuid"
)

// The picture handlers of a soft-deleted announcement, and of one that does not exist, answer 404 and touch no
// object storage: a deleted announcement's picture can no longer be read or replaced (BUG-030).
func TestAnnouncementPictureOfADeletedAnnouncementIsNotFound(t *testing.T) {
	addr := os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	tag := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	nameId := "general-announcement-test-" + tag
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
	schema := "general_" + tag
	table := schema + ".announcement"
	for _, q := range []string{
		"CREATE SCHEMA " + schema,
		"CREATE TABLE " + table + ` (id bigserial PRIMARY KEY, uid text NOT NULL, title text, content text,
			is_deleted boolean NOT NULL DEFAULT false)`,
		"INSERT INTO " + table + " (id, uid, title, is_deleted) VALUES (7, 'uid-7', 'deleted', true)",
	} {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() { _, _ = d.Connection.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE") })

	// AnnouncementPicture stays nil: a handler that gets past the lookup panics on it.
	g := &DxmGeneral{Announcement: tables.NewDXTableSimple(nameId, table, table, table,
		"id", "uid", "uid", "data", nil, nil, nil, nil, nil)}
	byId := map[string]func(*api.DXAPIEndPointRequest) error{
		"AnnouncementPictureUpdate":                  g.AnnouncementPictureUpdate,
		"AnnouncementPictureUpdateFileContentBase64": g.AnnouncementPictureUpdateFileContentBase64,
		"AnnouncementPictureDownloadSource":          g.AnnouncementPictureDownloadSource,
		"AnnouncementPictureDownloadSmall":           g.AnnouncementPictureDownloadSmall,
		"AnnouncementPictureDownloadMedium":          g.AnnouncementPictureDownloadMedium,
		"AnnouncementPictureDownloadBig":             g.AnnouncementPictureDownloadBig,
	}
	byUid := map[string]func(*api.DXAPIEndPointRequest) error{
		"AnnouncementPictureUpdateFileContentBase64ByUid": g.AnnouncementPictureUpdateFileContentBase64ByUid,
		"AnnouncementPictureDownloadSourceByUid":          g.AnnouncementPictureDownloadSourceByUid,
		"AnnouncementPictureDownloadSmallByUid":           g.AnnouncementPictureDownloadSmallByUid,
		"AnnouncementPictureDownloadMediumByUid":          g.AnnouncementPictureDownloadMediumByUid,
		"AnnouncementPictureDownloadBigByUid":             g.AnnouncementPictureDownloadBigByUid,
	}
	run := func(t *testing.T, handler func(*api.DXAPIEndPointRequest) error, key string, value any) {
		rec := httptest.NewRecorder()
		var rw http.ResponseWriter = rec
		aepr := &api.DXAPIEndPointRequest{
			Context:         context.Background(),
			Request:         httptest.NewRequest(http.MethodPost, "/picture", nil),
			ResponseWriter:  &rw,
			EndPoint:        &api.DXAPIEndPoint{EndPointType: api.EndPointTypeHTTPJSON},
			ParameterValues: map[string]*api.DXAPIEndPointRequestParameterValue{},
		}
		aepr.ParameterValues[key] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: value}
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("got past the lookup (panicked on the nil picture storage): %v", r)
				}
			}()
			err = handler(aepr)
		}()
		if err == nil || rec.Code != http.StatusNotFound || !strings.Contains(err.Error(), "RECORD_NOT_FOUND") {
			t.Fatalf("got %v, status %d, want 404 RECORD_NOT_FOUND", err, rec.Code)
		}
	}
	for name, h := range byId {
		t.Run(name+" deleted", func(t *testing.T) { run(t, h, "id", int64(7)) })
		t.Run(name+" absent", func(t *testing.T) { run(t, h, "id", int64(8)) })
	}
	for name, h := range byUid {
		t.Run(name+" deleted", func(t *testing.T) { run(t, h, "uid", "uid-7") })
		t.Run(name+" absent", func(t *testing.T) { run(t, h, "uid", "uid-8") })
	}
}
