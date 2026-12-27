package user_management

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/errors"
	dxlibLog "github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/tealeg/xlsx"
)

func (um *DxmUserManagement) OrganizationCreateBulk(aepr *api.DXAPIEndPointRequest) (err error) {
	// Get the request body stream
	bs := aepr.Request.Body
	if bs == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity,
			"FAILED_TO_GET_BODY_STREAM",
			"FAILED_TO_GET_BODY_STREAM:OPERATION=%s", "OrganizationCreateBulk")
	}
	defer bs.Close()

	// Read the entire request body into a buffer
	var buf bytes.Buffer
	_, err = io.Copy(&buf, bs)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity,
			"FAILED_TO_READ_REQUEST_BODY",
			"FAILED_TO_READ_REQUEST_BODY:OPERATION=%s,ERROR=%v", "OrganizationCreateBulk", err.Error())
	}

	// Determine the file type and parse accordingly
	contentType := utils.GetStringFromMapStringStringDefault(aepr.EffectiveRequestHeader, "Content-Type", "")
	if strings.Contains(contentType, "csv") {
		err = um.parseAndCreateOrganizationsFromCSV(&buf, aepr)
	} else if strings.Contains(contentType, "excel") || strings.Contains(contentType, "spreadsheetml") {
		err = um.parseAndCreateOrganizationsFromXLSX(&buf, aepr)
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

func (um *DxmUserManagement) parseAndCreateOrganizationsFromCSV(buf *bytes.Buffer, aepr *api.DXAPIEndPointRequest) error {
	// Create a new reader with comma as a delimiter
	reader := csv.NewReader(buf)
	reader.Comma = ';'          // Set comma as a delimiter
	reader.LazyQuotes = true    // Handle quotes more flexibly
	reader.FieldsPerRecord = -1 // Allow variable number of fields

	// Read header row
	headers, err := reader.Read()
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity,
			"FAILED_TO_READ_CSV_HEADERS: %s", err.Error())
	}

	// Clean headers - trim spaces and empty fields
	cleanHeaders := make([]string, 0)
	for _, h := range headers {
		h = strings.TrimSpace(h)
		if h != "" {
			cleanHeaders = append(cleanHeaders, h)
		}
	}

	// Read every row first: their parents are checked before any is created.
	var rows []bulkOrganizationRow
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

		// Create organization data map
		organizationData := make(map[string]interface{})
		for i, value := range record {
			if i >= len(cleanHeaders) {
				break
			}
			// Clean and validate the value
			value = strings.TrimSpace(value)
			if value != "" {
				organizationData[cleanHeaders[i]] = value
			}
		}

		// Skip empty rows
		if len(organizationData) == 0 {
			continue
		}

		rows = append(rows, bulkOrganizationRow{label: fmt.Sprintf("LINE_%d", lineNum), data: organizationData})
	}

	return um.createBulkOrganizations(aepr, rows)
}

func (um *DxmUserManagement) parseAndCreateOrganizationsFromXLSX(buf *bytes.Buffer, aepr *api.DXAPIEndPointRequest) error {
	xlFile, err := xlsx.OpenBinary(buf.Bytes())
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "FAILED_TO_PARSE_XLSX: %s", err.Error())
	}

	// Read every row of every sheet first: their parents are checked before any is created.
	var rows []bulkOrganizationRow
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
			organizationData := make(map[string]interface{}, len(headers))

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
					continue // Skip empty values instead of adding them to organizationData
				}

				// Try to convert numeric values for specific columns
				if um.isNumericOrganizationColumn(headers[i]) {
					if numVal, err := cell.Float(); err == nil {
						organizationData[headers[i]] = numVal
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
					organizationData[headers[i]] = value
				}
			}

			if len(organizationData) == 0 {
				continue
			}

			rows = append(rows, bulkOrganizationRow{label: fmt.Sprintf("AT_ROW_%d", rowIdx+2), data: organizationData})
		}
	}

	return um.createBulkOrganizations(aepr, rows)
}

// bulkOrganizationRow is one organization of a bulk upload; label names its place in the file in errors
// (LINE_n for CSV, AT_ROW_n for XLSX).
type bulkOrganizationRow struct {
	label string
	data  map[string]interface{}
}

// bulkParentId reads a bulk row's parent_id, a string in CSV and a float64 in XLSX; nil when the row has none.
func bulkParentId(v any) (*int64, bool) {
	if v == nil {
		return nil, true
	}
	if s, ok := v.(string); ok {
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return nil, false
		}
		return &n, true
	}
	n, ok := int64FromJSONNumber(v)
	if !ok {
		return nil, false
	}
	return &n, true
}

// createBulkOrganizations checks the parent of every row against the caller's scope
// (organizationNewParentAllowedOr4xx), then creates the rows in order. A row refused stops the upload before
// anything is created; a row the database refuses stops it after the rows before it were created.
func (um *DxmUserManagement) createBulkOrganizations(aepr *api.DXAPIEndPointRequest, rows []bulkOrganizationRow) error {
	for _, row := range rows {
		parentId, ok := bulkParentId(row.data["parent_id"])
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "",
				"INVALID_PARENT_ID_%s: %v", row.label, row.data["parent_id"])
		}
		if err := um.organizationNewParentAllowedOr4xx(aepr, parentId); err != nil {
			return errors.Wrapf(err, "ORGANIZATION_PARENT_REFUSED_%s", row.label)
		}
		if parentId != nil {
			row.data["parent_id"] = *parentId
		}
	}
	for _, row := range rows {
		if _, err := um.doOrganizationCreate(aepr.Context, &aepr.Log, row.data); err != nil {
			// Check for specific PostgreSQL errors
			if strings.Contains(err.Error(), "invalid input syntax for type double precision") {
				return aepr.WriteResponseAndNewErrorf(
					http.StatusUnprocessableEntity, "",
					"INVALID_NUMERIC_VALUE_%s: Please ensure all numeric fields contain valid numbers",
					row.label,
				)
			}
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "",
				"FAILED_TO_CREATE_ORGANIZATION_%s: %s", row.label, err.Error())
		}
	}
	return nil
}

// Helper function to identify numeric columns for organizations
func (um *DxmUserManagement) isNumericOrganizationColumn(header string) bool {
	// Add your numeric column names here for organizations
	numericColumns := map[string]bool{
		"parent_id": true,
		// Add other numeric column names as needed
	}

	header = strings.ToLower(header)
	return numericColumns[header]
}

// Helper function to create organization with proper validation
func (um *DxmUserManagement) doOrganizationCreate(ctx context.Context, log *dxlibLog.DXLog, organizationData map[string]interface{}) (int64, error) {
	// Validate required fields
	code, ok := organizationData["code"].(string)
	if !ok || code == "" {
		return 0, errors.Errorf("organization code is required")
	}

	name, ok := organizationData["name"].(string)
	if !ok || name == "" {
		return 0, errors.Errorf("organization name is required")
	}

	orgType, ok := organizationData["type"].(string)
	if !ok || orgType == "" {
		return 0, errors.Errorf("organization type is required")
	}

	// Build organization object
	o := utils.JSON{
		"code": code,
		"name": name,
		"type": orgType,
	}

	// Handle optional fields
	if parentId, ok := organizationData["parent_id"]; ok && parentId != nil {
		o["parent_id"] = parentId
	}

	if address, ok := organizationData["address"].(string); ok && address != "" {
		o["address"] = address
	}

	if npwp, ok := organizationData["npwp"].(string); ok && npwp != "" {
		o["npwp"] = npwp
	}

	if email, ok := organizationData["email"].(string); ok && email != "" {
		o["email"] = email
	}

	if phonenumber, ok := organizationData["phonenumber"].(string); ok && phonenumber != "" {
		o["phonenumber"] = phonenumber
	}

	if attribute1, ok := organizationData["attribute1"].(string); ok && attribute1 != "" {
		o["attribute1"] = attribute1
	}

	if authSource1, ok := organizationData["auth_source1"].(string); ok && authSource1 != "" {
		o["auth_source1"] = authSource1
	}

	if attribute2, ok := organizationData["attribute2"].(string); ok && attribute2 != "" {
		o["attribute2"] = attribute2
	}

	if authSource2, ok := organizationData["auth_source2"].(string); ok && authSource2 != "" {
		o["auth_source2"] = authSource2
	}

	if utag, ok := organizationData["utag"].(string); ok && utag != "" {
		o["utag"] = utag
	}

	// Create the organization using the existing method - create a dummy aepr for this
	id, err := um.Organization.InsertReturningId(ctx, log, o)
	return id, err
}

func (um *DxmUserManagement) OrganizationSearchPaging(aepr *api.DXAPIEndPointRequest) (err error) {
	t := um.Organization

	userOrganizationId, ok := aepr.LocalData["organization_id"].(int64)
	if !ok {
		return errors.New("USER_HAS_NO_ORGANIZATION_ID_OR_NOT_INT64")
	}

	qb := t.NewTableSelectQueryBuilder()
	// Organization scope: if not root org, only show own org and children
	if userOrganizationId != rootOrganizationId {
		qb.OrEq("id", userOrganizationId, "parent_id", userOrganizationId)
	}

	return t.DoRequestSearchPagingList(aepr, qb, func(aepr *api.DXAPIEndPointRequest, list []utils.JSON) ([]utils.JSON, error) {
		for i, row := range list {
			organizationId, err := utils.GetInt64FromKV(row, "id")
			if err != nil {
				return list, err
			}
			_, organizationRoles, err := um.OrganizationRoles.Select(aepr.Context, &aepr.Log, nil, utils.JSON{
				"organization_id": organizationId,
			}, nil, nil, nil, nil)
			if err != nil {
				return list, err
			}
			list[i]["organization_roles"] = organizationRoles
		}
		return list, nil
	})
}

func (um *DxmUserManagement) OrganizationCreate(aepr *api.DXAPIEndPointRequest) (err error) {
	_, organizationCode, err := aepr.GetParameterValueAsString("code")
	if err != nil {
		return err
	}
	_, organizationName, err := aepr.GetParameterValueAsString("name")
	if err != nil {
		return err
	}
	_, organizationType, err := aepr.GetParameterValueAsString("type")
	if err != nil {
		return err
	}

	o := utils.JSON{
		"code": organizationCode,
		"name": organizationName,
		"type": organizationType,
	}

	_, parentId, err := aepr.AssignParameterNullableInt64(&o, "parent_id")
	if err != nil {
		return err
	}
	if err = um.organizationNewParentAllowedOr4xx(aepr, parentId); err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "address")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "npwp")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "email")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "phonenumber")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "attribute1")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "attribute2")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "auth_source1")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "auth_source2")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "utag")
	if err != nil {
		return err
	}

	_, err = um.Organization.DoCreate(aepr, o)
	return err
}
func (um *DxmUserManagement) OrganizationCreateByUid(aepr *api.DXAPIEndPointRequest) (err error) {

	_, parentUid, err := aepr.GetParameterValueAsString("parent_uid")
	if err != nil {
		return err
	}
	_, parentOrganization, err := um.Organization.GetByUidNotDeletedAuto(aepr.Context, &aepr.Log, parentUid)
	if err != nil {
		return err
	}
	if err = um.organizationParentInScopeOr404(aepr, parentOrganization, parentUid); err != nil {
		return err
	}
	parentOrganizationId, err := utils.GetInt64FromKV(parentOrganization, "id")
	if err != nil {
		return err
	}
	_, code, err := aepr.GetParameterValueAsString("code")
	if err != nil {
		return err
	}
	_, name, err := aepr.GetParameterValueAsString("name")
	if err != nil {
		return err
	}
	_, organizationType, err := aepr.GetParameterValueAsString("type")
	if err != nil {
		return err
	}

	o := utils.JSON{
		"parent_id": parentOrganizationId,
		"code":      code,
		"name":      name,
		"type":      organizationType,
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "address")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "npwp")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "email")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "phonenumber")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "attribute1")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "attribute2")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "auth_source1")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "auth_source2")
	if err != nil {
		return err
	}

	_, _, err = aepr.AssignParameterNullableString(&o, "utag")
	if err != nil {
		return err
	}

	_, err = um.Organization.DoCreate(aepr, o)
	return err
}

// rootOrganizationId is the organization whose members reach every organization. A member of any other
// organization reaches only that organization and its direct children: the rows OrganizationSearchPaging lists.
const rootOrganizationId int64 = 1

// callerOrganizationId is the organization of the session making the request, as the login middleware puts it in
// LocalData.
func callerOrganizationId(aepr *api.DXAPIEndPointRequest) (int64, error) {
	id, ok := aepr.LocalData["organization_id"].(int64)
	if !ok {
		return 0, errors.New("USER_HAS_NO_ORGANIZATION_ID_OR_NOT_INT64")
	}
	return id, nil
}

// organizationRowInScope says whether a caller of callerOrganizationId may read, edit or delete the organization
// row: the root organization reaches every row, any other organization itself and its direct children.
func organizationRowInScope(callerOrganizationId int64, row utils.JSON) bool {
	if callerOrganizationId == rootOrganizationId {
		return true
	}
	if id, err := utils.GetInt64FromKV(row, "id"); err == nil && id == callerOrganizationId {
		return true
	}
	if parentId, err := utils.GetInt64FromKV(row, "parent_id"); err == nil && parentId == callerOrganizationId {
		return true
	}
	return false
}

// organizationInScopeOr404 answers 404 RECORD_NOT_FOUND, the answer for a row that does not exist, when row is
// nil or outside the caller's scope, and returns that error; nil means the request may go on. An organization
// outside the scope is answered as absent so its id, uid or code cannot be probed.
func (um *DxmUserManagement) organizationInScopeOr404(aepr *api.DXAPIEndPointRequest, row utils.JSON, key any) error {
	callerId, err := callerOrganizationId(aepr)
	if err != nil {
		return err
	}
	if row == nil || !organizationRowInScope(callerId, row) {
		return aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "RECORD_NOT_FOUND:%v", key)
	}
	return nil
}

// organizationByIdInScopeOr404 reads the organization the request's id parameter names and checks it is in the
// caller's scope (organizationInScopeOr404). It returns the id and the row read.
func (um *DxmUserManagement) organizationByIdInScopeOr404(aepr *api.DXAPIEndPointRequest) (int64, utils.JSON, error) {
	_, id, err := aepr.GetParameterValueAsInt64(um.Organization.FieldNameForRowId)
	if err != nil {
		return 0, nil, err
	}
	_, row, err := um.Organization.GetByIdNotDeletedAuto(aepr.Context, &aepr.Log, id)
	if err != nil {
		return 0, nil, err
	}
	return id, row, um.organizationInScopeOr404(aepr, row, id)
}

// organizationSameParent says whether newParentId (nil for none) is the parent row already has: such a parent
// changes nothing, so a client that sends the row's own parent back is not checked against the scope (the
// parent of the caller's own organization is outside it).
func organizationSameParent(row utils.JSON, newParentId *int64) bool {
	if row["parent_id"] == nil {
		return newParentId == nil
	}
	current, err := utils.GetInt64FromKV(row, "parent_id")
	return err == nil && newParentId != nil && current == *newParentId
}

// organizationEditParentIdOr4xx checks a parent_id sent in the new object of an edit of row (organizationId): an
// unchanged parent passes; null is refused to a caller outside the root organization
// (organizationNoParentAllowedOr400; dxlib drops a null from new before the update, so it would change nothing,
// and the refusal says so instead); any other must pass organizationParentAllowedOr4xx (exists, in scope, no
// cycle). It returns the error it answered; nil means the edit may go on.
func (um *DxmUserManagement) organizationEditParentIdOr4xx(aepr *api.DXAPIEndPointRequest, organizationId int64, row utils.JSON, v any) error {
	if v == nil {
		if organizationSameParent(row, nil) {
			return nil
		}
		return um.organizationNoParentAllowedOr400(aepr)
	}
	parentId, ok := int64FromJSONNumber(v)
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "", "PARENT_ID_IS_NOT_AN_INTEGER:%v", v)
	}
	if organizationSameParent(row, &parentId) {
		return nil
	}
	_, parentRow, err := um.Organization.GetByIdNotDeletedAuto(aepr.Context, &aepr.Log, parentId)
	if err != nil {
		return err
	}
	return um.organizationParentAllowedOr4xx(aepr, organizationId, parentRow, parentId)
}

// organizationParentMakesCycle says whether making newParentId the parent of organizationId would put
// organizationId among its own ancestors: it walks up from newParentId through parent_id. A chain that loops
// without reaching organizationId is stored data already broken, and is an error naming the organization where
// the loop was found.
func (um *DxmUserManagement) organizationParentMakesCycle(ctx context.Context, l *dxlibLog.DXLog, organizationId, newParentId int64) (bool, error) {
	seen := map[int64]bool{}
	current := newParentId
	for {
		if current == organizationId {
			return true, nil
		}
		if seen[current] {
			return false, errors.Errorf("ORGANIZATION_PARENT_CHAIN_LOOPS_AT:%d", current)
		}
		seen[current] = true
		_, row, err := um.Organization.GetById(ctx, l, current, "id", "parent_id")
		if err != nil {
			return false, err
		}
		if row == nil || row["parent_id"] == nil {
			return false, nil
		}
		current, err = utils.GetInt64FromKV(row, "parent_id")
		if err != nil {
			return false, err
		}
	}
}

// organizationParentInScopeOr404 answers 404 PARENT_ORGANIZATION_NOT_FOUND, as for a parent that does not exist,
// when parentRow is nil (absent or deleted) or outside the caller's scope, and returns that error; nil means the
// organization may be placed under it.
func (um *DxmUserManagement) organizationParentInScopeOr404(aepr *api.DXAPIEndPointRequest, parentRow utils.JSON, key any) error {
	callerId, err := callerOrganizationId(aepr)
	if err != nil {
		return err
	}
	if parentRow == nil || !organizationRowInScope(callerId, parentRow) {
		return aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "PARENT_ORGANIZATION_NOT_FOUND", "Parent organization %v not found", key)
	}
	return nil
}

// organizationNoParentAllowedOr400 answers 400 PARENT_ID_REQUIRED to a caller outside the root organization: an
// organization without a parent sits beside the root, outside every scope but the root's. Nil means the caller
// may create or leave an organization without a parent.
func (um *DxmUserManagement) organizationNoParentAllowedOr400(aepr *api.DXAPIEndPointRequest) error {
	callerId, err := callerOrganizationId(aepr)
	if err != nil {
		return err
	}
	if callerId != rootOrganizationId {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "PARENT_ID_REQUIRED",
			"PARENT_ID_REQUIRED: only a member of the root organization may have an organization without a parent")
	}
	return nil
}

// organizationNewParentAllowedOr4xx checks the parent of an organization about to be created: none
// (organizationNoParentAllowedOr400), or an existing organization in the caller's scope
// (organizationParentInScopeOr404).
func (um *DxmUserManagement) organizationNewParentAllowedOr4xx(aepr *api.DXAPIEndPointRequest, parentId *int64) error {
	if parentId == nil {
		return um.organizationNoParentAllowedOr400(aepr)
	}
	_, parentRow, err := um.Organization.GetByIdNotDeletedAuto(aepr.Context, &aepr.Log, *parentId)
	if err != nil {
		return err
	}
	return um.organizationParentInScopeOr404(aepr, parentRow, *parentId)
}

// organizationParentAllowedOr4xx checks a new parent for organizationId: it must exist, not be deleted, be in the
// caller's scope (else 404 PARENT_ORGANIZATION_NOT_FOUND, as when absent) and not make a cycle (400
// CIRCULAR_REFERENCE). It returns the error it answered; nil means the parent may be set.
func (um *DxmUserManagement) organizationParentAllowedOr4xx(aepr *api.DXAPIEndPointRequest, organizationId int64, parentRow utils.JSON, key any) error {
	if err := um.organizationParentInScopeOr404(aepr, parentRow, key); err != nil {
		return err
	}
	parentId, err := utils.GetInt64FromKV(parentRow, "id")
	if err != nil {
		return err
	}
	cycle, err := um.organizationParentMakesCycle(aepr.Context, &aepr.Log, organizationId, parentId)
	if err != nil {
		return err
	}
	if cycle {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest,
			"CIRCULAR_REFERENCE", "Cannot set parent: would create circular reference")
	}
	return nil
}

// int64FromJSONNumber reads an id sent in a JSON body, which arrives as float64, json.Number or int64.
func int64FromJSONNumber(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		if n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	}
	return 0, false
}

func (um *DxmUserManagement) OrganizationRead(aepr *api.DXAPIEndPointRequest) (err error) {
	if _, _, err = um.organizationByIdInScopeOr404(aepr); err != nil {
		return err
	}
	return um.Organization.RequestRead(aepr)
}

func (um *DxmUserManagement) OrganizationReadByUid(aepr *api.DXAPIEndPointRequest) (err error) {
	_, uid, err := aepr.GetParameterValueAsString(um.Organization.FieldNameForRowUid)
	if err != nil {
		return err
	}
	_, row, err := um.Organization.GetByUidNotDeletedAuto(aepr.Context, &aepr.Log, uid)
	if err != nil {
		return err
	}
	if err = um.organizationInScopeOr404(aepr, row, uid); err != nil {
		return err
	}
	return um.Organization.RequestReadByUid(aepr)
}

func (um *DxmUserManagement) OrganizationReadByName(aepr *api.DXAPIEndPointRequest) (err error) {
	_, nameId, err := aepr.GetParameterValueAsString(um.Organization.FieldNameForRowNameId)
	if err != nil {
		return err
	}
	_, row, err := um.Organization.GetByNameIdNotDeletedAuto(aepr.Context, &aepr.Log, nameId)
	if err != nil {
		return err
	}
	if err = um.organizationInScopeOr404(aepr, row, nameId); err != nil {
		return err
	}
	return um.Organization.RequestReadByNameId(aepr)
}

func (um *DxmUserManagement) OrganizationEdit(aepr *api.DXAPIEndPointRequest) (err error) {
	id, row, err := um.organizationByIdInScopeOr404(aepr)
	if err != nil {
		return err
	}
	_, newData, err := aepr.GetParameterValueAsJSON("new")
	if err != nil {
		return err
	}
	if dropped := DropBuiltInRowFields(newData); len(dropped) > 0 {
		aepr.Log.Warnf("OrganizationEdit: ignored the built-in fields %v sent in new", dropped)
	}
	if v, ok := newData["parent_id"]; ok {
		if err = um.organizationEditParentIdOr4xx(aepr, id, row, v); err != nil {
			return err
		}
	}
	// The edit can suspend the organization
	if err = um.RaisePrivilegeVersionForOrganization(aepr.Context, &aepr.Log, id); err != nil {
		return accessRemovalRefused(err)
	}
	err = um.Organization.RequestEdit(aepr)
	if err != nil {
		return err
	}
	um.refreshOrganizationMemberSessions(aepr)
	return nil
}

func (um *DxmUserManagement) OrganizationDelete(aepr *api.DXAPIEndPointRequest) (err error) {
	id, _, err := um.organizationByIdInScopeOr404(aepr)
	if err != nil {
		return err
	}
	if err = um.RaisePrivilegeVersionForOrganization(aepr.Context, &aepr.Log, id); err != nil {
		return accessRemovalRefused(err)
	}
	err = um.Organization.RequestSoftDelete(aepr)
	if err != nil {
		return err
	}
	um.refreshOrganizationMemberSessions(aepr)
	return nil
}

// refreshOrganizationMemberSessions makes the live sessions of the organization
// in the request's id parameter reload it (status, deletion) on their next request.
// The answer of the change is written before it runs, so an error goes to the log only.
func (um *DxmUserManagement) refreshOrganizationMemberSessions(aepr *api.DXAPIEndPointRequest) {
	_, organizationId, err := aepr.GetParameterValueAsInt64(um.Organization.FieldNameForRowId)
	if err != nil {
		return
	}
	um.IncrementPrivilegeVersionForOrganization(aepr.Context, &aepr.Log, organizationId)
}

// OrganizationEditByUidHandler - Handles organization edit with UID-based parameters
// Converts parent_uid to parent_id before database update
func (um *DxmUserManagement) OrganizationEditByUidHandler(aepr *api.DXAPIEndPointRequest) error {
	isNewExist, newData, err := aepr.GetParameterValueAsJSON("new")
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "PARAMETER_NEW_REQUIRED", "Parameter new is required")
	}

	if !isNewExist || newData == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "PARAMETER_NEW_REQUIRED", "Parameter new is required")
	}

	// Prevent status and is_deleted bypass — use dedicated activate/suspend/delete APIs
	delete(newData, "status")
	if dropped := DropBuiltInRowFields(newData); len(dropped) > 0 {
		aepr.Log.Warnf("OrganizationEditByUidHandler: ignored the built-in fields %v sent in new", dropped)
	}

	// The organization edited must be in the caller's scope, answered as absent otherwise.
	_, uid, err := aepr.GetParameterValueAsString(um.Organization.FieldNameForRowUid)
	if err != nil {
		return err
	}
	_, row, err := um.Organization.GetByUidNotDeletedAuto(aepr.Context, &aepr.Log, uid)
	if err != nil {
		return err
	}
	if err = um.organizationInScopeOr404(aepr, row, uid); err != nil {
		return err
	}
	organizationId, err := utils.GetInt64FromKV(row, "id")
	if err != nil {
		return err
	}

	// Convert parent_uid to parent_id. A parent_id sent beside it is replaced; one sent alone gets the checks of
	// the edit by id.
	if parentUid, exists := newData["parent_uid"]; exists {
		delete(newData, "parent_id")
		uid, ok := parentUid.(string)
		if !ok || uid == "" {
			return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "PARENT_UID_REQUIRED", "parent_uid cannot be empty; only the root organization can have no parent")
		}

		// Get parent organization by UID and convert to ID. The row's own parent sent back passes as it is;
		// any other must exist, not be deleted, be in the caller's scope and not make the organization its own
		// ancestor.
		// The deleted filter is the table's own, in SQL, for every dialect. Only when that finds nothing is the
		// uid looked up with deleted rows, to let the row's own parent through when it was deleted since.
		_, parentOrg, err := um.Organization.GetByUidNotDeletedAuto(aepr.Context, &aepr.Log, uid)
		if err != nil {
			aepr.WriteResponseAndLogAsError(http.StatusInternalServerError, "FAILED_TO_GET_PARENT_ORGANIZATION", err)
			return err
		}
		sameParent := false
		lookedUp := parentOrg
		if lookedUp == nil {
			if _, lookedUp, err = um.Organization.GetByUid(aepr.Context, &aepr.Log, uid); err != nil {
				aepr.WriteResponseAndLogAsError(http.StatusInternalServerError, "FAILED_TO_GET_PARENT_ORGANIZATION", err)
				return err
			}
		}
		var parentId int64
		if lookedUp != nil {
			if parentId, err = utils.GetInt64FromKV(lookedUp, "id"); err != nil {
				aepr.WriteResponseAndLogAsError(http.StatusInternalServerError, "FAILED_TO_GET_PARENT_ID", err)
				return err
			}
			sameParent = organizationSameParent(row, &parentId)
		}
		if !sameParent {
			if err = um.organizationParentAllowedOr4xx(aepr, organizationId, parentOrg, uid); err != nil {
				return err
			}
		}

		// Replace UID with ID for database update
		delete(newData, "parent_uid")
		newData["parent_id"] = parentId
	} else if v, exists := newData["parent_id"]; exists {
		if err = um.organizationEditParentIdOr4xx(aepr, organizationId, row, v); err != nil {
			return err
		}
	}

	// Update parameter and call standard handler
	aepr.ParameterValues["new"] = &api.DXAPIEndPointRequestParameterValue{Value: newData}
	return um.Organization.RequestEditByUidWithValidation(aepr)
}
