package self

// This test runs against a real PostgreSQL, see self_profile_edit_pg_test.go. Without it the test is skipped.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/tables"
	dxlibTypes "github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib/utils"
	utilsHttp "github.com/donnyhardyanto/dxlib/utils/http"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
	"github.com/google/uuid"
)

// profileEditSent is a new value for each column of the user table that the library does not set itself, and for a
// column that a service added to the table.
var profileEditSent = utils.JSON{
	"loginid":                  "other-loginid",
	"fullname":                 "Other Name",
	"email":                    "other@example.com",
	"phonenumber":              "+620000000002",
	"status":                   "SUSPENDED",
	"attribute":                "other attribute",
	"identity_number":          "2222",
	"identity_type":            "OTHER",
	"address_on_identity_card": "other address",
	"gender":                   "other",
	"language":                 "id",
	"ldap_loginid":             "other-ldap",
	"loginid_sync_to":          "EMAIL",
	"is_organic":               true,
	"is_avatar_exist":          true,
	"must_change_password":     false,
	"service_column":           "other service value",
}

// profileEditAccountColumns are the columns that say who the account is and whether it can be used. The user must not
// change them through the own profile.
var profileEditAccountColumns = []string{
	"is_avatar_exist", "is_organic", "ldap_loginid", "loginid", "loginid_sync_to", "must_change_password", "status",
}

// newProfileEditUser makes a user table with the columns of the PostgreSQL schema of user_management and one column of
// a service, with the user 7, and returns a function that reads that row.
func newProfileEditUser(t *testing.T) func() map[string]any {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	tag := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	nameId := "self-profile-edit-fields-test-" + tag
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
	d.ConnectionString, d.NonSensitiveConnectionString = cs, "test"
	if err := d.Connect(); err != nil {
		t.Fatal(err)
	}
	schema := "self_fields_" + tag
	t.Cleanup(func() {
		_, _ = d.Connection.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		_ = d.Disconnect() // the server takes 100 connections, fewer than all tests together hold open
	})
	for _, q := range []string{
		"CREATE SCHEMA " + schema,
		`CREATE TABLE ` + schema + `.user (
			id bigint PRIMARY KEY, uid text NOT NULL, loginid text NOT NULL UNIQUE, fullname text, email text,
			phonenumber text, status text NOT NULL, attribute text, identity_number text, identity_type text,
			address_on_identity_card text, gender text, language text, ldap_loginid text, loginid_sync_to text NOT NULL,
			is_organic boolean NOT NULL, is_avatar_exist boolean NOT NULL, must_change_password boolean NOT NULL,
			service_column text, is_deleted boolean NOT NULL DEFAULT false,
			created_at timestamptz NOT NULL DEFAULT now(), created_by_user_id text, created_by_user_nameid text,
			last_modified_at timestamptz NOT NULL DEFAULT now(), last_modified_by_user_id text,
			last_modified_by_user_nameid text)`,
		`INSERT INTO ` + schema + `.user VALUES (7, 'uid-7', 'someone', 'Some One', 'someone@example.com',
			'+620000000001', 'ACTIVE', 'attribute', '1111', 'CARD', 'address', 'gender', 'en', 'ldap', 'NONE',
			false, false, true, 'service value')`,
	} {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	saved := user_management.ModuleUserManagement.User
	t.Cleanup(func() { user_management.ModuleUserManagement.User = saved })
	table := schema + ".user"
	user_management.ModuleUserManagement.User = tables.NewDXTableSimple(nameId, table, table, table, "id", "uid", "loginid",
		"data", nil, nil, nil, nil, nil)

	return func() map[string]any {
		t.Helper()
		var text string
		if err := d.Connection.QueryRow("SELECT row_to_json(u)::text FROM " + table + " u WHERE id = 7").Scan(&text); err != nil {
			t.Fatal(err)
		}
		row := map[string]any{}
		if err := json.Unmarshal([]byte(text), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
}

// editOwnProfile sends new to an endpoint of SelfProfileEdit that declares it as parameter, with the parameter
// checks of a real request.
func editOwnProfile(t *testing.T, parameter api.DXAPIEndPointParameter, new utils.JSON) {
	t.Helper()
	body, err := json.Marshal(utils.JSON{"new": new})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/self/profile/edit", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	endPoint := &api.DXAPIEndPoint{
		Owner: &api.DXAPI{NameId: "self-profile-edit-test"},
		Uri:   "/self/profile/edit", Method: http.MethodPost, EndPointType: api.EndPointTypeHTTPJSON,
		RequestContentType: utilsHttp.RequestContentTypeApplicationJSON, Parameters: []api.DXAPIEndPointParameter{parameter},
	}
	aepr := endPoint.NewEndPointRequest(context.Background(), rec, req)
	if err := aepr.PreProcessRequest(); err != nil {
		t.Fatalf("the request was refused: %v (status %d) %s", err, rec.Code, rec.Body.String())
	}
	aepr.LocalData["user_id"] = int64(7)
	if err := (&DxmSelf{}).SelfProfileEdit(aepr); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("edit: error %v, status %d, answer %s", err, rec.Code, rec.Body.String())
	}
}

// changedColumns names the columns that differ, without the audit columns that each edit sets.
func changedColumns(before, after map[string]any) []string {
	changed := []string{}
	for name := range before {
		if !strings.HasPrefix(name, "last_modified_") && !reflect.DeepEqual(before[name], after[name]) {
			changed = append(changed, name)
		}
	}
	sort.Strings(changed)
	return changed
}

// A user changes the own profile, and never the columns of the account, whatever the endpoint lets through.
func TestSelfProfileEditFieldsAUserCanChange(t *testing.T) {
	passthrough := api.DXAPIEndPointParameter{NameId: "new", Type: dxlibTypes.APIParameterTypeJSONPassthrough, IsMustExist: true}
	upperCase := utils.JSON{}
	withTable := utils.JSON{"fullname": "Other Name", "user.is_deleted": true, "User.Uid": "other-uid"}
	for _, name := range profileEditAccountColumns {
		withTable["user."+name] = profileEditSent[name]
	}
	profileColumns := []string{}
	for name, value := range profileEditSent {
		upperCase[strings.ToUpper(name)] = value
		if i := sort.SearchStrings(profileEditAccountColumns, name); i == len(profileEditAccountColumns) || profileEditAccountColumns[i] != name {
			profileColumns = append(profileColumns, name)
		}
	}
	sort.Strings(profileColumns)
	for _, c := range []struct {
		name      string
		parameter api.DXAPIEndPointParameter
		new       utils.JSON
		want      []string
	}{
		{"the endpoint declares three profile fields", api.DXAPIEndPointParameter{
			NameId: "new", Type: dxlibTypes.APIParameterTypeJSON, IsMustExist: true, Children: []api.DXAPIEndPointParameter{
				{NameId: "email", Type: dxlibTypes.APIParameterTypeEmail},
				{NameId: "fullname", Type: dxlibTypes.APIParameterTypeString},
				{NameId: "phonenumber", Type: dxlibTypes.APIParameterTypePhoneNumber},
			}}, profileEditSent, []string{"email", "fullname", "phonenumber"}},
		{"the endpoint declares the status", api.DXAPIEndPointParameter{
			NameId: "new", Type: dxlibTypes.APIParameterTypeJSON, IsMustExist: true, Children: []api.DXAPIEndPointParameter{
				{NameId: "fullname", Type: dxlibTypes.APIParameterTypeString},
				{NameId: "status", Type: dxlibTypes.APIParameterTypeString},
			}}, profileEditSent, []string{"fullname"}},
		{"the endpoint passes all fields through", passthrough, profileEditSent, profileColumns},
		{"the endpoint passes all fields through, upper case names", passthrough, upperCase, profileColumns},
		{"the endpoint passes all fields through, the table name in front", passthrough, withTable, []string{"fullname"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			readRow := newProfileEditUser(t)
			before := readRow()
			editOwnProfile(t, c.parameter, c.new)
			if got := changedColumns(before, readRow()); !reflect.DeepEqual(got, c.want) {
				t.Errorf("the user changed %v\nwant           %v", got, c.want)
			}
		})
	}
}
