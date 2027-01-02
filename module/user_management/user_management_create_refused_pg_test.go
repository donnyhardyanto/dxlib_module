package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it (see
// user_management_rehash_pg_test.go).

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
)

// createCase is a handler that makes a role or a user, and the tables in which it makes a row.
type createCase struct {
	handler handler
	params  func(t *testing.T) map[string]any
	tables  []*tables.DXTable
}

// createCases are the handlers on a store that has a row in each of their tables.
func createCases(t *testing.T) (*schemaStore, map[string]createCase) {
	t.Helper()
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	um := s.um
	inRoot := map[string]any{"organization_id": int64(1), "role_id": int64(1), "membership_number": "7"}
	s.call(um.UserCreateV2, userParameters("earlier", inRoot))

	parentUid := s.text(`SELECT uid FROM user_management.role WHERE id = 1`)
	memberships := []*tables.DXTable{um.User, um.UserOrganizationMembership, um.UserRoleMembership}
	withPassword := []*tables.DXTable{um.User, um.UserOrganizationMembership, um.UserRoleMembership, um.UserPassword}
	return s, map[string]createCase{
		"RoleCreate": {um.RoleCreate, func(*testing.T) map[string]any {
			return map[string]any{"nameid": "SELLER", "name": "Seller", "description": "Sells", "parent_uid": parentUid, "organization_types": []string{"SHOP"}}
		}, []*tables.DXTable{um.Role}},
		// A request uses up its pre-key, also when it is refused
		"UserCreate": {um.UserCreate, func(t *testing.T) map[string]any {
			_, more := newUserCreatePreKey(t, um)
			return userParameters("ana", more)
		}, withPassword},
		"UserCreateV2":              {um.UserCreateV2, func(*testing.T) map[string]any { return userParameters("ana", inRoot) }, withPassword},
		"UserCreateWithoutPassword": {um.UserCreateWithoutPassword, func(*testing.T) map[string]any { return withoutPassword("ana", inRoot) }, memberships},
	}
}

// createdRows counts the rows of each table in which a create makes one.
func (s *schemaStore) createdRows() string {
	s.t.Helper()
	return s.text(`SELECT concat_ws(' ', (SELECT count(*) FROM user_management.role), (SELECT count(*) FROM user_management.user),
		(SELECT count(*) FROM user_management.user_organization_membership), (SELECT count(*) FROM user_management.user_role_membership),
		(SELECT count(*) FROM user_management.user_password))`)
}

// BUG-091: a new row that the database refuses is answered 409 or 422, as an edit of it is, and not 500. The rules are the
// service's own, which the checks of the handlers do not know. Nothing is saved, and no callback runs.
func TestPostgresCreateRefusedByDatabase(t *testing.T) {
	s, creates := createCases(t)
	ran := false
	s.um.OnRoleAfterCreate = func(*api.DXAPIEndPointRequest, *databases.DXDatabaseTx, utils.JSON) error { ran = true; return nil }
	s.um.OnUserAfterCreate = func(*api.DXAPIEndPointRequest, *databases.DXDatabaseTx, utils.JSON, string) error {
		ran = true
		return nil
	}
	s.um.OnUserRoleMembershipAfterCreate = func(*api.DXAPIEndPointRequest, *databases.DXDatabaseTx, utils.JSON, int64) error {
		ran = true
		return nil
	}

	before := s.createdRows()
	for name, create := range creates {
		for _, table := range create.tables {
			fullName := table.GetFullTableName()
			for _, rule := range []struct {
				add, drop string
				status    int
				reason    string
			}{
				// Each new row has the key of the last row
				{fmt.Sprintf(`CREATE UNIQUE INDEX refuse_key ON %s ((true)) WHERE id >= %d`, fullName, s.id(`SELECT max(id) FROM `+fullName)),
					`DROP INDEX user_management.refuse_key`, http.StatusConflict, tables.InsertRefusedReasonDuplicateKey},
				// The rows that are there stay, and each new row is refused
				{`ALTER TABLE ` + fullName + ` ADD CONSTRAINT refuse_check CHECK (false) NOT VALID`,
					`ALTER TABLE ` + fullName + ` DROP CONSTRAINT refuse_check`, http.StatusUnprocessableEntity, tables.InsertRefusedReasonConstraintViolation},
			} {
				t.Run(name+"/"+fullName+"/"+rule.reason, func(t *testing.T) {
					s := &schemaStore{t, s.um, s.d}
					s.exec(rule.add)
					defer s.exec(rule.drop)
					ran = false
					status, body, err := s.send(create.handler, create.params(t))
					s.wantAnswer("a refused row", status, body, rule.status, rule.reason)
					if strings.Contains(body, "refuse_") {
						t.Errorf("the answer shows the message of the database: %s", body)
					}
					var refused *tables.ErrInsertRefused
					if !errors.As(err, &refused) || refused.Table != fullName {
						t.Errorf("error %v, want a refused row of %s", err, fullName)
					}
					if ran {
						t.Error("a callback ran")
					}
					if after := s.createdRows(); after != before {
						t.Errorf("the numbers of rows are %s, before %s", after, before)
					}
				})
			}
		}
	}
}

// UserCreate does not look for the identity number first, as UserCreateV2 does. The unique index of the module refuses it.
func TestPostgresUserCreateIdentityNumberInUse(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	create := func(loginId string, wantStatus int, wantReason string) {
		t.Helper()
		_, more := newUserCreatePreKey(t, s.um)
		more["identity_number"] = "3171"
		status, body, _ := s.send(s.um.UserCreate, userParameters(loginId, more))
		s.wantAnswer(loginId, status, body, wantStatus, wantReason)
	}
	create("ana", http.StatusOK, "uid")
	create("budi", http.StatusConflict, tables.InsertRefusedReasonDuplicateKey)
	s.want("0", `SELECT count(*) FROM user_management.user WHERE loginid = 'budi'`)
}

// A row of the service's own table that the database refuses in a callback is the service's to answer.
func TestPostgresCreateCallbackRefusedByDatabase(t *testing.T) {
	s, creates := createCases(t)
	s.exec(`CREATE TABLE service_side (id bigint PRIMARY KEY)`)
	twice := func(dtx *databases.DXDatabaseTx) error {
		_, err := dtx.Exec(`INSERT INTO service_side (id) VALUES (1), (1)`)
		return err
	}
	onRole := func(_ *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, _ utils.JSON) error { return twice(dtx) }
	onUser := func(_ *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, _ utils.JSON, _ string) error {
		return twice(dtx)
	}
	onMembership := func(_ *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, _ utils.JSON, _ int64) error {
		return twice(dtx)
	}

	before := s.createdRows()
	check := func(what string, create createCase) {
		t.Helper()
		status, body, err := s.send(create.handler, create.params(t))
		var refused *tables.ErrInsertRefused
		if status != http.StatusInternalServerError || !databases.IsDuplicateKeyError(err) || errors.As(err, &refused) {
			t.Errorf("%s: answer %d %s, error %v, want 500 and the error as it is", what, status, body, err)
		}
		if after := s.createdRows(); after != before {
			t.Errorf("%s: the numbers of rows are %s, before %s", what, after, before)
		}
	}
	for name, create := range creates {
		if name == "RoleCreate" {
			s.um.OnRoleAfterCreate = onRole
			check("OnRoleAfterCreate", create)
			continue
		}
		s.um.OnUserAfterCreate, s.um.OnUserRoleMembershipAfterCreate = onUser, nil
		check(name+", OnUserAfterCreate", create)
		s.um.OnUserAfterCreate, s.um.OnUserRoleMembershipAfterCreate = nil, onMembership
		check(name+", OnUserRoleMembershipAfterCreate", create)
	}
}
