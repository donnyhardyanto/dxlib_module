package user_management

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/donnyhardyanto/dxlib/errors"
	dxlibLog "github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	goredis "github.com/go-redis/redis/v8"
)

func privilegeVersionKey(userId int64) string {
	return fmt.Sprintf("privilege_version:%d", userId)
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

// IncrementUserPrivilegeVersion increments privilege_version:{userId} in SessionRedis. Best-effort: logs error, does not fail.
func (um *DxmUserManagement) IncrementUserPrivilegeVersion(ctx context.Context, userId int64) {
	if um.SessionRedis == nil || um.SessionRedis.Connection == nil {
		// No session store wired: there are no live sessions to refresh
		return
	}
	key := privilegeVersionKey(userId)
	err := um.SessionRedis.Connection.Incr(ctx, key).Err()
	if err != nil {
		slog.Warn("Failed to increment privilege version for user", "user_id", userId, "error", err)
	}
}

// IncrementPrivilegeVersionForRole queries active UserRoleMembership for roleId, then increments privilege version for each affected user.
func (um *DxmUserManagement) IncrementPrivilegeVersionForRole(ctx context.Context, l *dxlibLog.DXLog, roleId int64) {
	if um.SessionRedis == nil || um.SessionRedis.Connection == nil {
		return
	}
	_, memberships, err := um.UserRoleMembership.Select(ctx, l, nil, utils.JSON{
		"role_id": roleId,
	}, nil, nil, nil, nil)
	if err != nil {
		l.Warnf("Failed to query role memberships for role %d: %v", roleId, err)
		return
	}
	for _, m := range memberships {
		userId, err := utils.GetInt64FromKV(m, "user_id")
		if err != nil {
			l.Warnf("Failed to get user_id from role membership: %v", err)
			continue
		}
		um.IncrementUserPrivilegeVersion(ctx, userId)
	}
}

// IncrementPrivilegeVersionForOrganization queries active UserOrganizationMembership for organizationId,
// then increments privilege version for each affected user. This forces session refresh for all members
// when organization status changes (e.g., activate, suspend, delete).
func (um *DxmUserManagement) IncrementPrivilegeVersionForOrganization(ctx context.Context, l *dxlibLog.DXLog, organizationId int64) {
	if um.SessionRedis == nil || um.SessionRedis.Connection == nil {
		return
	}
	_, memberships, err := um.UserOrganizationMembership.Select(ctx, l, nil, utils.JSON{
		"organization_id": organizationId,
	}, nil, nil, nil, nil)
	if err != nil {
		l.Warnf("Failed to query organization memberships for organization %d: %v", organizationId, err)
		return
	}
	for _, m := range memberships {
		userId, err := utils.GetInt64FromKV(m, "user_id")
		if err != nil {
			l.Warnf("Failed to get user_id from organization membership: %v", err)
			continue
		}
		um.IncrementUserPrivilegeVersion(ctx, userId)
	}
}
