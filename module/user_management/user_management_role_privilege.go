package user_management

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
	utilsJson "github.com/donnyhardyanto/dxlib/utils/json"
)

func (um *DxmUserManagement) RolePrivilegeCreate(aepr *api.DXAPIEndPointRequest) (err error) {
	_, roleId, err := aepr.GetParameterValueAsString("role_id")
	if err != nil {
		return err
	}
	_, privilegeId, err := aepr.GetParameterValueAsString("privilege_id")
	if err != nil {
		return err
	}
	if um.CallerMustHoldGivenPrivileges {
		err = um.rolePrivilegeCreateHeld(aepr, roleId, privilegeId)
	} else {
		err = um.refuseDeletedRoleOrPrivilegeText(aepr, roleId, privilegeId)
		if err == nil {
			_, err = um.RolePrivilege.DoCreate(aepr, map[string]any{
				"role_id":      roleId,
				"privilege_id": privilegeId,
			})
		}
	}
	if err != nil {
		return err
	}
	// Live sessions of the role's members pick up the privilege on their next request
	if roleIdAsInt64, parseErr := strconv.ParseInt(roleId, 10, 64); parseErr == nil {
		um.IncrementPrivilegeVersionForRole(aepr.Context, &aepr.Log, roleIdAsInt64)
	}
	return nil
}

const operationAddPrivilege = "adding a privilege to a role"

// refuseDeletedRoleOrPrivilege returns a 422 when the role or the privilege is marked as deleted. One that is not there
// at all is left to the database, which refuses it.
func (um *DxmUserManagement) refuseDeletedRoleOrPrivilege(dtx *databases.DXDatabaseTx, roleId, privilegeId int64) error {
	for _, c := range []struct {
		table  *tables.DXTable
		id     int64
		entity string
		reason string
	}{{um.Role, roleId, "role", "ROLE_NOT_FOUND"}, {um.Privilege, privilegeId, "privilege", "PRIVILEGE_NOT_FOUND"}} {
		_, row, err := c.table.TxGetByIdNotDeleted(dtx, c.id, "id")
		if err != nil {
			return err
		}
		if row != nil {
			continue
		}
		if _, row, err = c.table.DXRawTable.TxGetById(dtx, c.id, "id"); err != nil {
			return err
		}
		if row != nil {
			return api.NewAPIError(http.StatusUnprocessableEntity, c.reason, operationAddPrivilege,
				fmt.Errorf("the %s with the id %d is deleted", c.entity, c.id), "nothing was changed; send the id of a "+c.entity+" that is not deleted")
		}
	}
	return nil
}

// refuseDeletedRoleOrPrivilegeText is refuseDeletedRoleOrPrivilege for the ids as the request has them. An id that is not
// a number is left to the database.
func (um *DxmUserManagement) refuseDeletedRoleOrPrivilegeText(aepr *api.DXAPIEndPointRequest, roleIdText, privilegeIdText string) error {
	roleId, roleErr := strconv.ParseInt(roleIdText, 10, 64)
	privilegeId, privilegeErr := strconv.ParseInt(privilegeIdText, 10, 64)
	if roleErr != nil || privilegeErr != nil {
		return nil
	}
	return databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		return um.refuseDeletedRoleOrPrivilege(dtx, roleId, privilegeId)
	})
}

// rolePrivilegeCreateHeld is DoCreate of RolePrivilege with the check of CallerMustHoldGivenPrivileges in the same
// transaction. It answers as DoCreate does; keep the two the same when DoCreate changes.
func (um *DxmUserManagement) rolePrivilegeCreateHeld(aepr *api.DXAPIEndPointRequest, roleIdText, privilegeIdText string) error {
	const operation = operationAddPrivilege
	t := um.RolePrivilege
	roleId, roleErr := strconv.ParseInt(roleIdText, 10, 64)
	privilegeId, privilegeErr := strconv.ParseInt(privilegeIdText, 10, 64)
	if err := errors.Join(roleErr, privilegeErr); err != nil {
		return api.NewAPIError(http.StatusUnprocessableEntity, "INVALID_ID", operation, err, "send role_id and privilege_id as whole numbers")
	}
	var uid string
	err := databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		// A deleted privilege is read too: the caller must have it before the answer says that it is deleted
		_, privilege, err := um.Privilege.TxGetById(dtx, privilegeId, "nameid")
		if err != nil {
			return err
		}
		if privilege == nil {
			return api.NewAPIError(http.StatusUnprocessableEntity, "PRIVILEGE_NOT_FOUND", operation,
				fmt.Errorf("there is no privilege with the id %d", privilegeId), "send the id of a privilege that exists")
		}
		nameId, err := utils.GetStringFromKV(privilege, "nameid")
		if err != nil {
			return err
		}
		if err = um.refuseGivenPrivileges(aepr, dtx, []string{nameId}, operation, "privilege "+nameId, nextOtherRole, roleId); err != nil {
			return err
		}
		if err = um.refuseDeletedRoleOrPrivilege(dtx, roleId, privilegeId); err != nil {
			return err
		}
		_, returning, err := t.TxInsertWithAudit(aepr, dtx, utils.JSON{"role_id": roleId, "privilege_id": privilegeId}, []string{t.FieldNameForRowUid})
		if err != nil {
			return refusedByDatabase(t.GetFullTableName(), err)
		}
		uid, _ = returning[t.FieldNameForRowUid].(string)
		return nil
	})
	if err != nil {
		return err
	}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, utilsJson.Encapsulate(t.ResponseEnvelopeObjectName, utils.JSON{
		t.FieldNameForRowUid: uid,
	}))
	return nil
}

// refusedByDatabase gives the error of a write the answer that dxlib's own handlers give: 409 for a duplicate key, 422 for
// a broken constraint. Any other error stays as it is.
func refusedByDatabase(table string, err error) error {
	switch {
	case databases.IsDuplicateKeyError(err):
		return &tables.ErrInsertRefused{StatusCode: http.StatusConflict, Reason: tables.InsertRefusedReasonDuplicateKey, Table: table, Err: err}
	case databases.IsConstraintViolationError(err):
		return &tables.ErrInsertRefused{StatusCode: http.StatusUnprocessableEntity, Reason: tables.InsertRefusedReasonConstraintViolation, Table: table, Err: err}
	}
	return err
}

func (um *DxmUserManagement) RolePrivilegeTxInsert(dtx *databases.DXDatabaseTx, roleId int64, privilegeNameId string) (id int64, err error) {
	_, privilege, err := um.Privilege.TxShouldGetByNameId(dtx, privilegeNameId)
	if err != nil {
		return 0, err
	}
	privilegeId, ok := privilege["id"].(int64)
	if !ok {
		return 0, fmt.Errorf("privilege 'id' is missing or not an int64 for privilege_name_id=%s", privilegeNameId)
	}
	id, err = um.RolePrivilege.TxInsertReturningId(dtx, utils.JSON{
		"role_id":      roleId,
		"privilege_id": privilegeId,
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (um *DxmUserManagement) RolePrivilegeTxMustInsert(dtx *databases.DXDatabaseTx, roleId int64, privilegeNameId string) (id int64) {
	_, privilege, err := um.Privilege.TxShouldGetByNameId(dtx, privilegeNameId)
	if err != nil {
		dtx.Log.Panic("RolePrivilegeTxMustInsert | DxmUserManagement.Privilege.TxShouldGetByNameId", err)
		return 0
	}
	privilegeId, ok := privilege["id"].(int64)
	if !ok {
		dtx.Log.Panic("RolePrivilegeTxMustInsert | privilege 'id' is missing or not an int64", fmt.Errorf("privilege_name_id=%s", privilegeNameId))
		return 0
	}
	id, err = um.RolePrivilege.TxInsertReturningId(dtx, utils.JSON{
		"role_id":      roleId,
		"privilege_id": privilegeId,
	})
	if err != nil {
		dtx.Log.Panic("RolePrivilegeTxMustInsert | DxmUserManagement.RolePrivilege.TxInsert", err)
		return 0
	}
	return id
}

func (um *DxmUserManagement) RolePrivilegeSxMustInsert(log *log.DXLog, roleId int64, privilegeNameId string) (id int64) {
	err := databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(context.Background(), log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) (err2 error) {
		_, privilege, err2 := um.Privilege.TxShouldGetByNameId(dtx, privilegeNameId)
		if err2 != nil {
			return err2
		}
		privilegeId, ok := privilege["id"].(int64)
		if !ok {
			return fmt.Errorf("privilege 'id' is missing or not an int64 for privilege_name_id=%s", privilegeNameId)
		}
		id, err2 = um.RolePrivilege.TxInsertReturningId(dtx, utils.JSON{
			"role_id":      roleId,
			"privilege_id": privilegeId,
		})
		if err2 != nil {
			return err2
		}

		return nil
	})
	if err != nil {
		log.Panic("RolePrivilegeTxMustInsert | DxmUserManagement.RolePrivilege.RolePrivilegeSxMustInsert", err)
	}

	return id
}

func (um *DxmUserManagement) RolePrivilegeMustInsert(log *log.DXLog, roleId int64, privilegeNameId string) (id int64) {
	var err error
	defer func() {
		if err != nil {
			log.Panic("RolePrivilegeTxMustInsert | DxmUserManagement.RolePrivilege.RolePrivilegeSxMustInsert", err)
		}
	}()

	_, privilege, err := um.Privilege.ShouldGetByNameId(context.Background(), log, privilegeNameId)
	if err != nil {
		return 0
	}

	privilegeId, ok := privilege["id"].(int64)
	if !ok {
		err = fmt.Errorf("privilege 'id' is missing or not an int64 for privilege_name_id=%s", privilegeNameId)
		return 0
	}

	id, err = um.RolePrivilege.InsertReturningId(context.Background(), log, utils.JSON{
		"role_id":      roleId,
		"privilege_id": privilegeId,
	})
	if err != nil {
		log.Error(err.Error(), err)

		return 0
	}

	log.Debugf(
		"RolePrivilegeMustInsert | role_id:%d, privilege_id:%d, privilege_name_id:%s",
		roleId,
		privilegeId,
		privilegeNameId)
	return id
}

func (um *DxmUserManagement) RolePrivilegeWgMustInsert(wg *sync.WaitGroup, log *log.DXLog, roleId int64, privilegeNameId string) (id int64) {
	wg.Add(1)
	aLog := log
	go func() {
		um.RolePrivilegeMustInsert(aLog, roleId, privilegeNameId)
		wg.Done()
	}()
	return 0
}

func (um *DxmUserManagement) RolePrivilegeSWgMustInsert(wg *sync.WaitGroup, log *log.DXLog, roleId int64, privilegeNameId string) (id int64) {
	wg.Add(1)
	alog := log
	db := databases.Manager.GetOrCreate(um.DatabaseNameId)

	go func(aRoleId int64, aPrivilegeNameId string) {
		var err error

		db.ConcurrencySemaphore <- struct{}{}
		defer func() {
			// Release semaphore
			<-db.ConcurrencySemaphore
			wg.Done()
			if err != nil {
				alog.Panic("RolePrivilegeTxMustInsert | DxmUserManagement.RolePrivilege.RolePrivilegeSxMustInsert", err)
			}
		}()

		um.RolePrivilegeMustInsert(alog, aRoleId, aPrivilegeNameId)
	}(roleId, privilegeNameId)
	return 0
}
