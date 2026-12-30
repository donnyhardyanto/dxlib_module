package user_management

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/errors"
	dxlibLog "github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
	goredis "github.com/go-redis/redis/v8"
)

const privilegeVersionKeyPrefix = "privilege_version:"

func privilegeVersionKey(userId int64) string {
	return fmt.Sprintf("%s%d", privilegeVersionKeyPrefix, userId)
}

// IsPrivilegeVersionKey says whether a key of SessionRedis is one of a privilege version, not one of a session.
func IsPrivilegeVersionKey(key string) bool {
	return strings.HasPrefix(key, privilegeVersionKeyPrefix)
}

// ReadOrInitUserPrivilegeVersion reads privilege_version:{userId} from SessionRedis.
// If the key does not exist, it initializes it to 1 and returns 1.
// This prevents the 0==0 blind spot where both a stale session and a missing key default to 0,
// causing the middleware to skip session regeneration after privilege changes.
// When the version cannot be read or initialized it returns the error: the caller then does not know whether the
// user's rights changed, and must not go on with the rights it holds.
func (um *DxmUserManagement) ReadOrInitUserPrivilegeVersion(ctx context.Context, userId int64) (int64, error) {
	if um.SessionRedis == nil || um.SessionRedis.Connection == nil {
		// No session store wired: no version to compare, as IncrementUserPrivilegeVersion has nothing to bump
		return 0, nil
	}
	key := privilegeVersionKey(userId)
	val, err := um.SessionRedis.Connection.Get(ctx, key).Int64()
	if err == nil {
		return val, nil
	}
	if !errors.Is(err, goredis.Nil) {
		return 0, errors.Wrapf(err, "cannot read %s from Redis %s", key, um.SessionRedis.NameId)
	}
	// Key missing — initialize to 1 so any session with privilege_version=0 will mismatch and refresh
	err = um.SessionRedis.Connection.SetNX(ctx, key, 1, 0).Err()
	if err != nil {
		return 0, errors.Wrapf(err, "cannot initialize %s in Redis %s", key, um.SessionRedis.NameId)
	}
	// Re-read in case another process set it between our Get and SetNX
	val, err = um.SessionRedis.Connection.Get(ctx, key).Int64()
	if err != nil {
		return 0, errors.Wrapf(err, "cannot read %s from Redis %s after its initialization", key, um.SessionRedis.NameId)
	}
	return val, nil
}

// GetOrInitUserPrivilegeVersion is ReadOrInitUserPrivilegeVersion for a caller that takes no error: it logs the error
// and answers -1, which is never a stored version, so that no session that holds one looks current.
//
// Deprecated: use ReadOrInitUserPrivilegeVersion and refuse the request on an error.
func (um *DxmUserManagement) GetOrInitUserPrivilegeVersion(ctx context.Context, userId int64) int64 {
	version, err := um.ReadOrInitUserPrivilegeVersion(ctx, userId)
	if err != nil {
		slog.Warn("Failed to read privilege version for user", "user_id", userId, "error", err)
		return -1
	}
	return version
}

// privilegeVersionTimeout bounds all raises for one change, with the read of the members whose versions are raised.
const privilegeVersionTimeout = 10 * time.Second

// raiseContext is ctx without its cancellation: a client that goes away after a change is saved must not stop the raise
// that makes the live sessions pick it up.
func raiseContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), privilegeVersionTimeout)
}

// RaiseUserPrivilegeVersion raises privilege_version:{userId} in SessionRedis, so that the live sessions of the user are
// reloaded on their next request. On an error the version did not move, or may not have: a session of the user can keep
// the access it holds.
//
// A change that takes access away calls it twice: as the last step before the commit, where an error rolls the change
// back, and again after the commit, because a session that is reloaded between the two holds the old access at the
// version of the first. Without a session store (SessionRedis is nil) there are no live sessions and it does nothing.
func (um *DxmUserManagement) RaiseUserPrivilegeVersion(ctx context.Context, userId int64) error {
	if um.SessionRedis == nil {
		return nil
	}
	ctx, cancel := raiseContext(ctx)
	defer cancel()
	return um.raiseVersion(ctx, userId)
}

func (um *DxmUserManagement) raiseVersion(ctx context.Context, userId int64) error {
	key := privilegeVersionKey(userId)
	if um.SessionRedis.Connection == nil {
		return errors.Errorf("cannot raise %s: Redis %s is not connected", key, um.SessionRedis.NameId)
	}
	if err := um.SessionRedis.Connection.Incr(ctx, key).Err(); err != nil {
		return errors.Wrapf(err, "cannot raise %s in Redis %s", key, um.SessionRedis.NameId)
	}
	return nil
}

// RaisePrivilegeVersionForRole is RaiseUserPrivilegeVersion for each user who has the role. It stops at the first error.
func (um *DxmUserManagement) RaisePrivilegeVersionForRole(ctx context.Context, l *dxlibLog.DXLog, roleId int64) error {
	return um.raiseMembers(ctx, l, um.UserRoleMembership, "role_id", roleId)
}

// RaisePrivilegeVersionForOrganization is RaiseUserPrivilegeVersion for each member of the organization. It stops at the
// first error.
func (um *DxmUserManagement) RaisePrivilegeVersionForOrganization(ctx context.Context, l *dxlibLog.DXLog, organizationId int64) error {
	return um.raiseMembers(ctx, l, um.UserOrganizationMembership, "organization_id", organizationId)
}

func (um *DxmUserManagement) raiseMembers(ctx context.Context, l *dxlibLog.DXLog, table *tables.DXTable, field string, id int64) error {
	ctx, cancel := raiseContext(ctx)
	defer cancel()
	userIds, err := um.memberUserIds(ctx, l, table, field, id)
	if err != nil {
		return err
	}
	for _, userId := range userIds {
		if err := um.raiseVersion(ctx, userId); err != nil {
			return err
		}
	}
	return nil
}

// memberUserIds reads the user ids of the rows of a membership table whose field is id. With an error it returns the ids
// it could read. Without a session store it reads nothing: there is no version to raise.
func (um *DxmUserManagement) memberUserIds(ctx context.Context, l *dxlibLog.DXLog, table *tables.DXTable, field string, id int64) (userIds []int64, err error) {
	if um.SessionRedis == nil {
		return nil, nil
	}
	_, memberships, err := table.Select(ctx, l, nil, utils.JSON{field: id}, nil, nil, nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot read the users with %s %d, whose privilege versions must be raised", field, id)
	}
	for _, m := range memberships {
		userId, idErr := utils.GetInt64FromKV(m, "user_id")
		if idErr != nil {
			err = errors.Wrapf(idErr, "a membership with %s %d has no usable user_id", field, id)
			continue
		}
		userIds = append(userIds, userId)
	}
	return userIds, err
}

const accessRemovalOperation = "taking access away from a user who may be signed in"

const (
	reloadByEdit      = "edit the user"
	reloadByDelete    = "restore the user and delete the user again"
	reloadByRoleUsers = "edit each user who had the role"
	reloadByReset     = "reset the password again"
)

const nextWhenAccessRemovalKeepsFailing = "if it keeps failing, send the error_log_ref to the service's operator, who can find the full error in the log"

// accessRemovalRefused is the error of a change that takes access away and is not saved, because a version could not be
// raised before the commit: 503 for the client, with cause in the log only.
func accessRemovalRefused(cause error) error {
	return fmt.Errorf("%w: %w", api.NewAPIError(http.StatusServiceUnavailable, "ACCESS_CHANGE_NOT_SAVED", accessRemovalOperation,
		errors.New("the server could not reach the live sessions, which would have kept the old access"),
		"nothing was changed; send the request again in a moment; "+nextWhenAccessRemovalKeepsFailing), cause)
}

// accessRemovalNotEnded is the error of a change that takes access away and is saved, when the version could not be
// raised after the commit. next is the request that raises it later.
func accessRemovalNotEnded(cause error, next string) error {
	return fmt.Errorf("%w: %w", api.NewAPIError(http.StatusServiceUnavailable, "ACCESS_CHANGE_SAVED_SESSIONS_NOT_ENDED", accessRemovalOperation,
		errors.New("the server could not reach the live sessions just after it saved the change"),
		"the change is saved, but an open session of the user may keep the old access; "+next+" in a moment, which reloads the user's sessions; "+nextWhenAccessRemovalKeepsFailing), cause)
}

// IncrementUserPrivilegeVersion is RaiseUserPrivilegeVersion for a change that takes no access away: it logs an error and
// does not fail. A change that takes access away calls RaiseUserPrivilegeVersion and is refused on an error.
func (um *DxmUserManagement) IncrementUserPrivilegeVersion(ctx context.Context, userId int64) {
	if err := um.RaiseUserPrivilegeVersion(ctx, userId); err != nil {
		slog.Error("Live sessions of the user keep the access they hold until the version of the user's rights is raised", "user_id", userId, "error", err)
	}
}

// IncrementPrivilegeVersionForRole is IncrementUserPrivilegeVersion for each user who has the role. A change that takes
// a right away from the role calls RaisePrivilegeVersionForRole and is refused on an error.
func (um *DxmUserManagement) IncrementPrivilegeVersionForRole(ctx context.Context, l *dxlibLog.DXLog, roleId int64) {
	um.incrementMembers(ctx, l, um.UserRoleMembership, "role_id", roleId)
}

// IncrementPrivilegeVersionForOrganization is IncrementUserPrivilegeVersion for each member of the organization, so that
// their sessions pick up a change of the organization's status. A change that takes access away calls
// RaisePrivilegeVersionForOrganization before it is saved, and is refused on an error.
func (um *DxmUserManagement) IncrementPrivilegeVersionForOrganization(ctx context.Context, l *dxlibLog.DXLog, organizationId int64) {
	um.incrementMembers(ctx, l, um.UserOrganizationMembership, "organization_id", organizationId)
}

func (um *DxmUserManagement) incrementMembers(ctx context.Context, l *dxlibLog.DXLog, table *tables.DXTable, field string, id int64) {
	const message = "Live sessions of users with %s %d keep the access they hold until the version of their rights is raised: %v"
	ctx, cancel := raiseContext(ctx)
	defer cancel()
	userIds, err := um.memberUserIds(ctx, l, table, field, id)
	if err != nil {
		l.Errorf(err, message, field, id, err)
	}
	for i, userId := range userIds {
		if err := um.raiseVersion(ctx, userId); err != nil {
			l.Errorf(err, message, field, id, err)
			if ctx.Err() != nil {
				l.Errorf(ctx.Err(), "No time left to raise the versions of the last %d of the %d users with %s %d", len(userIds)-i-1, len(userIds), field, id)
				return
			}
		}
	}
}
