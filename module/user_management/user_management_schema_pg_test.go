package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it (see
// user_management_rehash_pg_test.go). The name of the schema is fixed, so each test has a database of its own.

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	dxlibLog "github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/secure_memory"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	pgForeignKeyViolation = "23503"
	pgUniqueViolation     = "23505"
	pgCheckViolation      = "23514"
)

// schemaStore is a module on an empty database that holds what PostgreSQLSchema makes.
type schemaStore struct {
	t  *testing.T
	um *DxmUserManagement
	d  *databases.DXDatabase
}

func newSchemaStore(t *testing.T, key *databases.EncryptionKeyDef, membershipType UserOrganizationMembershipType) *schemaStore {
	t.Helper()
	_, admin, name := newPGTestDatabase(t, "schema-admin")
	if _, err := admin.Connection.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	nameId := "user-management-schema-" + name
	d := databases.Manager.NewDatabase(nameId, false, false)
	d.DatabaseType = base.DXDatabaseTypePostgreSQL
	d.Address, d.UserName, d.UserPassword, d.ConnectionOptions = admin.Address, admin.UserName, admin.UserPassword, admin.ConnectionOptions
	d.DatabaseName = name
	d.IsConfigured = true
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString, d.NonSensitiveConnectionString = cs, "test"
	if err := d.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.Disconnect()
		if _, err := admin.Connection.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Errorf("DROP DATABASE %s: %v", name, err)
		}
	})
	um := &DxmUserManagement{UserOrganizationMembershipType: membershipType}
	um.Init(nameId, key)
	s := &schemaStore{t, um, d}
	s.install()
	return s
}

// install runs the text of PostgreSQLSchema in one transaction, as its documentation says.
func (s *schemaStore) install() {
	s.t.Helper()
	tx, err := s.d.Connection.Begin()
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec(postgreSQLSchema(s.t, s.um)); err != nil {
		s.t.Fatalf("the text of PostgreSQLSchema: %v", err)
	}
	if err = tx.Commit(); err != nil {
		s.t.Fatal(err)
	}
}

func (s *schemaStore) exec(q string, args ...any) {
	s.t.Helper()
	if _, err := s.d.Connection.Exec(q, args...); err != nil {
		s.t.Fatalf("%s: %v", q, err)
	}
}

// refused runs q and checks that the database stops it with the SQLSTATE code.
func (s *schemaStore) refused(code, q string, args ...any) {
	s.t.Helper()
	_, err := s.d.Connection.Exec(q, args...)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		s.t.Errorf("%s: error %v, want SQLSTATE %s", q, err, code)
	}
}

// text reads one value as text; a NULL is "<null>".
func (s *schemaStore) text(q string, args ...any) string {
	s.t.Helper()
	var v sql.NullString
	if err := s.d.Connection.QueryRow(q, args...).Scan(&v); err != nil {
		s.t.Fatalf("%s: %v", q, err)
	}
	if !v.Valid {
		return "<null>"
	}
	return v.String
}

func (s *schemaStore) id(q string, args ...any) int64 {
	s.t.Helper()
	var id int64
	if err := s.d.Connection.QueryRow(q, args...).Scan(&id); err != nil {
		s.t.Fatalf("%s: %v", q, err)
	}
	return id
}

// want compares the text of one value.
func (s *schemaStore) want(want, q string, args ...any) {
	s.t.Helper()
	if got := s.text(q, args...); got != want {
		s.t.Errorf("%s: %q, want %q", q, got, want)
	}
}

// call runs a handler as a member of the root organization and gives the body of its answer, which must be 200.
func (s *schemaStore) call(handler func(*api.DXAPIEndPointRequest) error, params map[string]any) string {
	s.t.Helper()
	aepr, rec := organizationRequest(rootOrganizationId, params)
	if err := handler(aepr); err != nil || rec.Code != http.StatusOK {
		s.t.Fatalf("%v: error %v, status %d, answer %s", params, err, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// notFound runs a handler that must answer 404.
func (s *schemaStore) notFound(handler func(*api.DXAPIEndPointRequest) error, params map[string]any) {
	s.t.Helper()
	aepr, rec := organizationRequest(rootOrganizationId, params)
	if err := handler(aepr); err == nil || rec.Code != http.StatusNotFound {
		s.t.Errorf("%v: error %v, status %d, want 404", params, err, rec.Code)
	}
}

// fill makes two organizations (1 is the root), two roles, a privilege and a user, with the ids 1 and 2.
func (s *schemaStore) fill() {
	s.t.Helper()
	s.exec(`INSERT INTO user_management.organization (code, name, type) VALUES ('root', 'Root', 'ROOT')`)
	s.exec(`INSERT INTO user_management.organization (code, name, type, parent_id) VALUES ('north', 'North', 'UNIT', 1)`)
	s.exec(`INSERT INTO user_management.role (nameid, name) VALUES ('ADMIN', 'Administrator')`)
	s.exec(`INSERT INTO user_management.role (nameid, name, parent_id) VALUES ('CLERK', 'Clerk', 1)`)
	s.exec(`INSERT INTO user_management.privilege (nameid, name) VALUES ('ORDER.READ', 'Read orders')`)
	s.exec(`INSERT INTO user_management.user (loginid) VALUES ('first')`)
}

func userParameters(loginId string, more map[string]any) map[string]any {
	params := map[string]any{"loginid": loginId, "email": loginId + "@example.com", "fullname": "Some One", "phonenumber": "0800",
		"password": "correct horse", "attribute": nil, "identity_number": nil, "identity_type": nil, "gender": nil, "address_on_identity_card": nil}
	for k, v := range more {
		params[k] = v
	}
	return params
}

func passwordKey(t *testing.T) *databases.EncryptionKeyDef {
	t.Helper()
	const memoryKey = "user-management-schema-test-key"
	if err := secure_memory.Manager.Store(memoryKey, []byte("a key for the test")); err != nil {
		t.Fatal(err)
	}
	return &databases.EncryptionKeyDef{SecureMemoryKey: memoryKey, SessionKey: testPasswordSessionKey}
}

// Each column that Init names is in the database: a search, a filter, an order or a download by it works.
func TestPostgreSQLSchemaHasTheColumnsOfInit(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	for _, table := range schemaTables(s.um) {
		t.Run(table.field, func(t *testing.T) {
			raw := table.raw
			read := slices.Concat(raw.SearchTextFieldNames, raw.OrderByFieldNames, raw.FilterableFieldNames, raw.DownloadableOrderByFieldNames)
			written := slices.Concat(raw.ValidationUniqueFieldNameGroups...)
			for _, name := range []string{raw.FieldNameForRowId, raw.FieldNameForRowUid, raw.FieldNameForRowNameId, raw.FieldNameForRowUtag} {
				if name != "" {
					read, written = append(read, name), append(written, name)
				}
			}
			for _, c := range []struct {
				relation string
				columns  []string
			}{{raw.ListViewNameId, read}, {raw.TableNameDirect, written}} {
				for _, column := range c.columns {
					if _, err := s.d.Connection.Exec("SELECT " + column + " FROM " + c.relation); err != nil {
						t.Errorf("%s has no usable column %s: %v", c.relation, column, err)
					}
				}
			}
		})
	}
}

func TestPostgreSQLSchemaCanRunAgain(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	s.exec(`INSERT INTO user_management.user_organization_membership (user_id, organization_id) VALUES (1, 2)`)
	s.exec(`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id) VALUES (1, 2, 1)`)
	s.exec(`INSERT INTO user_management.user_password (user_id, value_encrypted) VALUES (1, '\x01')`)
	s.exec(`INSERT INTO user_management.menu_item (nameid, name, privilege_id) VALUES ('orders', 'Orders', 1)`)
	s.exec(`INSERT INTO user_management.user_identity_provider (nameid, name, issuer_address, user_claim_name) VALUES ('p', 'P', 'https://login.example.com', 'sub')`)
	s.exec(`INSERT INTO user_management.user_identity (user_id, user_identity_provider_id, provider_user_id) VALUES (1, 1, 'a')`)
	s.exec(`INSERT INTO user_management.user_session_detail (session_id, user_id, client_address, start_time, expires_at) VALUES ('s', 1, '192.0.2.1', now(), now())`)

	content := func() map[string]string {
		rows, err := s.d.Connection.Query(`SELECT tablename FROM pg_tables WHERE schemaname = 'user_management'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		found := map[string]string{}
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
		for _, name := range names {
			found[name] = s.text(`SELECT coalesce(string_agg(x::text, E'\n' ORDER BY x::text), '') FROM user_management."` + name + `" x`)
		}
		found["indexes"] = s.text(`SELECT string_agg(indexdef, E'\n' ORDER BY indexdef) FROM pg_indexes WHERE schemaname = 'user_management'`)
		found["constraints"] = s.text(`SELECT string_agg(conrelid::regclass || ' ' || conname, E'\n' ORDER BY conrelid::regclass::text, conname) FROM pg_constraint WHERE connamespace = 'user_management'::regnamespace`)
		return found
	}
	before := content()
	if n := len(before); n != 18+2 {
		t.Errorf("%d tables, want 18", n-2)
	}
	s.install()
	if after := content(); !reflect.DeepEqual(before, after) {
		t.Errorf("the second run changed the database:\nbefore %v\nafter  %v", before, after)
	}

	// A database from before the column ip_address_web_app gets it, and keeps its rows.
	s.exec(`ALTER TABLE user_management.user_session_detail DROP COLUMN ip_address_web_app`)
	s.install()
	if after := content(); !reflect.DeepEqual(before, after) {
		t.Errorf("the upgrade changed more than the column:\nbefore %v\nafter  %v", before, after)
	}
	s.exec(`UPDATE user_management.user_session_detail SET ip_address_web_app = repeat('1', 50)`)
	s.refused("22001", `UPDATE user_management.user_session_detail SET ip_address_web_app = repeat('1', 51)`)
}

// Creates, reads, edits and soft-deletes one of each kind through the module.
func TestPostgreSQLSchemaCarriesTheModule(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	um := s.um
	s.fill()
	const root = rootOrganizationId

	// Organization
	s.call(um.OrganizationCreate, map[string]any{"code": "south", "name": "South", "type": "UNIT", "parent_id": root, "address": "Some Street 1"})
	organizationId := s.id(`SELECT id FROM user_management.organization WHERE code = 'south'`)
	if answer := s.call(um.OrganizationRead, map[string]any{"id": organizationId}); !strings.Contains(answer, `"parent_code":"root"`) {
		t.Errorf("the organization is read as %s", answer)
	}
	s.call(um.OrganizationEdit, map[string]any{"id": organizationId, "new": utils.JSON{"name": "Far South"}})
	s.want("Far South", `SELECT name FROM user_management.v_organization WHERE id = $1`, organizationId)

	// Role
	adminUid := s.text(`SELECT uid FROM user_management.role WHERE id = 1`)
	s.call(um.RoleCreate, map[string]any{"nameid": "SELLER", "name": "Seller", "description": "Sells", "parent_uid": adminUid, "organization_types": []string{"UNIT", "SHOP"}})
	roleId := s.id(`SELECT id FROM user_management.role WHERE nameid = 'SELLER'`)
	s.want("UNIT, SHOP", `SELECT organization_types_text FROM user_management.v_role WHERE id = $1`, roleId)
	s.want("/"+adminUid+"/"+s.text(`SELECT uid FROM user_management.role WHERE id = $1`, roleId), `SELECT absolute_path FROM user_management.v_role WHERE id = $1`, roleId)
	if answer := s.call(um.Role.RequestRead, map[string]any{"id": roleId}); !strings.Contains(answer, `"nameid":"SELLER"`) {
		t.Errorf("the role is read as %s", answer)
	}
	s.call(um.RoleEdit, map[string]any{"id": roleId, "new": utils.JSON{"name": "Reseller", "organization_types": []string{"SHOP"}}})
	s.want("Reseller SHOP", `SELECT name || ' ' || organization_types_text FROM user_management.v_role WHERE id = $1`, roleId)

	// Privilege
	s.call(um.PrivilegeCreate, map[string]any{"nameid": "ORDER.WRITE", "name": "Write orders", "description": ""})
	privilegeId := s.id(`SELECT id FROM user_management.privilege WHERE nameid = 'ORDER.WRITE'`)
	if answer := s.call(um.Privilege.RequestRead, map[string]any{"id": privilegeId}); !strings.Contains(answer, `"nameid":"ORDER.WRITE"`) {
		t.Errorf("the privilege is read as %s", answer)
	}
	s.call(um.Privilege.RequestEdit, map[string]any{"id": privilegeId, "new": utils.JSON{"name": "Change orders"}})
	s.want("Change orders", `SELECT name FROM user_management.v_privilege WHERE id = $1`, privilegeId)

	// Role privilege. A row of a link is edited by moving it to another role.
	s.call(um.RolePrivilegeCreate, map[string]any{"role_id": text(roleId), "privilege_id": text(privilegeId)})
	rolePrivilegeId := s.id(`SELECT id FROM user_management.role_privilege WHERE role_id = $1 AND privilege_id = $2`, roleId, privilegeId)
	if answer := s.call(um.RolePrivilege.RequestRead, map[string]any{"id": rolePrivilegeId}); !strings.Contains(answer, `"privilege_nameid":"ORDER.WRITE"`) {
		t.Errorf("the role privilege is read as %s", answer)
	}
	s.call(um.RolePrivilege.RequestEdit, map[string]any{"id": rolePrivilegeId, "new": utils.JSON{"role_id": int64(2)}})
	s.want("CLERK", `SELECT role_nameid FROM user_management.v_role_privilege WHERE id = $1`, rolePrivilegeId)

	// User, with its organization membership and its role membership
	s.exec(`INSERT INTO user_management.organization_role (organization_id, role_id) VALUES ($1, $2), ($1, 2)`, organizationId, roleId)
	s.call(um.UserCreateV2, userParameters("someone", map[string]any{"organization_id": organizationId, "role_id": roleId, "membership_number": "M-1"}))
	userId := s.id(`SELECT id FROM user_management.user WHERE loginid = 'someone'`)
	if answer := s.call(um.UserRead, map[string]any{"id": userId}); !strings.Contains(answer, `"organization_name":"Far South"`) || !strings.Contains(answer, `"role_nameids_text":"SELLER"`) {
		t.Errorf("the user is read as %s", answer)
	}
	if ok, err := um.UserPasswordVerify(context.Background(), &dxlibLog.Log, userId, "correct horse"); err != nil || !ok {
		t.Errorf("the password of the user: %v, error %v", ok, err)
	}
	s.call(um.UserEdit, map[string]any{"id": userId, "new": utils.JSON{"fullname": "Some Other", "membership_number": "M-2"}})
	s.want("Some Other M-2", `SELECT fullname || ' ' || membership_number FROM user_management.v_user WHERE id = $1`, userId)

	// Organization membership
	membershipId := s.id(`SELECT id FROM user_management.user_organization_membership WHERE user_id = $1`, userId)
	if answer := s.call(um.UserOrganizationMembership.RequestRead, map[string]any{"id": membershipId}); !strings.Contains(answer, `"organization_name":"Far South"`) {
		t.Errorf("the organization membership is read as %s", answer)
	}
	s.call(um.UserOrganizationMembership.RequestEdit, map[string]any{"id": membershipId, "new": utils.JSON{"order_index": int64(4)}})
	s.want("4", `SELECT order_index FROM user_management.v_user_organization_membership WHERE id = $1`, membershipId)

	// Role membership
	s.call(um.UserRoleMembershipCreate, map[string]any{"user_id": userId, "organization_id": organizationId, "role_id": int64(2)})
	s.want("CLERK, SELLER", `SELECT role_nameids_text FROM user_management.v_user WHERE id = $1`, userId)
	roleMembershipId := s.id(`SELECT id FROM user_management.user_role_membership WHERE user_id = $1 AND role_id = 2`, userId)
	if answer := s.call(um.UserRoleMembership.RequestRead, map[string]any{"id": roleMembershipId}); !strings.Contains(answer, `"role_nameid":"CLERK"`) {
		t.Errorf("the role membership is read as %s", answer)
	}
	s.call(um.UserRoleMembership.RequestEdit, map[string]any{"id": roleMembershipId, "new": utils.JSON{"role_id": int64(1)}})
	s.want("ADMIN", `SELECT role_nameid FROM user_management.v_user_role_membership WHERE id = $1`, roleMembershipId)

	// The lists of the module
	for name, list := range map[string]func(*api.DXAPIEndPointRequest) error{"users": um.UserSearchPaging, "organizations": um.OrganizationSearchPaging} {
		answer := s.call(list, map[string]any{"search_text": "South", "row_per_page": int64(10), "page_index": int64(0), "order_by": []any{}})
		if !strings.Contains(answer, "Far South") {
			t.Errorf("the list of %s answers %s", name, answer)
		}
	}

	// Soft delete: the row stays, marked as deleted, and is not read any more
	for _, c := range []struct {
		table        string
		remove, read func(*api.DXAPIEndPointRequest) error
		id           int64
	}{
		{"user_role_membership", um.UserRoleMembershipSoftDelete, um.UserRoleMembership.RequestRead, roleMembershipId},
		{"user_organization_membership", um.UserOrganizationMembership.RequestSoftDelete, um.UserOrganizationMembership.RequestRead, membershipId},
		{"role_privilege", um.RolePrivilege.RequestSoftDelete, um.RolePrivilege.RequestRead, rolePrivilegeId},
		{"privilege", um.Privilege.RequestSoftDelete, um.Privilege.RequestRead, privilegeId},
		{"role", um.Role.RequestSoftDelete, um.Role.RequestRead, roleId},
		{"user", um.UserDelete, um.UserRead, userId},
		{"organization", um.OrganizationDelete, um.OrganizationRead, organizationId},
	} {
		s.call(c.remove, map[string]any{"id": c.id})
		s.want("true", `SELECT is_deleted::text FROM user_management.`+c.table+` WHERE id = $1`, c.id)
		s.notFound(c.read, map[string]any{"id": c.id})
	}
	s.want("DELETED", `SELECT status FROM user_management.user WHERE id = $1`, userId)
	s.want("0", `SELECT cardinality(organization_ids) FROM user_management.v_user WHERE id = $1`, userId)
}

func text(id int64) string { return strconv.FormatInt(id, 10) }

// Without a password key the service has no passwords: users exist, and user_password stays empty.
func TestPostgreSQLSchemaWithoutPasswords(t *testing.T) {
	s := newSchemaStore(t, nil, "")
	s.fill()
	s.want("0", `SELECT count(*) FROM pg_extension WHERE extname = 'pgcrypto'`)
	if answer := s.call(s.um.UserRead, map[string]any{"id": int64(1)}); !strings.Contains(answer, `"loginid":"first"`) {
		t.Errorf("the user without a password is read as %s", answer)
	}
	s.want("0", `SELECT count(*) FROM user_management.v_user_password`)
	s.exec(`INSERT INTO user_management.user_password (user_id, value_encrypted) VALUES (1, '\x01')`)
	s.want("<null>", `SELECT value FROM user_management.v_user_password`)
}

// The password view shows a value only to a reader that has set the key.
func TestPostgreSQLSchemaHidesAPasswordWithoutTheKey(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	err := s.d.Tx(context.Background(), &dxlibLog.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		return s.um.TxUserPasswordCreate(dtx, 1, "correct horse")
	})
	if err != nil {
		t.Fatal(err)
	}
	s.want("<null>", `SELECT value FROM user_management.v_user_password WHERE user_id = 1`)
	if ok, err := s.um.UserPasswordVerify(context.Background(), &dxlibLog.Log, 1, "wrong"); err != nil || ok {
		t.Errorf("a wrong password: %v, error %v", ok, err)
	}
	if ok, err := s.um.UserPasswordVerify(context.Background(), &dxlibLog.Log, 1, "correct horse"); err != nil || !ok {
		t.Errorf("the password: %v, error %v", ok, err)
	}
}

// Every foreign key: a row that names a row which does not exist is stopped.
func TestPostgreSQLSchemaRefusesALinkToNothing(t *testing.T) {
	s := newSchemaStore(t, nil, "")
	s.fill()
	s.exec(`INSERT INTO user_management.user_identity_provider (nameid, name, issuer_address, user_claim_name) VALUES ('p', 'P', 'https://login.example.com', 'sub')`)
	links := 0
	for _, c := range []struct{ table, columns, values, changed string }{
		{"organization", "code, name, type, parent_id", "'x', 'x', 'x', 99", "parent_id"},
		{"role", "nameid, name, parent_id", "'x', 'x', 99", "parent_id"},
		{"menu_item", "nameid, name, parent_id", "'x', 'x', 99", "parent_id"},
		{"menu_item", "nameid, name, privilege_id", "'x', 'x', 99", "privilege_id"},
		{"user_password", "user_id, value_encrypted", `99, '\x01'`, "user_id"},
		{"organization_role", "organization_id, role_id", "99, 1", "organization_id"},
		{"organization_role", "organization_id, role_id", "1, 99", "role_id"},
		{"role_privilege", "role_id, privilege_id", "99, 1", "role_id"},
		{"role_privilege", "role_id, privilege_id", "1, 99", "privilege_id"},
		{"user_organization_membership", "user_id, organization_id", "99, 1", "user_id"},
		{"user_organization_membership", "user_id, organization_id", "1, 99", "organization_id"},
		{"user_role_membership", "user_id, organization_id, role_id", "99, 1, 1", "user_id"},
		{"user_role_membership", "user_id, organization_id, role_id", "1, 99, 1", "organization_id"},
		{"user_role_membership", "user_id, organization_id, role_id", "1, 1, 99", "role_id"},
		{"user_message", "user_id", "99", "user_id"},
		{"user_identity", "user_id, user_identity_provider_id, provider_user_id", "99, 1, 'a'", "user_id"},
		{"user_identity", "user_id, user_identity_provider_id, provider_user_id", "1, 99, 'a'", "user_identity_provider_id"},
		{"user_session_detail", "session_id, user_id, start_time, expires_at", "'a', 99, now(), now()", "user_id"},
	} {
		links++
		s.refused(pgForeignKeyViolation, "INSERT INTO user_management."+c.table+" ("+c.columns+") VALUES ("+c.values+")")
	}
	if n := s.id(`SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND connamespace = 'user_management'::regnamespace`); n != int64(links) {
		t.Errorf("the database has %d foreign keys, and this test checks %d", n, links)
	}
	// A message goes out also when the service has not filled the channel types and the categories
	s.exec(`INSERT INTO user_management.user_message (user_id, user_message_channel_type_id, user_message_category_id) VALUES (1, 1, 9)`)
	// A user with other rows cannot be removed completely
	s.refused(pgForeignKeyViolation, `DELETE FROM user_management.user WHERE id = 1`)
}

func TestPostgreSQLSchemaRefusesAnUnknownState(t *testing.T) {
	s := newSchemaStore(t, nil, "")
	s.fill()
	for _, table := range []string{"user", "organization"} {
		for _, status := range []string{UserStatusSuspended, UserStatusDeleted, UserStatusActive} {
			s.exec(`UPDATE user_management.`+table+` SET status = $1 WHERE id = 1`, status)
		}
		s.refused(pgCheckViolation, `UPDATE user_management.`+table+` SET status = 'ACTVE' WHERE id = 1`)
	}
	aepr, rec := organizationRequest(rootOrganizationId, map[string]any{"id": int64(1), "new": utils.JSON{"status": "ACTVE"}})
	if err := s.um.UserEdit(aepr); err == nil || !strings.Contains(err.Error(), "user_status_known") || rec.Body.Len() != 0 {
		t.Errorf("UserEdit with an unknown state: error %v, answer %s", err, rec.Body.String())
	}
	s.want("ACTIVE", `SELECT status FROM user_management.user WHERE id = 1`)
}

func TestPostgreSQLSchemaUniqueKeys(t *testing.T) {
	s := newSchemaStore(t, nil, "")
	s.fill()
	// A deleted name stays taken
	s.exec(`UPDATE user_management.user SET is_deleted = true, status = 'DELETED', identity_number = '7' WHERE id = 1`)
	s.exec(`UPDATE user_management.role SET is_deleted = true`)
	s.exec(`UPDATE user_management.privilege SET is_deleted = true`)
	s.exec(`UPDATE user_management.organization SET is_deleted = true`)
	for _, q := range []string{
		`INSERT INTO user_management.user (loginid) VALUES ('first')`,
		`INSERT INTO user_management.user (loginid, identity_number) VALUES ('second', '7')`,
		`INSERT INTO user_management.role (nameid, name) VALUES ('CLERK', 'Other')`,
		`INSERT INTO user_management.role (nameid, name) VALUES ('OTHER', 'Clerk')`,
		`INSERT INTO user_management.privilege (nameid, name) VALUES ('ORDER.READ', 'Other')`,
		`INSERT INTO user_management.organization (code, name, type) VALUES ('north', 'Other', 'UNIT')`,
		`INSERT INTO user_management.organization (code, name, type) VALUES ('other', 'North', 'UNIT')`,
	} {
		s.refused(pgUniqueViolation, q)
	}
	// No identity number may repeat
	s.exec(`INSERT INTO user_management.user (loginid, identity_number) VALUES ('a', NULL), ('b', NULL), ('c', ''), ('d', '')`)
	for _, table := range []string{"user_message_channel_type", "user_message_category"} {
		s.exec(`INSERT INTO user_management.` + table + ` (nameid, name) VALUES ('A', 'a')`)
		s.refused(pgUniqueViolation, `INSERT INTO user_management.`+table+` (nameid, name) VALUES ('A', 'b')`)
		s.refused(pgUniqueViolation, `INSERT INTO user_management.`+table+` (nameid, name) VALUES ('B', 'a')`)
	}
	// A menu item keeps its nameid until it is deleted
	s.exec(`INSERT INTO user_management.menu_item (nameid, name) VALUES ('orders', 'Orders')`)
	s.refused(pgUniqueViolation, `INSERT INTO user_management.menu_item (nameid, name) VALUES ('orders', 'Other')`)
	s.exec(`UPDATE user_management.menu_item SET is_deleted = true`)
	s.exec(`INSERT INTO user_management.menu_item (nameid, name) VALUES ('orders', 'Orders')`)
}

// A link that was taken away can be given again, through the module too; a second live one is stopped.
func TestPostgreSQLSchemaLinksCanBeGivenAgain(t *testing.T) {
	s := newSchemaStore(t, nil, "")
	s.fill()
	for table, values := range map[string]string{
		"organization_role (organization_id, role_id)":             "(1, 1)",
		"role_privilege (role_id, privilege_id)":                   "(1, 1)",
		"user_organization_membership (user_id, organization_id)":  "(1, 1)",
		"user_role_membership (user_id, organization_id, role_id)": "(1, 1, 1)",
	} {
		insert := "INSERT INTO user_management." + table + " VALUES " + values
		s.exec(insert)
		s.refused(pgUniqueViolation, insert)
		name, _, _ := strings.Cut(table, " ")
		s.exec("UPDATE user_management." + name + " SET is_deleted = true")
		s.exec(insert)
	}

	give := map[string]any{"user_id": int64(1), "organization_id": int64(1), "role_id": int64(1)}
	live := s.id(`SELECT id FROM user_management.user_role_membership WHERE NOT is_deleted`)
	s.call(s.um.UserRoleMembershipSoftDelete, map[string]any{"id": live})
	s.call(s.um.UserRoleMembershipCreate, give)
	aepr, rec := organizationRequest(rootOrganizationId, give)
	if err := s.um.UserRoleMembershipCreate(aepr); err == nil || rec.Code != http.StatusConflict {
		t.Errorf("a second live role membership: error %v, status %d, want 409", err, rec.Code)
	}
}

func TestPostgreSQLSchemaOrganizationsPerUser(t *testing.T) {
	const (
		secondOrganization = `INSERT INTO user_management.user_organization_membership (user_id, organization_id) VALUES (1, 2)`
		roleInSecond       = `INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id) VALUES (1, 2, 1)`
	)
	start := func(t *testing.T, membershipType UserOrganizationMembershipType) *schemaStore {
		s := newSchemaStore(t, nil, membershipType)
		s.fill()
		s.exec(`INSERT INTO user_management.user_organization_membership (user_id, organization_id) VALUES (1, 1)`)
		s.exec(`INSERT INTO user_management.user_role_membership (user_id, organization_id, role_id) VALUES (1, 1, 1)`)
		return s
	}
	t.Run("multiple", func(t *testing.T) {
		s := start(t, UserOrganizationMembershipTypeMultipleOrganizationPerUser)
		s.exec(secondOrganization)
		s.exec(roleInSecond)
		s.want("{1,2}", `SELECT organization_ids::text FROM user_management.v_user WHERE id = 1`)
	})
	t.Run("single, then multiple", func(t *testing.T) {
		s := start(t, UserOrganizationMembershipTypeSingleOrganizationPerUser)
		s.refused(pgUniqueViolation, secondOrganization)
		s.refused(pgUniqueViolation, roleInSecond)

		// The text alone does not change the type of a database that exists; with the documented DROP INDEX it does
		s.um.SetUserOrganizationMembershipType(UserOrganizationMembershipTypeMultipleOrganizationPerUser)
		s.install()
		s.refused(pgUniqueViolation, secondOrganization)
		s.exec(`DROP INDEX user_management.user_organization_membership_single_key`)
		s.exec(`DROP INDEX user_management.user_role_membership_single_key`)
		s.exec(secondOrganization)
		s.exec(roleInSecond)
	})
}

func TestPostgreSQLSchemaIdentityPhotoAndSessionTables(t *testing.T) {
	s := newSchemaStore(t, nil, "")
	s.fill()
	columns := func(table string) string {
		return s.text(`SELECT string_agg(column_name, ' ' ORDER BY ordinal_position) FROM information_schema.columns WHERE table_schema = 'user_management' AND table_name = $1`, table)
	}
	const audit = " is_deleted created_at created_by_user_id created_by_user_nameid last_modified_at last_modified_by_user_id last_modified_by_user_nameid"
	for table, want := range map[string]string{
		"user_identity_provider": "id uid nameid name issuer_address user_claim_name organization_claim_name" + audit,
		"user_identity":          "id uid user_id user_identity_provider_id provider_organization provider_user_id" + audit,
		"user_photo":             "user_uuid object_key version changed_at",
		"user_photo_file":        "id object_key content_type data",
		"user_session_detail":    "id session_id user_id user_agent client_address start_time expires_at ip_address_web_app",
	} {
		if got := columns(table); got != want {
			t.Errorf("%s has the columns %q, want %q", table, got, want)
		}
	}

	// The name and the address of a provider stay taken when it is deleted
	const provider = `INSERT INTO user_management.user_identity_provider (nameid, name, issuer_address, user_claim_name) VALUES `
	s.exec(provider + `('staff', 'Staff', 'https://staff.example.com', 'sub'), ('partner', 'Partner', 'https://partner.example.com', 'sub')`)
	s.exec(`UPDATE user_management.user_identity_provider SET is_deleted = true WHERE nameid = 'partner'`)
	s.refused(pgUniqueViolation, provider+`('partner', 'Other', 'https://other.example.com', 'sub')`)
	s.refused(pgUniqueViolation, provider+`('other', 'Other', 'https://partner.example.com', 'sub')`)

	// One person at a provider is one user, and can be linked again after the link was removed
	const person = `INSERT INTO user_management.user_identity (user_id, user_identity_provider_id, provider_user_id) VALUES `
	s.exec(`INSERT INTO user_management.user (loginid) VALUES ('second')`)
	s.exec(person + `(1, 1, '8f3a')`)
	s.exec(person + `(1, 2, '8f3a')`) // the same text at another provider is another person
	s.refused(pgUniqueViolation, person+`(2, 1, '8f3a')`)
	s.exec(`UPDATE user_management.user_identity SET is_deleted = true WHERE user_identity_provider_id = 1`)
	s.exec(person + `(2, 1, '8f3a')`)

	const session = `INSERT INTO user_management.user_session_detail (session_id, user_id, start_time, expires_at) VALUES ('c0ffee', 1, now(), now())`
	s.exec(session)
	s.refused(pgUniqueViolation, session)

	const photo = `INSERT INTO user_management.user_photo (user_uuid, object_key, version, changed_at) SELECT uid::uuid, '', 1, now() FROM user_management.user WHERE id = 1`
	s.exec(photo)
	s.refused(pgUniqueViolation, photo)
	const file = `INSERT INTO user_management.user_photo_file (object_key, content_type, data) VALUES ('k', 'image/webp', '\x01')`
	s.exec(file)
	s.refused(pgUniqueViolation, file)
}

// A loop in the parents of the roles does not hang v_role.
func TestPostgreSQLSchemaRolePathEndsInALoop(t *testing.T) {
	s := newSchemaStore(t, nil, "")
	s.fill()
	s.exec(`UPDATE user_management.role SET parent_id = 2 WHERE id = 1`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var n int
	err := s.d.Connection.QueryRowContext(ctx, `SELECT count(*) FROM user_management.v_role WHERE absolute_path LIKE '/%/%'`).Scan(&n)
	if err != nil || n != 2 {
		t.Errorf("%d roles with a path, error %v, want 2", n, err)
	}
}
