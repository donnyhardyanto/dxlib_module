// Package user_management holds the users, organizations, roles, privileges, menu and messages of a service, and the
// handlers that change them. docs/user-management.md has the design and the steps for a service that uses them.
//
// Its tables are in the database schema user_management, which has the same tables, names and columns in every service.
// DxmUserManagement.PostgreSQLSchema gives the SQL that makes them on PostgreSQL. A service adds no table and no column
// there: what only it needs goes into tables in a schema of its own.
//
// A service in which a user belongs to one organization sets UserOrganizationMembershipType before Init, or calls
// SetUserOrganizationMembershipType. The default is many organizations for a user.
//
// A service that keeps data of its own beside a role, in a table that links to role.id, sets OnRoleAfterCreate and
// OnRoleAfterEdit. They run in the transaction that saves the role, so both are saved or neither is.
//
// Two rules are off until a service sets them. CallerMustHoldGivenPrivileges stops a caller from giving a right that the
// caller does not have. ProtectedRoleNameIds keeps the last active user of an important role. The handlers check them; a
// service that writes the tables itself, or calls the functions of a table such as Role.RequestSoftDelete, goes around
// them.
//
// A user, an organization, a role or a privilege that is marked as deleted gets no new link from a handler, and a deleted
// role is no parent for another one. The edits of an organization and of a user read the names of the columns that they
// check in any letter case. The edits of a role read their names in small letters only and ignore other fields.
//
// The menu is one tree in the database for all apps. An item shows to a user who has its privilege, so an item belongs to
// an app through the nameid of that privilege, which has the name of the app in front (app-a.job.create). MenuItemCreate,
// MenuItemEdit, MenuItemMove, MenuItemDelete and MenuItemList are the handlers of a menu page. MenuSynchronize writes the
// privileges and the menu that a service lists in its code; the service calls it at its start. All of these but
// MenuItemList need PostgreSQL.
//
// A user who signs in through an identity provider needs no password (UserCreateWithoutPassword) and has a link to the
// account there. The first sign-in of module/oidc_sign_in makes the link, or an administrator does: UserIdentityCreate
// adds one and UserIdentitySoftDelete removes it. These two need PostgreSQL.
package user_management

import (
	"context"
	"fmt"
	"strings"

	"github.com/donnyhardyanto/dxlib/api"
	dxlibBase "github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/db"
	"github.com/donnyhardyanto/dxlib/log"
	dxlibModule "github.com/donnyhardyanto/dxlib/module"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib/utils/string_template"
	"github.com/donnyhardyanto/dxlib_module/v2/module/push_notification"
)

// UserMessageChannelTypeIdFCM is the user_message_channel_type_id for FCM (= 1, matching
// self.go's SelfUserMessageSearchPagingList query). Defined locally to drop the former
// dependency on a private consumer library — dxlib_module now depends only on dxlib
// + public libraries.
const UserMessageChannelTypeIdFCM int64 = 1

const (
	UserStatusActive    = "ACTIVE"
	UserStatusSuspended = "SUSPENDED"
	UserStatusDeleted   = "DELETED"
)

const (
	OrganizationStatusActive    = "ACTIVE"
	OrganizationStatusSuspended = "SUSPENDED"
	OrganizationStatusDeleted   = "DELETED"
)

type UserOrganizationMembershipType string

const (
	UserOrganizationMembershipTypeSingleOrganizationPerUser   UserOrganizationMembershipType = "SINGLE_ORGANIZATION_PER_USER"
	UserOrganizationMembershipTypeMultipleOrganizationPerUser UserOrganizationMembershipType = "MULTIPLE_ORGANIZATION_PER_USER"
)

type DXMUserLoginIdSyncTo string

const (
	DXMUserLoginIdSyncToNone        DXMUserLoginIdSyncTo = "NONE"
	DXMUserLoginIdSyncToEmail       DXMUserLoginIdSyncTo = "EMAIL"
	DXMUserLoginIdSyncToPhoneNumber DXMUserLoginIdSyncTo = "PHONE_NUMBER"
	DXMUserLoginIdSyncToLdapLoginId DXMUserLoginIdSyncTo = "LDAP_LOGINID"
)

var (
	DXMUserLoginIdSyncToEnumSetAll = []any{DXMUserLoginIdSyncToNone, DXMUserLoginIdSyncToEmail, DXMUserLoginIdSyncToPhoneNumber, DXMUserLoginIdSyncToLdapLoginId}
)

const MinPasswordHashMethod byte = 2 // bcrypt — hardcoded floor

type OnUserPasswordValidationDef func(password string) (err error)
type DxmUserManagement struct {
	dxlibModule.DXModule
	CurrentPasswordHashMethod            byte
	UserPasswordEncryptionKeyDef         *databases.EncryptionKeyDef
	UserOrganizationMembershipType       UserOrganizationMembershipType
	SessionRedis                         *redis.DXRedis
	PreKeyRedis                          *redis.DXRedis
	User                                 *tables.DXTable
	UserPassword                         *tables.DXTable
	UserMessageChannelType               *tables.DXRawTable
	UserMessageCategory                  *tables.DXRawTable
	UserMessage                          *tables.DXTable
	Role                                 *tables.DXTable
	Organization                         *tables.DXTable
	OrganizationRoles                    *tables.DXTable
	UserOrganizationMembership           *tables.DXTable
	Privilege                            *tables.DXTable
	RolePrivilege                        *tables.DXTable
	UserRoleMembership                   *tables.DXTable
	MenuItem                             *tables.DXTable
	UserIdentityProvider                 *tables.DXTable
	UserIdentity                         *tables.DXTable
	OnUserFormatPasswordValidation       OnUserPasswordValidationDef
	OnUserAfterCreate                    func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, user utils.JSON, userPassword string) (err error)
	OnUserResetPassword                  func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, user utils.JSON, userPassword string) (err error)
	OnUserRoleMembershipAfterCreate      func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, userRoleMembership utils.JSON, organizationId int64) (err error)
	OnUserRoleMembershipBeforeSoftDelete func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, userRoleMembership utils.JSON) (err error)
	OnUserRoleMembershipBeforeHardDelete func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, userRoleMembership utils.JSON) (err error)
	OnUserBeforeDelete                   func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, userId int64) (err error)
	OnUserAfterDelete                    func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, userId int64) (err error)

	// OnRoleAfterCreate runs in RoleCreate, and OnRoleAfterEdit in RoleEdit and RoleEditByUid, after the role is
	// written and before the transaction dtx is committed. role is the saved row as the view v_role gives it. An error
	// rolls everything back and goes to the caller; return the one of aepr.WriteResponseAndNewErrorf to choose its
	// status. Never write a success answer: the handler does that after the commit. OnRoleAfterEdit also runs for an
	// edit that names no column of the role.
	OnRoleAfterCreate func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, role utils.JSON) (err error)
	OnRoleAfterEdit   func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, role utils.JSON) (err error)

	// CallerMustHoldGivenPrivileges refuses with 403 PRIVILEGE_NOT_HELD_BY_CALLER a caller who gives a role that holds a
	// privilege the caller does not have (UserRoleMembershipCreate, UserCreate, UserCreateV2, UserCreateWithoutPassword,
	// UserCreateBulk), who restores a user with such a role (UserUndelete), who adds a sign-in link to a user with such a
	// role (UserIdentityCreate), or who adds such a privilege to a role (RolePrivilegeCreate). The rights are those in the
	// database at that moment, for the user_id in LocalData; without one, or for a user who is not active, there are none.
	// EVERYTHING counts as each privilege. The RolePrivilege...Insert functions, which a service calls at its start, have
	// no caller and do not check.
	CallerMustHoldGivenPrivileges bool

	// ProtectedRoleNameIds are the nameids of roles that at least one active user of the service must keep. A change that
	// takes such a role away from the last one is refused with 409 LAST_PROTECTED_ROLE_HOLDER
	// (UserRoleMembershipSoftDelete, UserRoleMembershipHardDelete, UserSuspend, UserDelete, UserDeleteByUid, UserEdit,
	// UserEditByUid, RoleDelete, RoleDeleteByUid), and a change of the nameid with 409 PROTECTED_ROLE_NAMEID (RoleEdit,
	// RoleEditByUid). All organizations count together. The suspension or deletion of an organization is not checked.
	ProtectedRoleNameIds []string
}

func (um *DxmUserManagement) SetPasswordHashMethod(method byte) {
	if method < MinPasswordHashMethod {
		method = MinPasswordHashMethod
	}
	um.CurrentPasswordHashMethod = method
}

// SetUserOrganizationMembershipType sets UserOrganizationMembershipType and, after Init, the unique keys of
// UserOrganizationMembership and UserRoleMembership that go with it. Setting the field alone after Init leaves the keys
// of the earlier type in place. Call it before the service answers requests.
func (um *DxmUserManagement) SetUserOrganizationMembershipType(membershipType UserOrganizationMembershipType) {
	um.UserOrganizationMembershipType = membershipType
	organizationKeys, roleKeys := membershipUniqueKeys(membershipType)
	if um.UserOrganizationMembership != nil {
		um.UserOrganizationMembership.ValidationUniqueFieldNameGroups = organizationKeys
	}
	if um.UserRoleMembership != nil {
		um.UserRoleMembership.ValidationUniqueFieldNameGroups = roleKeys
	}
}

// membershipUniqueKeys gives the unique keys of user_organization_membership and user_role_membership, the same as
// user_management_schema_postgresql.sql makes. An empty type is MULTIPLE_ORGANIZATION_PER_USER.
func membershipUniqueKeys(membershipType UserOrganizationMembershipType) (organizationKeys, roleKeys [][]string) {
	if membershipType == UserOrganizationMembershipTypeSingleOrganizationPerUser {
		return [][]string{{"user_id"}}, [][]string{{"user_id", "role_id"}}
	}
	return [][]string{{"user_id", "organization_id"}}, [][]string{{"user_id", "organization_id", "role_id"}}
}

// Init sets the tables up. Set UserOrganizationMembershipType before it, or call SetUserOrganizationMembershipType
// after it: the unique keys of the two membership tables depend on it.
func (um *DxmUserManagement) Init(databaseNameId string, userPasswordEncryptionKeyDef *databases.EncryptionKeyDef) {
	um.DatabaseNameId = databaseNameId
	um.UserPasswordEncryptionKeyDef = userPasswordEncryptionKeyDef
	um.CurrentPasswordHashMethod = MinPasswordHashMethod
	userOrganizationMembershipKeys, userRoleMembershipKeys := membershipUniqueKeys(um.UserOrganizationMembershipType)
	um.User = tables.NewDXTableSimple(databaseNameId,
		"user_management.user", "user_management.user", "user_management.v_user",
		"id", "uid", "loginid", "data",
		nil,
		[][]string{{"loginid"}, {"identity_number"}},
		[]string{"loginid", "email", "fullname", "phonenumber", "status", "identity_number", "identity_type", "address_on_identity_card", "membership_number", "organization_name", "organization_type", "ldap_loginid", "attribute", "role_names_text", "role_nameids_text"},
		[]string{"fullname", "email", "membership_number", "organization_name", "status", "phonenumber", "loginid", "identity_type", "identity_number", "address_on_identity_card", "is_avatar_exist", "attribute", "ldap_loginid", "role_names_text", "role_nameids_text", "created_at", "created_by_user_nameid", "last_modified_at", "last_modified_by_user_nameid", "id", "uid"},
		[]string{"id", "uid", "loginid", "status", "identity_type", "identity_number", "address_on_identity_card", "is_avatar_exist", "membership_number", "ldap_loginid", "role_nameids_text", "created_at", "last_modified_at", "is_deleted", "organization_ids"},
	)
	um.User.FieldTypeMapping = db.DXDatabaseTableFieldTypeMapping{
		"organization_ids": types.APIParameterTypeArrayInt64,
	}

	um.User.DownloadableOrderByFieldNames = []string{
		"fullname", "email", "membership_number", "organization_name", "status",
		"phonenumber", "loginid", "identity_type", "identity_number",
		"created_at", "created_by_user_nameid", "last_modified_at", "last_modified_by_user_nameid",
		"id", "uid",
	}
	um.UserPassword = tables.NewDXTableWithEncryption(databaseNameId,
		"user_management.user_password", "user_management.user_password", "user_management.v_user_password",
		"id", "uid", "", "data",
		nil,
		[]databases.EncryptionColumnDef{
			{FieldName: "value_encrypted", DataFieldName: "value", AliasName: "value", EncryptionKeyDef: um.UserPasswordEncryptionKeyDef, HashFieldName: "", ViewHasDecrypt: true},
		},
		nil,
		nil,
		[]string{"user_id", "created_at", "id", "uid"},
		[]string{"id", "uid", "user_id", "created_at", "last_modified_at", "is_deleted"},
	)
	um.Role = tables.NewDXTableSimple(databaseNameId,
		"user_management.role", "user_management.role", "user_management.v_role",
		"id", "uid", "nameid", "data",
		nil,
		[][]string{{"nameid"}, {"name"}},
		[]string{"nameid", "name", "description", "created_by_user_nameid", "last_modified_by_user_nameid", "organization_types_text"},
		[]string{"name", "nameid", "description", "organization_types", "organization_types_text", "parent_id", "parent_uid", "absolute_path", "created_at", "created_by_user_nameid", "last_modified_at", "last_modified_by_user_nameid", "id", "uid"},
		[]string{"id", "uid", "parent_id", "parent_uid", "absolute_path", "nameid", "name", "description", "organization_types", "organization_types_text", "created_at", "last_modified_at", "is_deleted"},
	)
	um.Role.FieldNameForRowUtag = "utag"
	um.Role.DownloadableOrderByFieldNames = []string{"name", "nameid", "description", "organization_types", "created_at", "created_by_user_nameid", "last_modified_at", "last_modified_by_user_nameid", "id", "uid"}
	um.Role.FieldTypeMapping = db.DXDatabaseTableFieldTypeMapping{
		"organization_types": types.APIParameterTypeArrayString,
	}
	um.Organization = tables.NewDXTableSimple(databaseNameId,
		"user_management.organization", "user_management.organization", "user_management.v_organization",
		"id", "uid", "code", "data",
		nil,
		[][]string{{"code"}, {"name"}},
		[]string{"code", "name", "type", "address", "npwp", "email", "phonenumber", "status", "auth_source1", "auth_source2", "created_by_user_nameid", "last_modified_by_user_nameid", "tags", "role_names_text", "role_nameids_text"},
		[]string{"code", "name", "tags", "status", "parent_id", "parent_uid", "parent_name", "parent_code", "type", "email", "phonenumber", "npwp", "address", "auth_source1", "auth_source2", "attribute1", "attribute2", "role_names_text", "role_nameids_text", "created_at", "created_by_user_nameid", "last_modified_at", "last_modified_by_user_nameid", "id", "uid"},
		[]string{"id", "uid", "parent_id", "parent_uid", "parent_name", "parent_code", "code", "type", "status", "created_at", "last_modified_at", "is_deleted", "role_nameids_text"},
	)
	um.Organization.FieldNameForRowUtag = "utag"
	// Set download columns to match datatable columns
	um.Organization.DownloadableOrderByFieldNames = []string{"code", "name", "status", "type", "email", "phonenumber", "npwp", "address", "created_at", "created_by_user_nameid", "last_modified_at", "last_modified_by_user_nameid"}
	um.OrganizationRoles = tables.NewDXTableSimple(databaseNameId,
		"user_management.organization_role", "user_management.organization_role", "user_management.v_organization_role",
		"id", "uid", "", "data",
		nil,
		[][]string{{"organization_id", "role_id"}},
		[]string{"role_nameid", "role_name", "role_description", "organization_name", "organization_type", "organization_address"},
		[]string{"role_nameid", "role_name", "organization_id", "role_id", "created_at", "last_modified_at", "id", "uid"},
		[]string{"id", "uid", "organization_uid", "role_nameid", "role_name", "organization_id", "role_id", "created_at", "last_modified_at", "is_deleted"},
	)
	um.UserOrganizationMembership = tables.NewDXTableSimple(databaseNameId,
		"user_management.user_organization_membership", "user_management.user_organization_membership", "user_management.v_user_organization_membership",
		"id", "uid", "", "data",
		nil,
		userOrganizationMembershipKeys,
		[]string{"membership_number", "organization_name", "organization_type"},
		[]string{"user_id", "organization_id", "order_index", "created_at", "last_modified_at", "id", "uid"},
		[]string{"id", "uid", "user_id", "organization_id", "created_at", "last_modified_at", "is_deleted"},
	)
	um.Privilege = tables.NewDXTableSimple(databaseNameId,
		"user_management.privilege", "user_management.privilege", "user_management.v_privilege",
		"id", "uid", "nameid", "data",
		nil,
		[][]string{{"nameid"}},
		[]string{"nameid", "name", "description"},
		[]string{"name", "nameid", "description", "created_at", "created_by_user_nameid", "last_modified_at", "last_modified_by_user_nameid", "id", "uid", "menu_name", "parent_menu", "menu_item_id"},
		[]string{"id", "uid", "nameid", "created_at", "last_modified_at", "is_deleted", "menu_name", "parent_menu", "menu_item_id"},
	)
	// Set download columns without menu_name, parent_menu, menu_item_id
	um.Privilege.DownloadableOrderByFieldNames = []string{"name", "nameid", "description", "created_at", "created_by_user_nameid", "last_modified_at", "last_modified_by_user_nameid", "id", "uid"}
	um.RolePrivilege = tables.NewDXTableSimple(databaseNameId,
		"user_management.role_privilege", "user_management.role_privilege", "user_management.v_role_privilege",
		"id", "uid", "", "data",
		nil,
		[][]string{{"role_id", "privilege_id"}},
		[]string{"privilege_nameid", "privilege_name"},
		[]string{"role_id", "privilege_id", "privilege_nameid", "created_at", "last_modified_at", "id", "uid"},
		[]string{"id", "uid", "role_id", "role_uid", "privilege_id", "privilege_nameid", "created_at", "last_modified_at", "is_deleted"},
	)
	um.UserRoleMembership = tables.NewDXTableSimple(databaseNameId,
		"user_management.user_role_membership", "user_management.user_role_membership", "user_management.v_user_role_membership",
		"id", "uid", "", "data",
		nil,
		userRoleMembershipKeys,
		[]string{"role_nameid", "role_name"},
		[]string{"user_id", "role_utag", "role_nameid", "role_name", "role_id", "organization_id", "created_at", "last_modified_at", "id", "uid"},
		[]string{"id", "uid", "user_id", "role_id", "role_utag", "organization_id", "created_at", "last_modified_at", "is_deleted"},
	)
	um.MenuItem = tables.NewDXTableSimple(databaseNameId,
		"user_management.menu_item", "user_management.menu_item", "user_management.v_menu_item",
		"id", "uid", "composite_nameid", "data",
		nil,
		nil,
		[]string{"nameid", "name", "composite_nameid", "privilege_nameid"},
		[]string{"parent_id", "nameid", "name", "level", "item_index", "created_at", "last_modified_at", "id", "uid"},
		[]string{"id", "uid", "parent_id", "nameid", "composite_nameid", "privilege_id", "created_at", "last_modified_at", "is_deleted"},
	)
	um.UserIdentityProvider = tables.NewDXTableSimple(databaseNameId,
		"user_management.user_identity_provider", "user_management.user_identity_provider", "user_management.user_identity_provider",
		"id", "uid", "nameid", "data",
		nil,
		[][]string{{"nameid"}, {"issuer_address"}},
		[]string{"nameid", "name", "issuer_address"},
		[]string{"nameid", "name", "issuer_address", "created_at", "last_modified_at", "id", "uid"},
		[]string{"id", "uid", "nameid", "issuer_address", "created_at", "last_modified_at", "is_deleted"},
	)
	um.UserIdentity = tables.NewDXTableSimple(databaseNameId,
		"user_management.user_identity", "user_management.user_identity", "user_management.user_identity",
		"id", "uid", "", "data",
		nil,
		[][]string{{"user_identity_provider_id", "provider_user_id"}},
		[]string{"provider_user_id", "provider_organization"},
		[]string{"user_id", "user_identity_provider_id", "provider_organization", "provider_user_id", "created_at", "last_modified_at", "id", "uid"},
		[]string{"id", "uid", "user_id", "user_identity_provider_id", "provider_organization", "provider_user_id", "created_at", "last_modified_at", "is_deleted"},
	)
	um.UserMessageChannelType = tables.NewDXRawTableSimple(databaseNameId,
		"user_management.user_message_channel_type", "user_management.user_message_channel_type", "user_management.user_message_channel_type",
		"id", "uid", "nameid", "data",
		nil,
		[][]string{{"nameid"}, {"name"}},
		[]string{"nameid", "name"},
		[]string{"nameid", "name", "id", "uid"},
		[]string{"id", "uid", "nameid"},
	)
	um.UserMessageCategory = tables.NewDXRawTableSimple(databaseNameId,
		"user_management.user_message_category", "user_management.user_message_category", "user_management.user_message_category",
		"id", "uid", "nameid", "data",
		nil,
		[][]string{{"nameid"}, {"name"}},
		[]string{"nameid", "name"},
		[]string{"nameid", "name", "id", "uid"},
		[]string{"id", "uid", "nameid"},
	)
	um.UserMessage = tables.NewDXTableSimple(databaseNameId,
		"user_management.user_message", "user_management.user_message", "user_management.v_user_message",
		"id", "uid", "", "data",
		nil,
		nil,
		[]string{"title", "body", "user_message_channel_type_nameid", "user_message_channel_type_name", "user_message_category_nameid", "user_message_category_name"},
		[]string{"title", "body", "data", "id", "user_id", "user_message_channel_type_id", "user_message_category_id", "is_read", "sent_at", "arrive_at", "read_at", "created_at", "last_modified_at", "id", "uid"},
		[]string{"id", "uid", "user_id", "title", "body", "data", "user_message_channel_type_id", "user_message_category_id", "is_read", "created_at", "last_modified_at", "is_deleted"},
	)
	um.UserMessage.FieldTypeMapping = db.DXDatabaseTableFieldTypeMapping{
		"data": types.APIParameterTypeMapStringString,
	}
}

func OrganizationIdsFragment(dbType dxlibBase.DXDatabaseType, userIdRef string) string {
	switch dbType {
	case dxlibBase.DXDatabaseTypePostgreSQL, dxlibBase.DXDatabaseTypePostgresSQLV2:
		return getPostgreSQLOrganizationIdsFragment(userIdRef)
	case dxlibBase.DXDatabaseTypeSQLServer:
		return getSQLServerOrganizationIdsFragment(userIdRef)
	case dxlibBase.DXDatabaseTypeOracle:
		return getOracleOrganizationIdsFragment(userIdRef)
	case dxlibBase.DXDatabaseTypeMariaDB:
		return getMariaDBOrganizationIdsFragment(userIdRef)
	default:
		return getMariaDBOrganizationIdsFragment(userIdRef)
	}
}

func RoleNamesTextFragment(dbType dxlibBase.DXDatabaseType, userIdRef string) string {
	switch dbType {
	case dxlibBase.DXDatabaseTypePostgreSQL, dxlibBase.DXDatabaseTypePostgresSQLV2:
		return getPostgreSQLRoleNamesTextFragment(userIdRef)
	case dxlibBase.DXDatabaseTypeSQLServer:
		return getSQLServerRoleNamesTextFragment(userIdRef)
	case dxlibBase.DXDatabaseTypeOracle:
		return getOracleRoleNamesTextFragment(userIdRef)
	case dxlibBase.DXDatabaseTypeMariaDB:
		return getMariaDBRoleNamesTextFragment(userIdRef)
	default:
		return getMariaDBRoleNamesTextFragment(userIdRef)
	}
}

func RoleNameidsTextFragment(dbType dxlibBase.DXDatabaseType, userIdRef string) string {
	switch dbType {
	case dxlibBase.DXDatabaseTypePostgreSQL, dxlibBase.DXDatabaseTypePostgresSQLV2:
		return getPostgreSQLRoleNameidsTextFragment(userIdRef)
	case dxlibBase.DXDatabaseTypeSQLServer:
		return getSQLServerRoleNameidsTextFragment(userIdRef)
	case dxlibBase.DXDatabaseTypeOracle:
		return getOracleRoleNameidsTextFragment(userIdRef)
	case dxlibBase.DXDatabaseTypeMariaDB:
		return getMariaDBRoleNameidsTextFragment(userIdRef)
	default:
		return getMariaDBRoleNameidsTextFragment(userIdRef)
	}
}

func (um *DxmUserManagement) UserMessageCreateFCMAllApplication(ctx context.Context, l *log.DXLog, userId int64, userMessageCategoryId int64, templateTitle, templateBody string, templateData utils.JSON, attachedData map[string]string) (err error) {
	for key, value := range templateData {
		if nestedMap, ok := value.(map[string]any); ok {
			templateBody = string_template.ReplaceTagWithValue(templateBody, key, nestedMap)
			templateTitle = string_template.ReplaceTagWithValue(templateTitle, key, nestedMap)
		} else {
			placeholder := fmt.Sprintf("<%s>", key)
			aValue := fmt.Sprintf("%v", value)
			templateBody = strings.ReplaceAll(templateBody, placeholder, aValue)
			templateTitle = strings.ReplaceAll(templateTitle, placeholder, aValue)
		}
	}

	msgBody := templateBody
	msgTitle := templateTitle

	attachedDataAsJSON := utils.MapStringStringToJSON(attachedData)
	attachedDataAsJSONString, err := utils.JSONToString(attachedDataAsJSON)
	if err != nil {
		return err
	}

	userMessageId, err := um.UserMessage.InsertReturningId(ctx, l, utils.JSON{
		"user_message_channel_type_id": UserMessageChannelTypeIdFCM,
		"user_message_category_id":     userMessageCategoryId,
		"user_id":                      userId,
		"title":                        msgTitle,
		"body":                         msgBody,
		"data":                         attachedDataAsJSONString,
	})
	if err != nil {
		return err
	}

	err = push_notification.ModulePushNotification.FCM.AllApplicationSendToUser(ctx, l, userId, msgTitle, msgBody, attachedData, userMessageId)
	if err != nil {
		return err
	}

	return nil
}

var ModuleUserManagement DxmUserManagement

func init() {
	ModuleUserManagement = DxmUserManagement{
		UserOrganizationMembershipType: UserOrganizationMembershipTypeMultipleOrganizationPerUser,
	}
}
