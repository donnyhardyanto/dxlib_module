package user_management

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/http"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	dxlibLog "github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	utilsJson "github.com/donnyhardyanto/dxlib/utils/json"
	"github.com/donnyhardyanto/dxlib_module/v2/base"
)

func (um *DxmUserManagement) RoleCreate(aepr *api.DXAPIEndPointRequest) (err error) {
	isOrganizationTypes, organizationTypes, err := aepr.GetParameterValueAsStrings("organization_types")
	if err != nil {
		return err
	}

	_, nameid, err := aepr.GetParameterValueAsString("nameid")
	if err != nil {
		return err
	}
	_, name, err := aepr.GetParameterValueAsString("name")
	if err != nil {
		return err
	}
	_, description, err := aepr.GetParameterValueAsString("description")
	if err != nil {
		return err
	}

	_, parentRoleUid, err := aepr.GetParameterValueAsString("parent_uid")
	if err != nil {
		return err
	}

	t := um.Role

	parentRole, isDeleted, err := um.parentRole(aepr, parentRoleUid)
	if err != nil {
		return err
	}
	if isDeleted {
		return parentRoleNotFound(parentRoleUid)
	}
	parentId, err := utils.GetInt64FromKV(parentRole, "id")
	if err != nil {
		return err
	}

	p := utils.JSON{
		"parent_id":   parentId,
		"nameid":      nameid,
		"name":        name,
		"description": description,
	}

	if isOrganizationTypes {
		p["organization_types"] = organizationTypes
	}

	t.SetInsertAuditFields(aepr, p)

	err = t.EnsureDatabase()
	if err != nil {
		return err
	}

	var newUid string

	txErr := t.Database.Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		err := t.TxCheckValidationUniqueFieldNameGroupsForInsert(dtx, p)
		if err != nil {
			return err
		}
		_, returningValues, err := t.DXRawTable.TxInsert(dtx, p, []string{t.FieldNameForRowUid})
		if err != nil {
			return refusedByDatabase(t.GetFullTableName(), err)
		}
		if uid, ok := returningValues[t.FieldNameForRowUid].(string); ok {
			newUid = uid
		}
		if um.OnRoleAfterCreate == nil {
			return nil
		}
		_, role, err := t.TxShouldGetByUid(dtx, newUid)
		if err != nil {
			return err
		}
		return um.OnRoleAfterCreate(aepr, dtx, role)
	})
	if txErr != nil {
		return txErr
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utilsJson.Encapsulate(t.ResponseEnvelopeObjectName, utils.JSON{
		t.FieldNameForRowUid: newUid,
	}))
	return nil
}

func (um *DxmUserManagement) RoleEdit(aepr *api.DXAPIEndPointRequest) (err error) {
	t := um.Role
	_, id, err := aepr.GetParameterValueAsInt64(t.FieldNameForRowId)
	if err != nil {
		return err
	}

	_, newFieldValues, err := aepr.GetParameterValueAsJSON("new")
	if err != nil {
		return err
	}

	p := utils.JSON{}

	nameid, ok := newFieldValues["nameid"].(string)
	if ok {
		p["nameid"] = nameid

	}

	name, ok := newFieldValues["name"].(string)
	if ok {
		p["name"] = name

	}

	description, ok := newFieldValues["description"].(string)
	if ok {
		p["description"] = description

	}

	organizationTypes, ok, err := organizationTypesText(aepr, newFieldValues)
	if err != nil {
		return err
	}
	if ok {
		p["organization_types"] = organizationTypes
	}

	err = um.roleUpdate(aepr, id, p)
	if err != nil {
		return err
	}
	return nil
}

func (um *DxmUserManagement) RoleEditByUid(aepr *api.DXAPIEndPointRequest) (err error) {
	t := um.Role
	_, uid, err := aepr.GetParameterValueAsString("uid")
	if err != nil {
		return err
	}
	_, row, err := t.ShouldGetByUid(aepr.Context, &aepr.Log, uid)
	if err != nil {
		return err
	}
	id, err := utils.GetInt64FromKV(row, t.FieldNameForRowId)
	if err != nil {
		return err
	}

	_, newFieldValues, err := aepr.GetParameterValueAsJSON("new")
	if err != nil {
		return err
	}

	p := utils.JSON{}

	nameid, ok := newFieldValues["nameid"].(string)
	if ok {
		p["nameid"] = nameid
	}

	name, ok := newFieldValues["name"].(string)
	if ok {
		p["name"] = name
	}

	description, ok := newFieldValues["description"].(string)
	if ok {
		p["description"] = description
	}

	organizationTypes, ok, err := organizationTypesText(aepr, newFieldValues)
	if err != nil {
		return err
	}
	if ok {
		p["organization_types"] = organizationTypes
	}

	parentRoleUid, ok := newFieldValues["parent_uid"].(string)
	if ok && parentRoleUid != "" {
		utag, _ := utils.GetStringFromKV(row, "utag")
		if utag == "SUPER-ADMINISTRATOR" {
			return aepr.WriteResponseAndNewErrorf(http.StatusForbidden,
				"CANNOT_REPARENT_SUPERADMIN", "Cannot change parent of superadmin role")
		}

		parentRole, isDeleted, err := um.parentRole(aepr, parentRoleUid)
		if err != nil {
			return err
		}
		parentId, err := utils.GetInt64FromKV(parentRole, "id")
		if err != nil {
			return err
		}
		// The role's own parent sent back passes, also when it was deleted since
		if currentId, err := utils.GetInt64FromKV(row, "parent_id"); isDeleted && (err != nil || currentId != parentId) {
			return parentRoleNotFound(parentRoleUid)
		}

		makesCircle, err := um.roleParentMakesCircle(aepr.Context, &aepr.Log, id, parentId)
		if err != nil {
			return err
		}
		if makesCircle {
			return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest,
				"CIRCULAR_REFERENCE", "Cannot set parent: would create circular reference")
		}

		p["parent_id"] = parentId
	}

	err = um.roleUpdate(aepr, id, p)
	if err != nil {
		return err
	}
	return nil
}

// parentRole is the role with this uid, and says whether it is deleted. A role that is not there is an error, a 404.
func (um *DxmUserManagement) parentRole(aepr *api.DXAPIEndPointRequest, uid string) (role utils.JSON, isDeleted bool, err error) {
	_, role, err = um.Role.GetByUidNotDeletedAuto(aepr.Context, &aepr.Log, uid)
	if err != nil || role != nil {
		return role, false, err
	}
	_, role, err = um.Role.ShouldGetByUid(aepr.Context, &aepr.Log, uid)
	return role, true, err
}

func parentRoleNotFound(uid string) error {
	return base.NewNotFoundError("PARENT_ROLE_NOT_FOUND", "role", map[string]any{"uid": uid})
}

// roleParentMakesCircle says whether roleId is newParentId or one of its ancestors. It goes up through parent_id, which
// each view of the roles has. A circle that is in the data already and does not hold roleId is not made by this edit.
func (um *DxmUserManagement) roleParentMakesCircle(ctx context.Context, l *dxlibLog.DXLog, roleId, newParentId int64) (bool, error) {
	seen := map[int64]bool{}
	for current := newParentId; !seen[current]; {
		if current == roleId {
			return true, nil
		}
		seen[current] = true
		_, row, err := um.Role.GetById(ctx, l, current, "id", "parent_id")
		if err != nil {
			return false, err
		}
		if row == nil || row["parent_id"] == nil {
			return false, nil
		}
		if current, err = utils.GetInt64FromKV(row, "parent_id"); err != nil {
			return false, err
		}
	}
	return false, nil
}

// roleUpdate saves an edit of a role and answers with the saved row. Without OnRoleAfterEdit it is dxlib's
// DoUpdateWithValidation. With it, it takes the same steps and calls OnRoleAfterEdit before the commit; keep the two
// the same when DoUpdateWithValidation changes. Two steps are left out: the removal of nil values, because data must hold
// none, and the encryption of columns, because the role table has no encrypted column. An error of OnRoleAfterEdit goes to
// the caller as it is, also when the database refused a row of the service's own table.
func (um *DxmUserManagement) roleUpdate(aepr *api.DXAPIEndPointRequest, id int64, data utils.JSON) error {
	t := um.Role
	if err := um.refuseProtectedRoleRename(aepr, id, data); err != nil {
		return err
	}
	if um.OnRoleAfterEdit == nil {
		return t.DoUpdateWithValidation(aepr, id, data)
	}

	_, row, err := t.DirectGetById(aepr.Context, &aepr.Log, id)
	if err != nil {
		return err
	}
	if row == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "RECORD_NOT_FOUND:%d", id)
	}
	if rowIsDeleted(row) {
		return aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "RECORD_NOT_FOUND:%d", id)
	}

	t.SetUpdateAuditFields(aepr, data)

	err = t.EnsureDatabase()
	if err != nil {
		return err
	}

	err = t.Database.Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		// The unique keys are checked on the row as it will be
		merged := maps.Clone(row)
		maps.Copy(merged, data)
		err := t.TxCheckValidationUniqueFieldNameGroupsForUpdate(dtx, id, merged)
		if err != nil {
			return err
		}
		_, err = t.DXRawTable.TxUpdateById(dtx, id, data)
		if err != nil {
			return refusedByDatabase(t.GetFullTableName(), err)
		}
		_, role, err := t.TxShouldGetById(dtx, id)
		if err != nil {
			return err
		}
		return um.OnRoleAfterEdit(aepr, dtx, role)
	})
	if err != nil {
		return err
	}

	// From the view, as a read: the table can hold columns that a caller must not see
	_, updatedRow, err := t.DXRawTable.ShouldGetById(aepr.Context, &aepr.Log, id)
	if err != nil {
		return err
	}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, utilsJson.Encapsulate(t.ResponseEnvelopeObjectName, utils.JSON{
		t.ResultObjectName: updatedRow,
	}))
	return nil
}

// RoleDelete marks the role with the parameter id as deleted, and makes the live sessions of its users reload. Its
// memberships and privileges stay, and give no right while the role is deleted. A role of ProtectedRoleNameIds that an
// active user has is refused. Role.RequestSoftDelete does neither.
func (um *DxmUserManagement) RoleDelete(aepr *api.DXAPIEndPointRequest) (err error) {
	_, id, err := aepr.GetParameterValueAsInt64(um.Role.FieldNameForRowId)
	if err != nil {
		return err
	}
	return um.roleDelete(aepr, id)
}

// RoleDeleteByUid is RoleDelete for the role with the parameter uid.
func (um *DxmUserManagement) RoleDeleteByUid(aepr *api.DXAPIEndPointRequest) (err error) {
	t := um.Role
	_, uid, err := aepr.GetParameterValueAsString("uid")
	if err != nil {
		return err
	}
	_, row, err := t.GetByUidNotDeleted(aepr.Context, &aepr.Log, uid)
	if err != nil {
		return err
	}
	if row == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "RECORD_NOT_FOUND:%s", uid)
	}
	id, err := utils.GetInt64FromKV(row, t.FieldNameForRowId)
	if err != nil {
		return err
	}
	return um.roleDelete(aepr, id)
}

func (um *DxmUserManagement) roleDelete(aepr *api.DXAPIEndPointRequest, id int64) error {
	t := um.Role
	err := databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		err := um.refuseLastHolderLoss(aepr, dtx, "deleting a role", fmt.Sprintf("role %d", id), whyRoleHasHolder, nextUnprotect,
			func(roleId int64, _ roleMembership) bool { return roleId == id })
		if err != nil {
			return err
		}
		_, role, err := t.TxGetByIdNotDeleted(dtx, id, t.FieldNameForRowId)
		if err != nil {
			return err
		}
		if role == nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "RECORD_NOT_FOUND:%d", id)
		}
		// is_deleted comes after the audit fields, which drop it from data
		data := utils.JSON{}
		t.SetUpdateAuditFields(aepr, data)
		data["is_deleted"] = true
		if _, err = t.DXRawTable.TxUpdateById(dtx, id, data); err != nil {
			return err
		}
		if err = um.RaisePrivilegeVersionForRole(dtx.Ctx, dtx.Log, id); err != nil {
			return accessRemovalRefused(err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// The live sessions of its users lose the role on their next request
	if err = um.RaisePrivilegeVersionForRole(aepr.Context, &aepr.Log, id); err != nil {
		return accessRemovalNotEnded(err, reloadByRoleUsers)
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, nil)
	return nil
}
