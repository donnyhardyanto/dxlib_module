package user_management

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/db"
	"github.com/donnyhardyanto/dxlib/errors"
	"github.com/donnyhardyanto/dxlib/utils"
)

// The reason codes of the two rules that a service can switch on, CallerMustHoldGivenPrivileges (403) and
// ProtectedRoleNameIds (409).
const (
	ReasonPrivilegeNotHeldByCaller = "PRIVILEGE_NOT_HELD_BY_CALLER"
	ReasonLastProtectedRoleHolder  = "LAST_PROTECTED_ROLE_HOLDER"
	ReasonProtectedRoleNameId      = "PROTECTED_ROLE_NAMEID"
)

// privilegeEverything stands for every privilege, as self.DxmSelf.RegenerateSessionObject reads it.
const privilegeEverything = "EVERYTHING"

// refuseGiveRole returns a 403 when CallerMustHoldGivenPrivileges is set and the role holds a privilege that the caller
// does not have. It reads both in dtx, the transaction that gives the role. target names who gets the role.
func (um *DxmUserManagement) refuseGiveRole(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, roleId int64, target string) error {
	if !um.CallerMustHoldGivenPrivileges {
		return nil
	}
	given, err := um.rolePrivilegeNameIds(dtx, roleId)
	if err != nil {
		return err
	}
	return um.refuseGivenPrivileges(aepr, dtx, given, "giving a role to a user", target, nextOtherRole, roleId)
}

const (
	nextOtherRole  = "nothing was changed; ask a user who has these privileges to do it, or choose a role without them"
	nextHigherUser = "nothing was changed; ask a user who has these privileges to do it"
)

// refuseRestoreUser is refuseRolesOfUser for UserUndelete: the deleted user has the roles again after it.
func (um *DxmUserManagement) refuseRestoreUser(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, userId int64) error {
	return um.refuseRolesOfUser(aepr, dtx, "restoring a deleted user", nextOtherRole, userId)
}

// refuseRolesOfUser returns a 403 when CallerMustHoldGivenPrivileges is set and a role of the user holds a privilege that
// the caller does not have. It is for a change after which somebody can use the rights of the user. The status of the user
// does not count: a user who is suspended now can be active again later, with the same roles.
func (um *DxmUserManagement) refuseRolesOfUser(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, operation, next string, userId int64) error {
	if !um.CallerMustHoldGivenPrivileges {
		return nil
	}
	roleIds, err := um.userRoleIds(dtx, userId)
	if err != nil {
		return err
	}
	for _, roleId := range roleIds {
		given, err := um.rolePrivilegeNameIds(dtx, roleId)
		if err != nil {
			return err
		}
		if err = um.refuseGivenPrivileges(aepr, dtx, given, operation, fmt.Sprintf("user %d", userId), next, roleId); err != nil {
			return err
		}
	}
	return nil
}

// refuseGivenPrivileges returns a 403 when the caller does not have each of the given privileges now.
func (um *DxmUserManagement) refuseGivenPrivileges(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, given []string, operation, target, next string, roleId int64) error {
	callerId, ok := aepr.LocalData["user_id"].(int64)
	var held []string
	if ok {
		var err error
		if held, err = um.userPrivilegeNameIds(dtx, callerId); err != nil {
			return err
		}
	}
	var missing []string
	if !slices.Contains(held, privilegeEverything) {
		for _, nameId := range given {
			if !slices.Contains(held, nameId) && !slices.Contains(missing, nameId) {
				missing = append(missing, nameId)
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	names := strings.Join(missing, ", ")
	aepr.Log.Warnf("%s: refused %s: caller %s, target %s, role %d, privileges the caller does not have: %s",
		ReasonPrivilegeNotHeldByCaller, operation, callerText(aepr), target, roleId, names)
	return api.NewAPIError(http.StatusForbidden, ReasonPrivilegeNotHeldByCaller, operation,
		errors.Errorf("you do not have these privileges of role %d yourself: %s", roleId, names), next)
}

func callerText(aepr *api.DXAPIEndPointRequest) string {
	if id, ok := aepr.LocalData["user_id"].(int64); ok {
		return strconv.FormatInt(id, 10)
	}
	return "without a user_id"
}

// userPrivilegeNameIds is the rights of the user now: the privileges of each role of the user in every organization, as
// self.DxmSelf.RegenerateSessionObject gives them to a session. A deleted role gives none, and a user who is not active
// has none.
func (um *DxmUserManagement) userPrivilegeNameIds(dtx *databases.DXDatabaseTx, userId int64) ([]string, error) {
	active, err := um.userIsActive(dtx, userId)
	if err != nil || !active {
		return nil, err
	}
	roleIds, err := um.userRoleIds(dtx, userId)
	if err != nil {
		return nil, err
	}
	var nameIds []string
	for _, roleId := range roleIds {
		ofRole, err := um.rolePrivilegeNameIds(dtx, roleId)
		if err != nil {
			return nil, err
		}
		nameIds = append(nameIds, ofRole...)
	}
	return nameIds, nil
}

// userRoleIds is the roles of the user in every organization, without the deleted ones.
func (um *DxmUserManagement) userRoleIds(dtx *databases.DXDatabaseTx, userId int64) ([]int64, error) {
	_, memberships, err := um.UserRoleMembership.TxSelect(dtx, []string{"role_id"}, utils.JSON{"user_id": userId}, nil, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	var roleIds []int64
	for _, membership := range memberships {
		roleId, err := utils.GetInt64FromKV(membership, "role_id")
		if err != nil {
			return nil, err
		}
		_, role, err := um.Role.TxSelectOne(dtx, []string{"id"}, utils.JSON{"id": roleId}, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		if role != nil {
			roleIds = append(roleIds, roleId)
		}
	}
	return roleIds, nil
}

func (um *DxmUserManagement) rolePrivilegeNameIds(dtx *databases.DXDatabaseTx, roleId int64) ([]string, error) {
	_, rows, err := um.RolePrivilege.TxSelect(dtx, []string{"privilege_nameid"}, utils.JSON{"role_id": roleId}, nil, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	nameIds := make([]string, 0, len(rows))
	for _, row := range rows {
		nameId, err := utils.GetStringFromKV(row, "privilege_nameid")
		if err != nil {
			return nil, err
		}
		nameIds = append(nameIds, nameId)
	}
	return nameIds, nil
}

func (um *DxmUserManagement) userIsActive(dtx *databases.DXDatabaseTx, userId int64) (bool, error) {
	_, user, err := um.User.TxSelectOne(dtx, []string{"status"}, utils.JSON{"id": userId}, nil, nil, nil)
	if err != nil || user == nil {
		return false, err
	}
	return user["status"] == UserStatusActive, nil
}

// ReasonRoleIdMissing is the reason code of UserCreateBulk (422) for a line without a role_id.
const ReasonRoleIdMissing = "ROLE_ID_MISSING"

const nextRoleId = "put the id of a role in the column role_id"

// bulkLineRefusal is the refusal of one line of a bulk file that has a reason code of its own: the same answer, which
// also names the line. It is nil for each other error.
func bulkLineRefusal(err error, line int) error {
	var apiErr *api.DXAPIError
	if !errors.As(err, &apiErr) {
		return nil
	}
	var next string
	switch apiErr.Code {
	case ReasonPrivilegeNotHeldByCaller:
		next = "ask a user who has these privileges to send them, or choose a role without them"
	case ReasonRoleIdMissing:
		next = nextRoleId + ", and send this line and the lines after it again"
	default:
		return nil
	}
	return api.NewAPIError(apiErr.StatusCode, apiErr.Code, fmt.Sprintf("%s, line %d of the file", apiErr.Operation, line), apiErr.Cause,
		"the users of the lines before this one are created, this line and the lines after it are not; "+next)
}

// roleMembership is a role that a user has.
type roleMembership struct{ id, userId int64 }

// refuseLastHolderLoss returns a 409 when a change takes a role of ProtectedRoleNameIds away from its last active
// holders. lost says which memberships of a role the change takes away or makes useless. Call it before the change and
// before any other lock in dtx. why says what is wrong with the protected role after its name, and next what the caller
// can do.
//
// It locks the rows of all protected roles first, whoever the change is about, and counts in later statements: a second
// change waits there, and then sees what the first one committed. A lock on the memberships would not do, because a
// suspended user keeps them.
func (um *DxmUserManagement) refuseLastHolderLoss(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, operation, target, why, next string, lost func(roleId int64, m roleMembership) bool) error {
	roles, err := um.lockProtectedRoles(aepr, dtx)
	if err != nil {
		return err
	}
	for _, role := range roles {
		loses, err := um.losesLastHolder(dtx, role.id, lost)
		if err != nil {
			return err
		}
		if !loses {
			continue
		}
		aepr.Log.Warnf("%s: refused %s: caller %s, target %s, role %d %s",
			ReasonLastProtectedRoleHolder, operation, callerText(aepr), target, role.id, role.nameId)
		return api.NewAPIError(http.StatusConflict, ReasonLastProtectedRoleHolder, operation,
			errors.Errorf("the protected role %s (id %d) %s", role.nameId, role.id, why), next)
	}
	return nil
}

const (
	whyNoHolderLeft  = "would have no active user any more"
	nextGiveRole     = "nothing was changed; give the role to another active user first, then send the request again"
	whyRoleHasHolder = "still has an active user"
	nextUnprotect    = "nothing was changed; ask the service's operator to take the role out of the protected roles first, or keep the role"
)

type protectedRole struct {
	id     int64
	nameId string
}

// lockProtectedRoles locks the row of each role of ProtectedRoleNameIds until the end of dtx, in the order of their ids,
// so that two changes never wait for each other.
func (um *DxmUserManagement) lockProtectedRoles(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx) ([]protectedRole, error) {
	var roles []protectedRole
	for _, nameId := range um.ProtectedRoleNameIds {
		_, row, err := um.Role.TxSelectOne(dtx, []string{"id"}, utils.JSON{"nameid": nameId}, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		if row == nil {
			aepr.Log.Warnf("ProtectedRoleNameIds names the role %q, which does not exist or is deleted: nothing protects its holders", nameId)
			continue
		}
		id, err := utils.GetInt64FromKV(row, "id")
		if err != nil {
			return nil, err
		}
		roles = append(roles, protectedRole{id, nameId})
	}
	slices.SortFunc(roles, func(a, b protectedRole) int { return int(a.id - b.id) })
	live := roles[:0]
	for _, role := range roles {
		// A role that was deleted while this waited has no row here
		_, row, err := um.Role.TxSelectOne(dtx, []string{"id"}, utils.JSON{"id": role.id}, nil, nil, true)
		if err != nil {
			return nil, err
		}
		if row != nil {
			live = append(live, role)
		}
	}
	return live, nil
}

// losesLastHolder says whether an active user has the role through a membership that is lost, and none through another.
func (um *DxmUserManagement) losesLastHolder(dtx *databases.DXDatabaseTx, roleId int64, lost func(int64, roleMembership) bool) (bool, error) {
	_, rows, err := um.UserRoleMembership.TxSelect(dtx, []string{"id", "user_id"}, utils.JSON{"role_id": roleId}, nil,
		db.DXDatabaseTableFieldsOrderBy{"id": "ASC"}, nil, nil)
	if err != nil {
		return false, err
	}
	var losing, keeping []int64
	for _, row := range rows {
		var m roleMembership
		if m.id, err = utils.GetInt64FromKV(row, "id"); err != nil {
			return false, err
		}
		if m.userId, err = utils.GetInt64FromKV(row, "user_id"); err != nil {
			return false, err
		}
		if lost(roleId, m) {
			losing = append(losing, m.userId)
		} else {
			keeping = append(keeping, m.userId)
		}
	}
	loses, err := um.anyUserIsActive(dtx, losing)
	if err != nil || !loses {
		return false, err
	}
	keeps, err := um.anyUserIsActive(dtx, keeping)
	return !keeps, err
}

func (um *DxmUserManagement) anyUserIsActive(dtx *databases.DXDatabaseTx, userIds []int64) (bool, error) {
	for _, userId := range userIds {
		active, err := um.userIsActive(dtx, userId)
		if err != nil || active {
			return active, err
		}
	}
	return false, nil
}

// refuseUserLoss is refuseLastHolderLoss for a change after which the user is not active.
func (um *DxmUserManagement) refuseUserLoss(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, operation string, userId int64) error {
	return um.refuseLastHolderLoss(aepr, dtx, operation, fmt.Sprintf("user %d", userId), whyNoHolderLeft, nextGiveRole,
		func(_ int64, m roleMembership) bool { return m.userId == userId })
}

// refuseMembershipLoss is refuseLastHolderLoss for a change that takes one role membership away.
func (um *DxmUserManagement) refuseMembershipLoss(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, membershipId, userId int64) error {
	return um.refuseLastHolderLoss(aepr, dtx, "taking a role away from a user", fmt.Sprintf("user %d", userId), whyNoHolderLeft, nextGiveRole,
		func(_ int64, m roleMembership) bool { return m.id == membershipId })
}

// endsActiveStatus says whether an edit of a user sets a status other than ACTIVE. The database takes a column name in
// any letter case.
func endsActiveStatus(newFieldValues utils.JSON) bool {
	for name, value := range newFieldValues {
		if strings.EqualFold(name, "status") && value != UserStatusActive {
			return true
		}
	}
	return false
}

// refuseProtectedRoleRename returns a 409 when an edit changes the nameid of a role of ProtectedRoleNameIds, which would
// end its protection.
func (um *DxmUserManagement) refuseProtectedRoleRename(aepr *api.DXAPIEndPointRequest, roleId int64, data utils.JSON) error {
	newNameId, ok := data["nameid"].(string)
	if !ok || len(um.ProtectedRoleNameIds) == 0 {
		return nil
	}
	_, role, err := um.Role.SelectOne(aepr.Context, &aepr.Log, []string{"nameid"}, utils.JSON{"id": roleId}, nil, nil)
	if err != nil || role == nil {
		return err
	}
	nameId, err := utils.GetStringFromKV(role, "nameid")
	if err != nil {
		return err
	}
	if nameId == newNameId || !slices.Contains(um.ProtectedRoleNameIds, nameId) {
		return nil
	}
	const operation = "changing the nameid of a role"
	aepr.Log.Warnf("%s: refused %s: caller %s, target nameid %q, role %d %s", ReasonProtectedRoleNameId, operation, callerText(aepr), newNameId, roleId, nameId)
	return api.NewAPIError(http.StatusConflict, ReasonProtectedRoleNameId, operation,
		errors.Errorf("the role %s (id %d) is protected by its nameid", nameId, roleId),
		"nothing was changed; send the edit without the nameid, or ask the service's operator to take the role out of the protected roles first")
}
