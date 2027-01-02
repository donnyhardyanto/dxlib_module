package user_management

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/db"
	"github.com/donnyhardyanto/dxlib/errors"
	dxlibLog "github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib/utils/crypto/datablock"
	"github.com/donnyhardyanto/dxlib/utils/crypto/rand"
	utilsJson "github.com/donnyhardyanto/dxlib/utils/json"
	"github.com/donnyhardyanto/dxlib/utils/lv"
	security "github.com/donnyhardyanto/dxlib/utils/security"
	"github.com/donnyhardyanto/dxlib_module/v2/base"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/rowbool"
	"github.com/tealeg/xlsx"
)

func (um *DxmUserManagement) UserCreateBulk(aepr *api.DXAPIEndPointRequest) (err error) {
	// Get the request body stream
	bs := aepr.Request.Body
	if bs == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity,
			"FAILED_TO_GET_BODY_STREAM",
			"FAILED_TO_GET_BODY_STREAM:OPERATION=%s", "UserCreateBulk")
	}
	defer func() {
		_ = bs.Close()
	}()

	// Read the entire request body into a buffer
	var buf bytes.Buffer
	_, err = io.Copy(&buf, bs)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity,
			"FAILED_TO_READ_REQUEST_BODY",
			"FAILED_TO_READ_REQUEST_BODY:OPERATION=%s,ERROR=%+v", "UserCreateBulk", err.Error())
	}

	// Determine the file type and parse accordingly
	contentType := utils.GetStringFromMapStringStringDefault(aepr.EffectiveRequestHeader, "Content-Type", "")
	if strings.Contains(contentType, "csv") {
		err = um.parseAndCreateUsersFromCSV(&buf, aepr)
	} else if strings.Contains(contentType, "excel") || strings.Contains(contentType, "spreadsheetml") {
		err = um.parseAndCreateUsersFromXLSX(&buf, aepr)
	} else {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnsupportedMediaType,
			"UNSUPPORTED_FILE_TYPE",
			"UNSUPPORTED_FILE_TYPE:CONTENT_TYPE=%s", contentType)
	}

	if err != nil {
		return errors.Wrap(err, "error occurred")
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, nil)
	return nil
}

func (um *DxmUserManagement) parseAndCreateUsersFromCSV(buf *bytes.Buffer, aepr *api.DXAPIEndPointRequest) error {
	// Create a new reader with comma as a delimiter
	reader := csv.NewReader(buf)
	reader.Comma = ';'          // Set comma as a delimiter
	reader.LazyQuotes = true    // Handle quotes more flexibly
	reader.FieldsPerRecord = -1 // Allow variable number of fields

	// Read the header row
	headers, err := reader.Read()
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity,
			"FAILED_TO_READ_CSV_HEADERS", "FAILED_TO_READ_CSV_HEADERS:%s", err.Error())
	}
	headers = csvHeader(headers)

	// Process each row
	lineNum := 1 // Keep track of line numbers for error reporting
	for {
		lineNum++
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "",
				"FAILED_TO_PARSE_CSV_LINE_%d: %s", lineNum, err.Error())
		}

		// Create user data map
		userData := csvRow(headers, record)

		// Skip empty rows
		if len(userData) == 0 {
			continue
		}

		// Create user
		err = um.doUserCreate(aepr, userData)
		if refusal := bulkLineRefusal(err, lineNum); refusal != nil {
			return refusal
		}
		if err != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "",
				"FAILED_TO_CREATE_USER_LINE_%d: %s", lineNum, err.Error())
		}
	}

	return nil
}

func (um *DxmUserManagement) parseAndCreateUsersFromXLSX(buf *bytes.Buffer, aepr *api.DXAPIEndPointRequest) error {
	xlFile, err := xlsx.OpenBinary(buf.Bytes())
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "FAILED_TO_PARSE_XLSX: %s", err.Error())
	}

	for _, sheet := range xlFile.Sheets {
		if len(sheet.Rows) < 2 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "XLSX_FILE_MUST_HAVE_HEADER_AND_DATA")
		}

		// Validate and extract headers
		headers := make([]string, 0, len(sheet.Rows[0].Cells))
		for _, cell := range sheet.Rows[0].Cells {
			header := strings.TrimSpace(cell.String())
			if header == "" {
				return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "EMPTY_HEADER_NOT_ALLOWED")
			}
			headers = append(headers, header)
		}

		// Process data rows
		for rowIdx, row := range sheet.Rows[1:] {
			userData := make(map[string]interface{}, len(headers))

			if len(row.Cells) == 0 {
				continue // Skip empty rows
			}

			// Map cell values to headers with type conversion
			for i, cell := range row.Cells {
				if i >= len(headers) {
					break
				}

				value := strings.TrimSpace(cell.String())
				if value == "" {
					continue // Skip empty values instead of adding them to userData
				}

				// Try to convert numeric values for specific columns
				if um.isNumericUserColumn(headers[i]) {
					if numVal, err := cell.Float(); err == nil {
						userData[headers[i]] = numVal
					} else {
						return aepr.WriteResponseAndNewErrorf(
							http.StatusUnprocessableEntity, "",
							"INVALID_NUMERIC_VALUE_AT_ROW_%d_COLUMN_%s: %q",
							rowIdx+2,
							headers[i],
							value,
						)
					}
				} else {
					userData[headers[i]] = value
				}
			}

			if len(userData) == 0 {
				continue
			}

			if err = um.doUserCreate(aepr, userData); err != nil {
				if refusal := bulkLineRefusal(err, rowIdx+2); refusal != nil {
					return refusal
				}
				// Check for specific PostgreSQL errors
				if strings.Contains(err.Error(), "invalid input syntax for type double precision") {
					return aepr.WriteResponseAndNewErrorf(
						http.StatusUnprocessableEntity, "",
						"INVALID_NUMERIC_VALUE_AT_ROW_%d: Please ensure all numeric fields contain valid numbers",
						rowIdx+2,
					)
				}
				return aepr.WriteResponseAndNewErrorf(
					http.StatusUnprocessableEntity, "",
					"FAILED_TO_CREATE_USER_AT_ROW_%d: %s",
					rowIdx+2,
					err.Error(),
				)
			}
		}
	}

	return nil
}

// Helper function to identify numeric columns for users
func (um *DxmUserManagement) isNumericUserColumn(header string) bool {
	// Add your numeric column names here for users
	numericColumns := map[string]bool{
		"organization_id": true,
		"role_id":         true,
		// Add other numeric column names as needed
	}

	header = strings.ToLower(header)
	return numericColumns[header]
}

// bulkUserColumnAsInt64 reads a numeric column of a bulk import row. XLSX rows
// carry numeric columns as float64, CSV rows carry every value as a string.
func bulkUserColumnAsInt64(userData map[string]interface{}, column string) (value int64, isSet bool, err error) {
	switch v := userData[column].(type) {
	case nil:
		return 0, false, nil
	case float64:
		value, ok := int64FromJSONNumber(v)
		if !ok {
			return 0, false, errors.Errorf("%s %v is not a whole number", column, v)
		}
		return value, true, nil
	case string:
		value, err = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return 0, false, errors.Errorf("%s '%s' is not a number", column, v)
		}
		return value, true, nil
	default:
		return 0, false, errors.Errorf("%s has unexpected type %T", column, v)
	}
}

// Helper function to create a user with proper validation
func (um *DxmUserManagement) doUserCreate(aepr *api.DXAPIEndPointRequest, userData map[string]interface{}) error {
	ctx, log := aepr.Context, &aepr.Log

	// Validate required fields
	loginid, ok := userData["loginid"].(string)
	if !ok || loginid == "" {
		return errors.Errorf("loginid is required")
	}

	email, ok := userData["email"].(string)
	if !ok || email == "" {
		return errors.Errorf("email is required")
	}

	fullname, ok := userData["fullname"].(string)
	if !ok || fullname == "" {
		return errors.Errorf("fullname is required")
	}

	phonenumber, ok := userData["phonenumber"].(string)
	if !ok || phonenumber == "" {
		return errors.Errorf("phonenumber is required")
	}

	// Get organization ID
	var organizationId int64
	orgId, isOrgIdSet, err := bulkUserColumnAsInt64(userData, "organization_id")
	if err != nil {
		return err
	}
	if isOrgIdSet {
		organizationId = orgId
	} else if orgName, ok := userData["organization_name"].(string); ok && orgName != "" {
		// Look up organization by name
		_, org, err := um.Organization.SelectOne(ctx, log, nil, utils.JSON{
			"name": orgName,
		}, nil, nil)
		if err != nil {
			return errors.Errorf("failed to find organization '%s': %v", orgName, err)
		}
		if org == nil {
			return errors.Errorf("organization '%s' not found", orgName)
		}
		organizationId, err = utils.GetInt64FromKV(org, "id")
		if err != nil {
			return err
		}
	} else {
		return errors.Errorf("organization_id or organization_name is required")
	}

	// Get role ID. There is no default: a role that nobody asked for can have each privilege
	roleId, isRoleIdSet, err := bulkUserColumnAsInt64(userData, "role_id")
	if err != nil {
		return err
	}
	if !isRoleIdSet {
		return api.NewAPIError(http.StatusUnprocessableEntity, ReasonRoleIdMissing, "creating the user "+loginid+" from a file",
			errors.New("the line has no role_id"), nextRoleId)
	}

	if reason, err := um.organizationOrRoleNotFound(aepr, organizationId, roleId); err != nil {
		return err
	} else if reason != "" {
		return errors.Errorf("%s: organization %d, role %d", reason, organizationId, roleId)
	}

	// Generate a default password (will be reset later)
	defaultPassword := generateRandomString(12)

	// Build user object
	userObj := utils.JSON{
		"loginid":              loginid,
		"email":                email,
		"fullname":             fullname,
		"phonenumber":          phonenumber,
		"status":               UserStatusActive,
		"must_change_password": true, // Force password change on first login
		"is_avatar_exist":      false,
	}

	// Handle optional fields
	if attribute, ok := userData["attribute"].(string); ok && attribute != "" {
		userObj["attribute"] = attribute
	}

	if identityNumber, ok := userData["identity_number"].(string); ok && identityNumber != "" {
		userObj["identity_number"] = identityNumber
	}

	if identityType, ok := userData["identity_type"].(string); ok && identityType != "" {
		userObj["identity_type"] = identityType
	}

	if gender, ok := userData["gender"].(string); ok && gender != "" {
		userObj["gender"] = gender
	}

	if addressOnId, ok := userData["address_on_identity_card"].(string); ok && addressOnId != "" {
		userObj["address_on_identity_card"] = addressOnId
	}

	membershipNumber, ok := userData["membership_number"].(string)
	if !ok {
		membershipNumber = ""
	}

	// Create a user in a transaction
	var userId int64

	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(ctx, log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) error {
		// Check if a user already exists
		_, existingUser, err := um.User.TxSelectOne(tx, nil, utils.JSON{
			"loginid": loginid,
		}, nil, nil, nil)
		if err != nil {
			return err
		}
		if existingUser != nil {
			return errors.Errorf("user with loginid '%s' already exists", loginid)
		}

		if err = um.refuseGiveRole(aepr, tx, roleId, "new user "+loginid); err != nil {
			return err
		}

		// Create user
		userId, err = um.User.TxInsertReturningId(tx, userObj)
		if err != nil {
			return err
		}

		// Create organization membership
		_, err = um.UserOrganizationMembership.TxInsertReturningId(tx, map[string]any{
			"user_id":           userId,
			"organization_id":   organizationId,
			"membership_number": membershipNumber,
		})
		if err != nil {
			return err
		}

		// Create role membership
		userRoleMembershipId, err := um.UserRoleMembership.TxInsertReturningId(tx, map[string]any{
			"user_id":         userId,
			"organization_id": organizationId,
			"role_id":         roleId,
		})
		if err != nil {
			return err
		}

		// Create password
		err = um.TxUserPasswordCreate(tx, userId, defaultPassword)
		if err != nil {
			return err
		}

		// Call post-create hooks if they exist
		if um.OnUserAfterCreate != nil {
			_, user, err := um.User.TxSelectOne(tx, nil, utils.JSON{
				"id": userId,
			}, nil, nil, nil)
			if err != nil {
				return err
			}
			err = um.OnUserAfterCreate(nil, tx, user, defaultPassword) // Pass nil for aepr since we don't have it in this context
			if err != nil {
				return err
			}
		}

		if um.OnUserRoleMembershipAfterCreate != nil {
			_, userRoleMembership, err := um.UserRoleMembership.TxSelectOne(tx, nil, utils.JSON{
				"id": userRoleMembershipId,
			}, nil, nil, nil)
			if err != nil {
				return err
			}
			err = um.OnUserRoleMembershipAfterCreate(aepr, tx, userRoleMembership, organizationId)
			if err != nil {
				return err
			}
		}

		return nil
	})

	if err != nil {
		return err
	}

	log.Infof("Created user: %s (ID: %d, Org: %d, Role: %d)", loginid, userId, organizationId, roleId)
	return nil
}

// organizationOrRoleNotFound is the reason code when the organization or the role that a new user gets is not there or
// is deleted. An error is a database that did not answer.
func (um *DxmUserManagement) organizationOrRoleNotFound(aepr *api.DXAPIEndPointRequest, organizationId, roleId int64) (reason string, err error) {
	_, organization, err := um.Organization.GetByIdNotDeleted(aepr.Context, &aepr.Log, organizationId, "id")
	if err != nil {
		return "", err
	}
	if organization == nil {
		return "ORGANIZATION_NOT_FOUND", nil
	}
	_, role, err := um.Role.GetByIdNotDeleted(aepr.Context, &aepr.Log, roleId, "id")
	if err != nil {
		return "", err
	}
	if role == nil {
		return "ROLE_NOT_FOUND", nil
	}
	return "", nil
}

func (um *DxmUserManagement) organizationAndRoleOr400(aepr *api.DXAPIEndPointRequest, organizationId, roleId int64) error {
	reason, err := um.organizationOrRoleNotFound(aepr, organizationId, roleId)
	if err != nil {
		return err
	}
	if reason != "" {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, reason, "")
	}
	return nil
}

func (um *DxmUserManagement) UserSearchPaging(aepr *api.DXAPIEndPointRequest) (err error) {
	t := um.User

	qb := t.NewTableSelectQueryBuilder()

	return t.DoRequestSearchPagingList(aepr, qb, func(aepr *api.DXAPIEndPointRequest, list []utils.JSON) ([]utils.JSON, error) {
		for i, row := range list {
			userId, err := utils.GetInt64FromKV(row, "id")
			if err != nil {
				return list, err
			}
			_, userOrganizationMemberships, err := um.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, utils.JSON{
				"user_id": userId,
			}, nil, nil, nil, nil)
			if err != nil {
				return list, err
			}
			list[i]["organizations"] = userOrganizationMemberships
			_, userRoleMemberships, err := um.UserRoleMembership.Select(aepr.Context, &aepr.Log, nil, utils.JSON{
				"user_id": userId,
			}, nil, nil, nil, nil)
			if err != nil {
				return list, err
			}
			list[i]["roles"] = userRoleMemberships
		}
		return list, nil
	})
}

func (um *DxmUserManagement) UserCreate(aepr *api.DXAPIEndPointRequest) (err error) {
	organizationId, ok := parameterValue[int64](aepr, "organization_id")
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "ORGANIZATION_ID_MISSING", "")
	}

	roleId, ok := parameterValue[int64](aepr, "role_id")
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "ROLE_ID_MISSING", "")
	}
	if err = um.organizationAndRoleOr400(aepr, organizationId, roleId); err != nil {
		return err
	}

	passwordI, ok := parameterValue[string](aepr, "password_i")
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "PASSWORD_PREKEY_INDEX_MISSING", "")
	}

	passwordD, ok := parameterValue[string](aepr, "password_d")
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "PASSWORD_DATA_BLOCK_MISSING", "")
	}

	lvPayloadElements, _, _, err := um.PreKeyUnpack(aepr.Context, passwordI, passwordD)
	if err != nil {
		return err
	}

	if len(lvPayloadElements) < 1 {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:PAYLOAD_LESS_THAN_1_ELEMENTS")
	}

	lvPayloadPassword := lvPayloadElements[0]
	userPassword := string(lvPayloadPassword.Value)

	if um.OnUserFormatPasswordValidation != nil {
		err = um.OnUserFormatPasswordValidation(userPassword)
		if err != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity,
				"INVALID_PASSWORD_FORMAT",
				"NOT_ERROR:INVALID_PASSWORD_FORMAT:DETAIL=%s", err.Error())
		}
	}

	attribute, ok := parameterValue[string](aepr, "attribute")
	if !ok {
		attribute = ""
	}

	_, loginId, err := aepr.GetParameterValueAsString("loginid")
	if err != nil {
		return err
	}
	_, email, err := aepr.GetParameterValueAsString("email")
	if err != nil {
		return err
	}
	_, fullname, err := aepr.GetParameterValueAsString("fullname")
	if err != nil {
		return err
	}
	_, phonenumber, err := aepr.GetParameterValueAsString("phonenumber")
	if err != nil {
		return err
	}
	status := UserStatusActive

	p := utils.JSON{
		"loginid":              loginId,
		"email":                email,
		"fullname":             fullname,
		"phonenumber":          phonenumber,
		"status":               status,
		"attribute":            attribute,
		"must_change_password": false,
		"is_avatar_exist":      false,
	}

	identityNumber, ok := parameterValue[string](aepr, "identity_number")
	if ok {
		p["identity_number"] = identityNumber
	}

	identityType, ok := parameterValue[string](aepr, "identity_type")
	if ok {
		p["identity_type"] = identityType
	}

	gender, ok := parameterValue[string](aepr, "gender")
	if ok {
		p["gender"] = gender
	}

	addressOnIdentityCard, ok := parameterValue[string](aepr, "address_on_identity_card")
	if ok {
		p["address_on_identity_card"] = addressOnIdentityCard
	}

	membershipNumber, ok := parameterValue[string](aepr, "membership_number")
	if !ok {
		membershipNumber = ""
	}

	var userId int64
	var userUid string
	var userOrganizationMembershipUid string
	var userRoleMembershipId int64
	var userRoleMembershipUid string

	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) (err2 error) {
		_, user, err2 := um.User.TxSelectOne(tx, nil, utils.JSON{
			"loginid": loginId,
		}, nil, nil, nil)
		if err2 != nil {
			return err2
		}
		if user != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "USER_ALREADY_EXISTS", "USER_ALREADY_EXISTS:%v", loginId)
		}
		if err2 = um.refuseGiveRole(aepr, tx, roleId, "new user "+loginId); err2 != nil {
			return err2
		}
		_, userReturning, err2 := um.User.TxInsertWithAudit(aepr, tx, p, []string{"id", "uid"})
		if err2 != nil {
			return refusedByDatabase(um.User.GetFullTableName(), err2)
		}
		userId, _ = utilsJson.GetInt64(userReturning, "id")
		if uid, ok := userReturning["uid"].(string); ok {
			userUid = uid
		}

		_, orgMemberReturning, err2 := um.UserOrganizationMembership.TxInsertWithAudit(aepr, tx, map[string]any{
			"user_id":           userId,
			"organization_id":   organizationId,
			"membership_number": membershipNumber,
		}, []string{"uid"})
		if err2 != nil {
			return refusedByDatabase(um.UserOrganizationMembership.GetFullTableName(), err2)
		}
		if uid, ok := orgMemberReturning["uid"].(string); ok {
			userOrganizationMembershipUid = uid
		}

		_, roleMemberReturning, err2 := um.UserRoleMembership.TxInsertWithAudit(aepr, tx, map[string]any{
			"user_id":         userId,
			"organization_id": organizationId,
			"role_id":         roleId,
		}, []string{"id", "uid"})
		if err2 != nil {
			return refusedByDatabase(um.UserRoleMembership.GetFullTableName(), err2)
		}
		userRoleMembershipId, _ = utilsJson.GetInt64(roleMemberReturning, "id")
		if uid, ok := roleMemberReturning["uid"].(string); ok {
			userRoleMembershipUid = uid
		}

		err2 = um.TxUserPasswordCreate(tx, userId, userPassword)
		if err2 != nil {
			return refusedByDatabase(um.UserPassword.GetFullTableName(), err2)
		}

		if um.OnUserAfterCreate != nil {
			_, user, err2 = um.User.TxSelectOne(tx, nil, utils.JSON{
				"id": userId,
			}, nil, nil, nil)
			if err2 != nil {
				return err2
			}
			err2 = um.OnUserAfterCreate(aepr, tx, user, userPassword)
			if err2 != nil {
				return err2
			}
		}

		_, userRoleMembership, err := um.UserRoleMembership.TxSelectOne(tx, nil, utils.JSON{
			"id": userRoleMembershipId,
		}, nil, nil, nil)
		if err != nil {
			return err
		}
		if um.OnUserRoleMembershipAfterCreate != nil {
			err2 = um.OnUserRoleMembershipAfterCreate(aepr, tx, userRoleMembership, organizationId)
			if err2 != nil {
				return err2
			}
		}
		return nil
	})

	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"data": utils.JSON{
			"uid":                              userUid,
			"user_organization_membership_uid": userOrganizationMembershipUid,
			"user_role_membership_uid":         userRoleMembershipUid,
		}})

	return nil
}

func (um *DxmUserManagement) UserCreateV2(aepr *api.DXAPIEndPointRequest) (err error) {
	return um.userCreateV2(aepr, true)
}

// UserCreateWithoutPassword is UserCreateV2 for a user who signs in through an identity provider or with a passkey. It
// takes the same parameters without the password, and stores none: a parameter password is not read. The first sign-in
// with module/oidc_sign_in links such a user by the email address, so check the address before you send it: whoever has
// that mailbox gets the account.
//
// OnUserFormatPasswordValidation does not run, and OnUserAfterCreate gets an empty password. A service without a
// UserPasswordEncryptionKeyDef can use it too. In one that has the key, UserResetPassword gives the user a password later.
func (um *DxmUserManagement) UserCreateWithoutPassword(aepr *api.DXAPIEndPointRequest) (err error) {
	return um.userCreateV2(aepr, false)
}

// userCreateV2 makes a user. Without withPassword it reads and stores no password. A password that is sent empty is still
// a password.
func (um *DxmUserManagement) userCreateV2(aepr *api.DXAPIEndPointRequest, withPassword bool) (err error) {
	var organizationId int64
	var roleId int64
	var ok bool
	hasOrganizationRole := false

	if paramValue, exists := aepr.ParameterValues["organization_id"]; exists && paramValue != nil {
		organizationId, ok = paramValue.Value.(int64)
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "ORGANIZATION_ID_MISSING", "")
		}

		if paramValueRole, existsRole := aepr.ParameterValues["role_id"]; existsRole && paramValueRole != nil {
			roleId, ok = paramValueRole.Value.(int64)
			if !ok {
				return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "ROLE_ID_MISSING", "")
			}
		} else {
			return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "ROLE_ID_MISSING_WHEN_ORGANIZATION_ID_PROVIDED", "")
		}
		if err = um.organizationAndRoleOr400(aepr, organizationId, roleId); err != nil {
			return err
		}
		hasOrganizationRole = true
	}

	var userPassword string
	if withPassword {
		userPassword, ok = parameterValue[string](aepr, "password")
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "PASSWORD_MISSING", "")
		}
	}

	attribute, ok := parameterValue[string](aepr, "attribute")
	if !ok {
		attribute = ""
	}

	_, loginId, err := aepr.GetParameterValueAsString("loginid")
	if err != nil {
		return err
	}
	_, email, err := aepr.GetParameterValueAsString("email")
	if err != nil {
		return err
	}
	_, fullname, err := aepr.GetParameterValueAsString("fullname")
	if err != nil {
		return err
	}
	_, phonenumber, err := aepr.GetParameterValueAsString("phonenumber")
	if err != nil {
		return err
	}
	_, isOrganic, err := aepr.GetParameterValueAsBool("is_organic", false)
	if err != nil {
		return err
	}
	_, loginIdSyncTo, err := aepr.GetParameterValueAsString("loginid_sync_to", string(DXMUserLoginIdSyncToNone))
	if err != nil {
		return err
	}
	if loginIdSyncTo == "" {
		loginIdSyncTo = string(DXMUserLoginIdSyncToNone)
	}

	_, membershipNumber, err := aepr.GetParameterValueAsString("membership_number", "")
	if err != nil {
		return err
	}
	status := UserStatusActive

	_, ldapLoginId, _ := aepr.GetParameterValueAsString("ldap_loginid", "")

	loginidSyncToAsEnum := DXMUserLoginIdSyncTo(loginIdSyncTo)
	switch loginidSyncToAsEnum {
	case DXMUserLoginIdSyncToNone:
		break
	case DXMUserLoginIdSyncToEmail:
		loginId = email
	case DXMUserLoginIdSyncToPhoneNumber:
		loginId = phonenumber
	case DXMUserLoginIdSyncToLdapLoginId:
		if ldapLoginId == "" {
			return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "EMPTY_LDAP_LOGINID_FOR_SYNC", "EMPTY_LDAP_LOGINID_FOR_SYNC:ldap_loginid must not be empty when loginid_sync_to is LDAP_LOGINID")
		}
		loginId = ldapLoginId
	default:
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "INVALID_LOGINID_SYNC_TO", "INVALID_LOGINID_SYNC_TO:%s", loginIdSyncTo)
	}

	p := utils.JSON{
		"loginid":              loginId,
		"email":                email,
		"fullname":             fullname,
		"phonenumber":          phonenumber,
		"status":               status,
		"attribute":            attribute,
		"must_change_password": false,
		"is_avatar_exist":      false,
		"is_organic":           isOrganic,
		"loginid_sync_to":      loginIdSyncTo,
		"ldap_loginid":         ldapLoginId,
	}

	identityNumber, ok := parameterValue[string](aepr, "identity_number")
	if ok {
		p["identity_number"] = identityNumber
	}

	identityType, ok := parameterValue[string](aepr, "identity_type")
	if ok {
		p["identity_type"] = identityType
	}

	gender, ok := parameterValue[string](aepr, "gender")
	if ok {
		p["gender"] = gender
	}

	addressOnIdentityCard, ok := parameterValue[string](aepr, "address_on_identity_card")
	if ok {
		p["address_on_identity_card"] = addressOnIdentityCard
	}

	if withPassword && um.OnUserFormatPasswordValidation != nil {
		err = um.OnUserFormatPasswordValidation(userPassword)
		if err != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity,
				"INVALID_PASSWORD_FORMAT",
				"NOT_ERROR:INVALID_PASSWORD_FORMAT:DETAIL=%s", err.Error())
		}
	}

	var userId int64
	var userUid string
	var userOrganizationMembershipUid string
	var userRoleMembershipId int64
	var userRoleMembershipUid string

	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) (err2 error) {
		_, user, err2 := um.User.TxSelectOne(tx, nil, utils.JSON{
			"loginid": loginId,
		}, nil, nil, nil)
		if err2 != nil {
			return err2
		}
		if user != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "USER_ALREADY_EXISTS", "USER_ALREADY_EXISTS:%v", loginId)
		}

		if identityNumber != "" {
			_, existingUserByIdentity, err2 := um.User.TxSelectOne(tx, nil, utils.JSON{
				"identity_number": identityNumber,
			}, nil, nil, nil)
			if err2 != nil {
				return err2
			}
			if existingUserByIdentity != nil {
				return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "IDENTITY_NUMBER_ALREADY_EXISTS", "IDENTITY_NUMBER_ALREADY_EXISTS:%v", identityNumber)
			}
		}

		if hasOrganizationRole {
			if err2 = um.refuseGiveRole(aepr, tx, roleId, "new user "+loginId); err2 != nil {
				return err2
			}
		}

		_, userReturning, err2 := um.User.TxInsertWithAudit(aepr, tx, p, []string{"id", "uid"})
		if err2 != nil {
			return refusedByDatabase(um.User.GetFullTableName(), err2)
		}
		userId, _ = utilsJson.GetInt64(userReturning, "id")
		if uid, ok := userReturning["uid"].(string); ok {
			userUid = uid
		}

		if hasOrganizationRole {
			_, orgMemberReturning, err2 := um.UserOrganizationMembership.TxInsertWithAudit(aepr, tx, map[string]any{
				"user_id":           userId,
				"organization_id":   organizationId,
				"membership_number": membershipNumber,
			}, []string{"uid"})
			if err2 != nil {
				return refusedByDatabase(um.UserOrganizationMembership.GetFullTableName(), err2)
			}
			if uid, ok := orgMemberReturning["uid"].(string); ok {
				userOrganizationMembershipUid = uid
			}

			_, roleMemberReturning, err2 := um.UserRoleMembership.TxInsertWithAudit(aepr, tx, map[string]any{
				"user_id":         userId,
				"organization_id": organizationId,
				"role_id":         roleId,
			}, []string{"id", "uid"})
			if err2 != nil {
				return refusedByDatabase(um.UserRoleMembership.GetFullTableName(), err2)
			}
			userRoleMembershipId, _ = utilsJson.GetInt64(roleMemberReturning, "id")
			if uid, ok := roleMemberReturning["uid"].(string); ok {
				userRoleMembershipUid = uid
			}
		}

		if withPassword {
			err2 = um.TxUserPasswordCreate(tx, userId, userPassword)
			if err2 != nil {
				return refusedByDatabase(um.UserPassword.GetFullTableName(), err2)
			}
		}

		if um.OnUserAfterCreate != nil {
			_, user, err2 = um.User.TxSelectOne(tx, nil, utils.JSON{
				"id": userId,
			}, nil, nil, nil)
			if err2 != nil {
				return err2
			}
			err2 = um.OnUserAfterCreate(aepr, tx, user, userPassword)
			if err2 != nil {
				return err2
			}
		}

		if hasOrganizationRole {
			_, userRoleMembership, err2 := um.UserRoleMembership.TxSelectOne(tx, nil, utils.JSON{
				"id": userRoleMembershipId,
			}, nil, nil, nil)
			if err2 != nil {
				return err2
			}
			if um.OnUserRoleMembershipAfterCreate != nil {
				err2 = um.OnUserRoleMembershipAfterCreate(aepr, tx, userRoleMembership, organizationId)
				if err2 != nil {
					return err2
				}
			}
		}
		return nil
	})

	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"data": utils.JSON{
			"uid":                              userUid,
			"user_organization_membership_uid": userOrganizationMembershipUid,
			"user_role_membership_uid":         userRoleMembershipUid,
		}})

	return nil
}

func (um *DxmUserManagement) UserRead(aepr *api.DXAPIEndPointRequest) (err error) {
	return um.User.RequestRead(aepr)
}

func (um *DxmUserManagement) UserReadByUid(aepr *api.DXAPIEndPointRequest) (err error) {
	return um.User.RequestReadByUid(aepr)
}

func (um *DxmUserManagement) DoUserEdit(aepr *api.DXAPIEndPointRequest, userId int64) (id int64, userUid any, err error) {
	t := um.User

	_, newKeyValues, err := aepr.GetParameterValueAsJSON("new")
	if err != nil {
		return 0, nil, err
	}
	if err = useColumnNames(aepr, newKeyValues, "membership_number", "identity_number", "loginid_sync_to", "status"); err != nil {
		return 0, nil, err
	}
	if dropped := DropBuiltInRowFields(newKeyValues); len(dropped) > 0 {
		aepr.Log.Warnf("DoUserEdit: ignored the built-in fields %v sent in new", dropped)
	}

	p1 := utils.JSON{}
	membershipNumber, ok := newKeyValues["membership_number"].(string)
	if ok {
		p1["membership_number"] = membershipNumber
		delete(newKeyValues, "membership_number")
	}

	for k, v := range newKeyValues {
		if v == nil {
			delete(newKeyValues, k)
		}
	}

	// Convert empty identity_number to NULL to avoid UNIQUE constraint violation
	if identityNumber, ok := newKeyValues["identity_number"].(string); ok && identityNumber == "" {
		newKeyValues["identity_number"] = nil
	}

	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) (err2 error) {
		if endsActiveStatus(newKeyValues) {
			if err2 = um.refuseUserLoss(aepr, dtx, "suspending a user by an edit", userId); err2 != nil {
				return err2
			}
		}
		if len(newKeyValues) > 0 {
			_, err2 = um.User.TxUpdateSimple(dtx, newKeyValues, utils.JSON{
				t.FieldNameForRowId: userId,
			})
			if err2 != nil {
				return err2
			}
			_, user, err2 := um.User.TxShouldGetById(dtx, userId)
			if err2 != nil {
				return err2
			}
			_, ok := newKeyValues["loginid_sync_to"]
			if ok {
				loginIdSyncTo, err := utils.GetStringFromKV(newKeyValues, "loginid_sync_to")
				if err != nil {
					return err
				}
				loginidSyncToAsEnum := DXMUserLoginIdSyncTo(loginIdSyncTo)
				var syncedLoginId string
				shouldSyncLoginId := false
				switch loginidSyncToAsEnum {
				case DXMUserLoginIdSyncToNone:
					break
				case DXMUserLoginIdSyncToEmail:
					email, err2 := utils.GetStringFromKV(user, "email")
					if err2 != nil {
						return err2
					}
					syncedLoginId = email
					shouldSyncLoginId = true
				case DXMUserLoginIdSyncToPhoneNumber:
					phonenumber, err2 := utils.GetStringFromKV(user, "phonenumber")
					if err2 != nil {
						return err2
					}
					syncedLoginId = phonenumber
					shouldSyncLoginId = true
				case DXMUserLoginIdSyncToLdapLoginId:
					ldapLoginId, err2 := utils.GetStringFromKV(user, "ldap_loginid")
					if err2 != nil {
						return err2
					}
					if ldapLoginId == "" {
						return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "EMPTY_LDAP_LOGINID_FOR_SYNC", "EMPTY_LDAP_LOGINID_FOR_SYNC:ldap_loginid must not be empty when loginid_sync_to is LDAP_LOGINID")
					}
					syncedLoginId = ldapLoginId
					shouldSyncLoginId = true
				default:
					return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "INVALID_LOGINID_SYNC_TO", "INVALID_LOGINID_SYNC_TO:%s", loginIdSyncTo)
				}
				if shouldSyncLoginId {
					_, err2 = um.User.TxUpdateSimple(dtx, utils.JSON{
						"loginid": syncedLoginId,
					}, utils.JSON{
						t.FieldNameForRowId: userId,
					})
					if err2 != nil {
						return err2
					}
				}
			}
		}
		if len(p1) > 0 {
			_, err2 = um.UserOrganizationMembership.TxUpdateSimple(dtx, p1, utils.JSON{
				"user_id": userId,
			})
			if err2 != nil {
				return err2
			}
		}
		// The edit can suspend the user
		if err2 = um.RaiseUserPrivilegeVersion(dtx.Ctx, userId); err2 != nil {
			return accessRemovalRefused(err2)
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}

	// Live sessions pick up the edited user (status, loginid, ...) on their next request
	if err = um.RaiseUserPrivilegeVersion(aepr.Context, userId); err != nil {
		return 0, nil, accessRemovalNotEnded(err, reloadByEdit)
	}

	_, userRow, err := t.ShouldGetById(aepr.Context, &aepr.Log, userId)
	if err != nil {
		return 0, nil, err
	}

	return userId, userRow["uid"], nil
}

func (um *DxmUserManagement) UserEdit(aepr *api.DXAPIEndPointRequest) (err error) {
	t := um.User
	_, id, err := aepr.GetParameterValueAsInt64(t.FieldNameForRowId)
	if err != nil {
		return err
	}

	userId, userUid, err := um.DoUserEdit(aepr, id)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{"data": utils.JSON{
		"id":  userId,
		"uid": userUid,
	}})

	return nil

}

func (um *DxmUserManagement) DoUserDelete(aepr *api.DXAPIEndPointRequest, userId int64) (id int64, userUid any, err error) {
	var uid any
	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) (err2 error) {
		_, user, err2 := um.User.TxSelectOne(tx, nil, utils.JSON{
			"id": userId,
		}, nil, nil, nil)
		if err2 != nil {
			return err2
		}
		if user == nil {
			return base.NewNotFoundError("USER_NOT_FOUND", "user", map[string]any{"id": userId})
		}
		userIsDeleted, err2 := rowbool.Read(user, "is_deleted")
		if err2 != nil {
			return errors.Wrap(err2, "USER_IS_DELETED_NOT_FOUND")
		}
		if userIsDeleted {
			return errors.New("USER_IS_DELETED")
		}
		uid = user["uid"]

		if err2 = um.refuseUserLoss(aepr, tx, "deleting a user", userId); err2 != nil {
			return err2
		}

		// Guard: check if user can be deleted (e.g. no ongoing sub_tasks)
		if um.OnUserBeforeDelete != nil {
			err2 = um.OnUserBeforeDelete(aepr, tx, userId)
			if err2 != nil {
				return err2
			}
		}

		_, err2 = um.User.TxUpdateSimple(tx, utils.JSON{
			"is_deleted": true,
			"status":     UserStatusDeleted,
		}, utils.JSON{
			"id":         userId,
			"is_deleted": false,
		})
		if err2 != nil {
			return err2
		}

		// Notify callback for cascade cleanup (the consumer's FK children + user_role_membership)
		if um.OnUserAfterDelete != nil {
			err2 = um.OnUserAfterDelete(aepr, tx, userId)
			if err2 != nil {
				return err2
			}
		}

		if err2 = um.RaiseUserPrivilegeVersion(tx.Ctx, userId); err2 != nil {
			return accessRemovalRefused(err2)
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}

	// Live sessions of the deleted user end on their next request
	if err = um.RaiseUserPrivilegeVersion(aepr.Context, userId); err != nil {
		return 0, nil, accessRemovalNotEnded(err, reloadByDelete)
	}

	return userId, uid, nil
}

func (um *DxmUserManagement) UserDelete(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userId, err := aepr.GetParameterValueAsInt64("id")
	if err != nil {
		return err
	}

	id, uid, err := um.DoUserDelete(aepr, userId)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{"data": utils.JSON{
		"id":  id,
		"uid": uid,
	}})
	return nil
}

func (um *DxmUserManagement) UserEditByUid(aepr *api.DXAPIEndPointRequest) (err error) {
	t := um.User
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

	_, userUid, err := um.DoUserEdit(aepr, id)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{"data": utils.JSON{
		"uid": userUid,
	}})

	return nil
}

func (um *DxmUserManagement) UserDeleteByUid(aepr *api.DXAPIEndPointRequest) (err error) {
	_, uid, err := aepr.GetParameterValueAsString("uid")
	if err != nil {
		return err
	}
	_, row, err := um.User.ShouldGetByUid(aepr.Context, &aepr.Log, uid)
	if err != nil {
		return err
	}
	userId, err := utils.GetInt64FromKV(row, um.User.FieldNameForRowId)
	if err != nil {
		return err
	}

	_, userUid, err := um.DoUserDelete(aepr, userId)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{"data": utils.JSON{
		"uid": userUid,
	}})
	return nil
}

func (um *DxmUserManagement) UserSuspend(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userId, err := aepr.GetParameterValueAsInt64("id")
	if err != nil {
		return err
	}

	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) (err2 error) {
		_, user, err2 := um.User.TxSelectOne(tx, nil, utils.JSON{
			"id": userId,
		}, nil, nil, nil)
		if err2 != nil {
			return err2
		}
		if user == nil {
			return base.NewNotFoundError("USER_NOT_FOUND", "user", map[string]any{"id": userId})
		}
		userIsDeleted, err2 := rowbool.Read(user, "is_deleted")
		if err2 != nil {
			return errors.Wrap(err2, "USER_IS_DELETED_NOT_FOUND")
		}
		if userIsDeleted {
			return errors.New("USER_IS_DELETED")
		}
		if err2 = um.refuseUserLoss(aepr, tx, "suspending a user", userId); err2 != nil {
			return err2
		}
		_, err2 = um.User.TxUpdateSimple(tx, utils.JSON{
			"status": UserStatusSuspended,
		}, utils.JSON{
			"id":         userId,
			"is_deleted": false,
		})

		if err2 != nil {
			return err2
		}
		if err2 = um.RaiseUserPrivilegeVersion(tx.Ctx, userId); err2 != nil {
			return accessRemovalRefused(err2)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// Live sessions pick up the new status on their next request
	if err = um.RaiseUserPrivilegeVersion(aepr.Context, userId); err != nil {
		return accessRemovalNotEnded(err, reloadByEdit)
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, nil)
	return nil
}

func (um *DxmUserManagement) UserActivate(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userId, err := aepr.GetParameterValueAsInt64("id")
	if err != nil {
		return err
	}

	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) (err2 error) {
		_, user, err2 := um.User.TxSelectOne(tx, nil, utils.JSON{
			"id": userId,
		}, nil, nil, nil)
		if err2 != nil {
			return err2
		}
		if user == nil {
			return base.NewNotFoundError("USER_NOT_FOUND", "user", map[string]any{"id": userId})
		}
		userIsDeleted, err2 := rowbool.Read(user, "is_deleted")
		if err2 != nil {
			return errors.Wrap(err2, "USER_IS_DELETED_NOT_FOUND")
		}
		if userIsDeleted {
			return errors.New("USER_IS_DELETED")
		}
		_, err2 = um.User.TxUpdateSimple(tx, utils.JSON{
			"status": UserStatusActive,
		}, utils.JSON{
			"id":         userId,
			"is_deleted": false,
		})

		if err2 != nil {
			return err2
		}
		return nil
	})
	if err != nil {
		return err
	}

	// Live sessions pick up the new status on their next request
	um.IncrementUserPrivilegeVersion(aepr.Context, userId)

	aepr.WriteResponseAsJSON(http.StatusOK, nil, nil)
	return nil
}

func (um *DxmUserManagement) UserUndelete(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userId, err := aepr.GetParameterValueAsInt64("id")
	if err != nil {
		return err
	}

	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) (err2 error) {
		_, user, err2 := um.User.DXRawTable.TxGetById(tx, userId) // the lookups of a DXTable leave out a deleted row
		if err2 != nil {
			return err2
		}
		if user == nil {
			return base.NewNotFoundError("USER_NOT_FOUND", "user", map[string]any{"id": userId})
		}
		userIsDeleted, err2 := rowbool.Read(user, "is_deleted")
		if err2 != nil {
			return errors.Wrap(err2, "USER_IS_DELETED_NOT_FOUND")
		}
		if !userIsDeleted {
			return errors.New("USER_IS_NOT_DELETED")
		}
		if err2 = um.refuseRestoreUser(aepr, tx, userId); err2 != nil {
			return err2
		}

		_, err2 = um.User.TxUpdateSimple(tx, utils.JSON{
			"status":     UserStatusActive,
			"is_deleted": false,
		}, utils.JSON{
			"id":         userId,
			"is_deleted": true,
		})

		if err2 != nil {
			return err2
		}
		return nil
	})
	if err != nil {
		return err
	}

	// Live sessions pick up the new status on their next request
	um.IncrementUserPrivilegeVersion(aepr.Context, userId)

	aepr.WriteResponseAsJSON(http.StatusOK, nil, nil)
	return nil
}

// TxUserPasswordCreate stores a new password of the user. The live sessions of module/self that were made with an earlier
// password end when RaiseUserPrivilegeVersion runs after it: the handlers of this module do that, and a service that
// calls this function for an existing user does it too, before the commit and after it.
func (um *DxmUserManagement) TxUserPasswordCreate(tx *databases.DXDatabaseTx, userId int64, password string) (err error) {
	hashedPasswordAsHexString, err := um.passwordHashCreate(password)
	if err != nil {
		return err
	}
	_, err = um.UserPassword.TxInsertAutoReturningId(tx, utils.JSON{
		"user_id": userId,
		"value":   hashedPasswordAsHexString,
	})
	if err != nil {
		return err
	}
	return nil
}

// UserPasswordId is the id of the row with the password of the user, or 0 for a user without one. A new password has a
// higher id. A password whose hash is made again with another method keeps its id.
func (um *DxmUserManagement) UserPasswordId(ctx context.Context, l *dxlibLog.DXLog, userId int64) (id int64, err error) {
	if um.UserPassword == nil {
		return 0, nil
	}
	if err = um.UserPassword.EnsureDatabase(); err != nil {
		return 0, err
	}
	// In a transaction, because a select of this table without one asks for the key of the passwords. A service without
	// passwords has no key, and the id needs none.
	err = um.UserPassword.Database.Tx(ctx, l, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) (err error) {
		id, err = um.TxUserPasswordId(tx, userId)
		return err
	})
	return id, err
}

// TxUserPasswordId is UserPasswordId in a transaction. After TxUserPasswordCreate it is the id of the new password.
func (um *DxmUserManagement) TxUserPasswordId(tx *databases.DXDatabaseTx, userId int64) (int64, error) {
	_, row, err := um.UserPassword.TxSelectOne(tx, []string{"id"}, utils.JSON{"user_id": userId}, nil, db.DXDatabaseTableFieldsOrderBy{"id": "DESC"}, nil)
	if err != nil || row == nil {
		return 0, err
	}
	return utils.GetInt64FromKV(row, "id")
}

func hashBlock(saltValue []byte, saltMethod byte, data []byte) ([]byte, error) {
	var hashPasswordBlock []byte
	switch saltMethod {
	case 1:
		hashPasswordBlock = security.HashSHA512(data)
	case 2:
		var err error
		hashPasswordBlock, err = security.HashBcrypt(data)
		if err != nil {
			return hashPasswordBlock, err
		}
	case 3:
		hashPasswordBlock = security.HashArgon2id(data, saltValue)
	default:
		return hashPasswordBlock, errors.New(fmt.Sprintf("Unknown salt method %d", saltMethod))
	}
	return hashPasswordBlock, nil
}

func (um *DxmUserManagement) passwordHashCreate(password string) (hashedString string, err error) {
	saltBytes := rand.RandomData(16)
	passwordAsBytes := []byte(password)

	lvSalt, err := lv.NewLV(saltBytes)
	if err != nil {
		return "", err
	}

	saltMethod := um.CurrentPasswordHashMethod
	saltMethodAsByte := []byte{saltMethod}

	lvSaltMethod, err := lv.NewLV(saltMethodAsByte)
	if err != nil {
		return "", err
	}

	hashPasswordBlock, err := hashBlock(lvSalt.Value, lvSaltMethod.Value[0], passwordAsBytes)
	if err != nil {
		return "", err
	}

	lvHashedPasswordBlock, err := lv.NewLV(hashPasswordBlock)
	if err != nil {
		return "", err
	}

	lvHashedPassword, err := lv.CombineLV(lvSalt, lvSaltMethod, lvHashedPasswordBlock)
	if err != nil {
		return "", err
	}

	lvHashedPasswordAsBytes, err := lvHashedPassword.MarshalBinary()
	if err != nil {
		return "", err
	}

	hashPasswordBlockAsHexString := hex.EncodeToString(lvHashedPasswordAsBytes)
	return hashPasswordBlockAsHexString, nil
}

func (um *DxmUserManagement) passwordHashVerify(tryPassword string, hashedPasswordAsHexString string) (verificationResult bool, err error) {
	hashedPasswordAsBytes, err := hex.DecodeString(hashedPasswordAsHexString)
	if err != nil {
		return false, err
	}

	lvHashedPassword := lv.LV{}
	err = lvHashedPassword.UnmarshalBinary(hashedPasswordAsBytes)
	if err != nil {
		return false, err
	}

	lvSeparateElements, err := lvHashedPassword.Expand()
	if err != nil {
		return false, err
	}

	if lvSeparateElements == nil {
		return false, errors.New("lvSeparateElements.IS_NIL")
	}

	if len(lvSeparateElements) < 3 {
		return false, errors.New("lvSeparateElements.IS_NOT_3")
	}

	lvSalt := lvSeparateElements[0]
	lvSaltMethod := lvSeparateElements[1]
	if len(lvSaltMethod.Value) != 1 {
		return false, errors.Errorf("passwordHashVerify:INVALID_HASH_METHOD_ELEMENT_LENGTH_%d", len(lvSaltMethod.Value))
	}
	saltMethod := lvSaltMethod.Value[0]
	lvHashedUserPasswordBlock := lvSeparateElements[2]

	tryPasswordAsBytes := []byte(tryPassword)

	switch saltMethod {
	case 1:
		tryHashPasswordBlock, err := hashBlock(lvSalt.Value, saltMethod, tryPasswordAsBytes)
		if err != nil {
			return false, err
		}
		verificationResult = bytes.Equal(tryHashPasswordBlock, lvHashedUserPasswordBlock.Value)
	case 2:
		err = security.HashBcryptVerify(lvHashedUserPasswordBlock.Value, tryPasswordAsBytes)
		verificationResult = err == nil
		err = nil
	case 3:
		verificationResult = security.HashArgon2idVerify(tryPasswordAsBytes, lvSalt.Value, lvHashedUserPasswordBlock.Value)
	default:
		return false, errors.New(fmt.Sprintf("Unknown salt method %d", saltMethod))
	}

	return verificationResult, nil
}

func (um *DxmUserManagement) extractSaltMethodFromHash(hexHash string) (byte, error) {
	hashedBytes, err := hex.DecodeString(hexHash)
	if err != nil {
		return 0, err
	}
	lvHashed := lv.LV{}
	err = lvHashed.UnmarshalBinary(hashedBytes)
	if err != nil {
		return 0, err
	}
	elements, err := lvHashed.Expand()
	if err != nil {
		return 0, err
	}
	if len(elements) < 3 {
		return 0, errors.New("extractSaltMethodFromHash:INVALID_HASH_FORMAT")
	}
	if len(elements[1].Value) != 1 {
		return 0, errors.Errorf("extractSaltMethodFromHash:INVALID_HASH_METHOD_ELEMENT_LENGTH_%d", len(elements[1].Value))
	}
	return elements[1].Value[0], nil
}

// ErrUserPasswordNotFound is the error of UserPasswordVerify and TxUserPasswordVerify for a user who has no password.
var ErrUserPasswordNotFound = errors.New("userPasswordVerify:USER_PASSWORD_NOT_FOUND")

func (um *DxmUserManagement) UserPasswordVerify(ctx context.Context, l *dxlibLog.DXLog, userId int64, tryPassword string) (verificationResult bool, err error) {
	_, userPasswordRow, err := um.UserPassword.SelectOneAuto(ctx, l, []string{"id", "user_id", "value"}, utils.JSON{
		"user_id": userId,
	}, nil, db.DXDatabaseTableFieldsOrderBy{"id": "DESC"})
	if err != nil {
		return false, err
	}
	if userPasswordRow == nil {
		return false, ErrUserPasswordNotFound
	}
	userPasswordRowId, err := utils.GetInt64FromKV(userPasswordRow, "id")
	if err != nil {
		return false, err
	}
	userPasswordValue, err := utils.GetStringFromKV(userPasswordRow, "value")
	if err != nil {
		return false, err
	}
	verificationResult, err = um.passwordHashVerify(tryPassword, userPasswordValue)
	if err != nil {
		return false, err
	}

	if verificationResult {
		storedMethod, extractErr := um.extractSaltMethodFromHash(userPasswordValue)
		if extractErr == nil && storedMethod != um.CurrentPasswordHashMethod {
			newHash, hashErr := um.passwordHashCreate(tryPassword)
			if hashErr == nil {
				// Only the row just verified: the user's earlier rows keep their own hashes, and a row a
				// concurrent change or reset inserted after the read is left alone.
				_, _, rehashErr := um.UserPassword.UpdateAuto(ctx, l, utils.JSON{"value": newHash},
					utils.JSON{"id": userPasswordRowId, "user_id": userId}, nil)
				if rehashErr != nil {
					l.Warnf("UserPasswordVerify: failed to rehash password for user_id=%d: %v", userId, rehashErr)
				}
			}
		}
	}

	return verificationResult, nil
}

func (um *DxmUserManagement) TxUserPasswordVerify(tx *databases.DXDatabaseTx, userId int64, tryPassword string) (verificationResult bool, err error) {
	_, userPasswordRow, err := um.UserPassword.TxSelectOneAuto(tx, []string{"id", "user_id", "value"}, utils.JSON{
		"user_id": userId,
	}, nil, db.DXDatabaseTableFieldsOrderBy{"id": "DESC"}, nil)
	if err != nil {
		return false, err
	}
	if userPasswordRow == nil {
		return false, ErrUserPasswordNotFound
	}
	userPasswordRowId, err := utils.GetInt64FromKV(userPasswordRow, "id")
	if err != nil {
		return false, err
	}
	userPasswordValue, err := utils.GetStringFromKV(userPasswordRow, "value")
	if err != nil {
		return false, err
	}
	verificationResult, err = um.passwordHashVerify(tryPassword, userPasswordValue)
	if err != nil {
		return false, err
	}

	if verificationResult {
		storedMethod, extractErr := um.extractSaltMethodFromHash(userPasswordValue)
		if extractErr == nil && storedMethod != um.CurrentPasswordHashMethod {
			newHash, hashErr := um.passwordHashCreate(tryPassword)
			if hashErr == nil {
				// Only the row just verified (see UserPasswordVerify)
				_, _, rehashErr := um.UserPassword.TxUpdateAuto(tx, utils.JSON{"value": newHash},
					utils.JSON{"id": userPasswordRowId, "user_id": userId}, nil)
				if rehashErr != nil {
					dxlibLog.Log.Warnf("TxUserPasswordVerify: failed to rehash password for user_id=%d: %v", userId, rehashErr)
				}
			}
		}
	}

	return verificationResult, nil
}

// preKeyClaim deletes the pre-key whose message was just opened and checked. Of two requests that read the pre-key at
// the same time, only the one whose delete removed it goes on. When the delete fails, the message is refused.
func (um *DxmUserManagement) preKeyClaim(ctx context.Context, preKeyIndex string) error {
	connection := um.PreKeyRedis.Connection
	if connection == nil {
		return errors.Errorf("REDIS_NOT_CONNECTED:%s", um.PreKeyRedis.NameId)
	}
	deleted, err := connection.Del(ctx, preKeyIndex).Result()
	if err != nil {
		return errors.Wrapf(err, "PREKEY_NOT_DELETED: Redis %s", um.PreKeyRedis.NameId)
	}
	if deleted != 1 {
		return base.NewNotFoundError("PREKEY_NOT_FOUND", "pre-key", map[string]any{"index": base.Fingerprint(preKeyIndex)})
	}
	return nil
}

// PreKeyUnpack opens an encrypted message with its pre-key. A pre-key opens one message: the first valid one deletes it
// from PreKeyRedis, and a second use, a copy of the message included, gets PREKEY_NOT_FOUND. A message that is not valid
// leaves the pre-key in place.
func (um *DxmUserManagement) PreKeyUnpack(ctx context.Context, preKeyIndex string, datablockAsString string) (lvPayloadElements []*lv.LV, sharedKey2AsBytes []byte, edB0PrivateKeyAsBytes []byte, err error) {
	if preKeyIndex == "" || datablockAsString == "" {
		return nil, nil, nil, errors.New("PARAMETER_IS_EMPTY")
	}

	preKeyData, err := um.PreKeyRedis.Get(ctx, preKeyIndex)
	if err != nil {
		return nil, nil, nil, err
	}
	if preKeyData == nil {
		return nil, nil, nil, base.NewNotFoundError("PREKEY_NOT_FOUND", "pre-key", map[string]any{"index": base.Fingerprint(preKeyIndex)})
	}

	sharedKey1AsHexString, err := utils.GetStringFromKV(preKeyData, "shared_key_1")
	if err != nil {
		return nil, nil, nil, err
	}
	sharedKey2AsHexString, err := utils.GetStringFromKV(preKeyData, "shared_key_2")
	if err != nil {
		return nil, nil, nil, err
	}
	edA0PublicKeyAsHexString, err := utils.GetStringFromKV(preKeyData, "a0_public_key")
	if err != nil {
		return nil, nil, nil, err
	}
	edB0PrivateKeyAsHexString, err := utils.GetStringFromKV(preKeyData, "b0_private_key")
	if err != nil {
		return nil, nil, nil, err
	}

	sharedKey1AsBytes, err := hex.DecodeString(sharedKey1AsHexString)
	if err != nil {
		return nil, nil, nil, err
	}
	sharedKey2AsBytes, err = hex.DecodeString(sharedKey2AsHexString)
	if err != nil {
		return nil, nil, nil, err
	}
	edA0PublicKeyAsBytes, err := hex.DecodeString(edA0PublicKeyAsHexString)
	if err != nil {
		return nil, nil, nil, err
	}

	edB0PrivateKeyAsBytes, err = hex.DecodeString(edB0PrivateKeyAsHexString)
	if err != nil {
		return nil, nil, nil, err
	}

	lvPayloadElements, err = datablock.UnpackLVPayload(preKeyIndex, edA0PublicKeyAsBytes, sharedKey1AsBytes, datablockAsString)
	if err != nil {
		return nil, nil, nil, err
	}

	if err = um.preKeyClaim(ctx, preKeyIndex); err != nil {
		return nil, nil, nil, err
	}

	return lvPayloadElements, sharedKey2AsBytes, edB0PrivateKeyAsBytes, nil
}

// PreKeyUnpackCaptcha is PreKeyUnpack for a pre-key with a captcha, and also gives the captcha for the caller to check. A
// wrong captcha in a valid message uses up the pre-key, so each try needs a new captcha.
func (um *DxmUserManagement) PreKeyUnpackCaptcha(ctx context.Context, preKeyIndex string, datablockAsString string) (
	lvPayloadElements []*lv.LV, sharedKey2AsBytes []byte, edB0PrivateKeyAsBytes []byte, captchaId string, captchaText string, err error,
) {
	if preKeyIndex == "" || datablockAsString == "" {
		return nil, nil, nil, "", "", errors.New("PARAMETER_IS_EMPTY")
	}

	preKeyData, err := um.PreKeyRedis.Get(ctx, preKeyIndex)
	if err != nil {
		return nil, nil, nil, "", "", err
	}
	if preKeyData == nil {
		return nil, nil, nil, "", "", base.NewNotFoundError("PREKEY_NOT_FOUND", "pre-key", map[string]any{"index": base.Fingerprint(preKeyIndex)})
	}

	sharedKey1AsHexString, err := utils.GetStringFromKV(preKeyData, "shared_key_1")
	if err != nil {
		return nil, nil, nil, "", "", err
	}
	sharedKey2AsHexString, err := utils.GetStringFromKV(preKeyData, "shared_key_2")
	if err != nil {
		return nil, nil, nil, "", "", err
	}
	edA0PublicKeyAsHexString, err := utils.GetStringFromKV(preKeyData, "a0_public_key")
	if err != nil {
		return nil, nil, nil, "", "", err
	}
	edB0PrivateKeyAsHexString, err := utils.GetStringFromKV(preKeyData, "b0_private_key")
	if err != nil {
		return nil, nil, nil, "", "", err
	}
	captchaId, err = utils.GetStringFromKV(preKeyData, "captcha_id")
	if err != nil {
		return nil, nil, nil, "", "", err
	}
	captchaText, err = utils.GetStringFromKV(preKeyData, "captcha_text")
	if err != nil {
		return nil, nil, nil, "", "", err
	}

	sharedKey1AsBytes, err := hex.DecodeString(sharedKey1AsHexString)
	if err != nil {
		return nil, nil, nil, "", "", err
	}
	sharedKey2AsBytes, err = hex.DecodeString(sharedKey2AsHexString)
	if err != nil {
		return nil, nil, nil, "", "", err
	}
	edA0PublicKeyAsBytes, err := hex.DecodeString(edA0PublicKeyAsHexString)
	if err != nil {
		return nil, nil, nil, "", "", err
	}

	edB0PrivateKeyAsBytes, err = hex.DecodeString(edB0PrivateKeyAsHexString)
	if err != nil {
		return nil, nil, nil, "", "", err
	}

	lvPayloadElements, err = datablock.UnpackLVPayload(preKeyIndex, edA0PublicKeyAsBytes, sharedKey1AsBytes, datablockAsString)
	if err != nil {
		return nil, nil, nil, "", "", err
	}

	if err = um.preKeyClaim(ctx, preKeyIndex); err != nil {
		return nil, nil, nil, "", "", err
	}

	return lvPayloadElements, sharedKey2AsBytes, edB0PrivateKeyAsBytes, captchaId, captchaText, nil
}

func generateRandomString(n int) string {
	return rand.RandomString(n)
}

// UserResetPassword gives a user a random password, which OnUserResetPassword sends to the user, and ends all sessions of
// module/self of the user. A session of module/session goes on: RevokeAll of its Store ends it.
func (um *DxmUserManagement) UserResetPassword(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userId, err := aepr.GetParameterValueAsInt64("user_id")
	if err != nil {
		return err
	}

	userPasswordNew := generateRandomString(10)

	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) (err error) {
		// Lock user row with FOR UPDATE to prevent concurrent modifications
		_, user, err := um.User.TxShouldSelectOne(tx, nil, utils.JSON{"id": userId}, nil, nil, "FOR UPDATE")
		if err != nil {
			return err
		}

		err = um.TxUserPasswordCreate(tx, userId, userPasswordNew)
		if err != nil {
			return err
		}
		aepr.Log.Infof("User password changed")

		_, err = um.User.TxUpdateSimple(tx, utils.JSON{
			"must_change_password": true,
		}, utils.JSON{
			"id": userId,
		})
		if err != nil {
			return err
		}

		// Before the hook, which can send the password: a change that is not saved must not be sent
		if err = um.RaiseUserPrivilegeVersion(tx.Ctx, userId); err != nil {
			return accessRemovalRefused(err)
		}

		if um.OnUserResetPassword != nil {
			err = um.OnUserResetPassword(aepr, tx, user, userPasswordNew)
			if err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	// A session that was reloaded between the raise above and the commit saw the old password
	if err = um.RaiseUserPrivilegeVersion(aepr.Context, userId); err != nil {
		return accessRemovalNotEnded(err, reloadByReset)
	}
	return nil
}
