package user_management

import (
	"database/sql"
	"fmt"
	"net/http"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/base"
)

func (um *DxmUserManagement) UserRoleMembershipCreate(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userId, err := aepr.GetParameterValueAsInt64("user_id")
	if err != nil {
		return err
	}
	_, roleId, err := aepr.GetParameterValueAsInt64("role_id")
	if err != nil {
		return err
	}
	_, organizationId, err := aepr.GetParameterValueAsInt64("organization_id")
	if err != nil {
		return err
	}

	var userRoleMembershipId int64
	var userRoleMembershipUid string
	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		if err2 := um.refuseGiveRole(aepr, dtx, roleId, fmt.Sprintf("user %d", userId)); err2 != nil {
			return err2
		}

		_, role, err2 := um.Role.TxGetByIdNotDeleted(dtx, roleId, "id")
		if err2 != nil {
			return err2
		}
		if role == nil {
			return base.NewNotFoundError("ROLE_NOT_FOUND", "role", map[string]any{"id": roleId})
		}

		// Validate organization-role combination inside tx
		_, _, err2 = um.OrganizationRoles.TxShouldSelectOne(dtx, nil, utils.JSON{
			"organization_id": organizationId,
			"role_id":         roleId,
		}, nil, nil, nil)
		if err2 != nil {
			return err2
		}

		// The link of an organization to a role stays when the organization is deleted
		_, organization, err2 := um.Organization.TxGetByIdNotDeleted(dtx, organizationId, "id")
		if err2 != nil {
			return err2
		}
		if organization == nil {
			return base.NewNotFoundError("ORGANIZATION_NOT_FOUND", "organization", map[string]any{"id": organizationId})
		}
		_, user, err2 := um.User.TxGetByIdNotDeleted(dtx, userId, "id")
		if err2 != nil {
			return err2
		}
		if user == nil {
			return base.NewNotFoundError("USER_NOT_FOUND", "user", map[string]any{"id": userId})
		}

		// Check for duplicate membership inside tx
		_, existingMembership, err2 := um.UserRoleMembership.TxSelectOne(dtx, []string{"id"}, utils.JSON{
			"user_id":         userId,
			"organization_id": organizationId,
			"role_id":         roleId,
		}, nil, nil, nil)
		if err2 != nil {
			return err2
		}
		if existingMembership != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusConflict, "USER_ROLE_MEMBERSHIP_ALREADY_EXISTS", "DUPLICATE_USER_ROLE_MEMBERSHIP")
		}

		userRoleMembershipId, err2 = um.UserRoleMembership.TxInsertReturningId(dtx, map[string]any{
			"user_id":         userId,
			"organization_id": organizationId,
			"role_id":         roleId,
		})
		if err2 != nil {
			return err2
		}

		var userRoleMembership utils.JSON
		_, userRoleMembership, err2 = um.UserRoleMembership.TxShouldGetById(dtx, userRoleMembershipId)
		if err2 != nil {
			return err2
		}
		if uid, ok := userRoleMembership["uid"].(string); ok {
			userRoleMembershipUid = uid
		}

		if um.OnUserRoleMembershipAfterCreate != nil {
			err2 = um.OnUserRoleMembershipAfterCreate(aepr, dtx, userRoleMembership, organizationId)
			if err2 != nil {
				return err2
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	// The user's live sessions pick up the new role on their next request
	um.IncrementUserPrivilegeVersion(aepr.Context, userId)

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{"data": utils.JSON{
		"uid": userRoleMembershipUid,
	}})
	return nil
}

func (um *DxmUserManagement) UserRoleMembershipSoftDelete(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userRoleMembershipId, err := aepr.GetParameterValueAsInt64("id")
	if err != nil {
		return err
	}

	var userRoleMembershipUid string
	var membershipUserId int64
	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		var userRoleMembership utils.JSON
		_, userRoleMembership, err2 := um.UserRoleMembership.TxShouldGetById(dtx, userRoleMembershipId)
		if err2 != nil {
			return err2
		}
		if uid, ok := userRoleMembership["uid"].(string); ok {
			userRoleMembershipUid = uid
		}
		membershipUserId, err2 = utils.GetInt64FromKV(userRoleMembership, "user_id")
		if err2 != nil {
			return err2
		}

		if err2 = um.refuseMembershipLoss(aepr, dtx, userRoleMembershipId, membershipUserId); err2 != nil {
			return err2
		}

		if um.OnUserRoleMembershipBeforeSoftDelete != nil {
			err2 = um.OnUserRoleMembershipBeforeSoftDelete(aepr, dtx, userRoleMembership)
			if err2 != nil {
				return err2
			}
		}

		_, err2 = um.UserRoleMembership.TxSoftDelete(dtx, utils.JSON{
			um.UserRoleMembership.FieldNameForRowId: userRoleMembershipId,
		})
		if err2 != nil {
			return err2
		}
		if err2 = um.RaiseUserPrivilegeVersion(dtx.Ctx, membershipUserId); err2 != nil {
			return accessRemovalRefused(err2)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// The user's live sessions lose the role on their next request
	if err = um.RaiseUserPrivilegeVersion(aepr.Context, membershipUserId); err != nil {
		return accessRemovalNotEnded(err, reloadByEdit)
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{"data": utils.JSON{
		"uid": userRoleMembershipUid,
	}})
	return nil
}

func (um *DxmUserManagement) UserRoleMembershipHardDelete(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userRoleMembershipId, err := aepr.GetParameterValueAsInt64("id")
	if err != nil {
		return err
	}

	var userRoleMembershipUid string
	var membershipUserId int64
	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		var userRoleMembership utils.JSON
		_, userRoleMembership, err2 := um.UserRoleMembership.TxShouldGetById(dtx, userRoleMembershipId)
		if err2 != nil {
			return err2
		}
		if uid, ok := userRoleMembership["uid"].(string); ok {
			userRoleMembershipUid = uid
		}
		membershipUserId, err2 = utils.GetInt64FromKV(userRoleMembership, "user_id")
		if err2 != nil {
			return err2
		}

		if err2 = um.refuseMembershipLoss(aepr, dtx, userRoleMembershipId, membershipUserId); err2 != nil {
			return err2
		}

		if um.OnUserRoleMembershipBeforeHardDelete != nil {
			err2 = um.OnUserRoleMembershipBeforeHardDelete(aepr, dtx, userRoleMembership)
			if err2 != nil {
				return err2
			}
		}

		_, err2 = um.UserRoleMembership.TxHardDelete(dtx, utils.JSON{
			um.UserRoleMembership.FieldNameForRowId: userRoleMembershipId,
		})
		if err2 != nil {
			return err2
		}
		if err2 = um.RaiseUserPrivilegeVersion(dtx.Ctx, membershipUserId); err2 != nil {
			return accessRemovalRefused(err2)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// The user's live sessions lose the role on their next request
	if err = um.RaiseUserPrivilegeVersion(aepr.Context, membershipUserId); err != nil {
		return accessRemovalNotEnded(err, reloadByEdit)
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{"data": utils.JSON{
		"uid": userRoleMembershipUid,
	}})
	return nil
}
