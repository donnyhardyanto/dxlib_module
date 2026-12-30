package user_management

import (
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/rowfields"
)

// IsBuiltInRowField says whether name is a column the library sets itself (id, uid, is_deleted, created_at,
// last_modified_at, created_by_*, last_modified_by_*, deleted_*), in any letter case, also with the table name in front. It is
// rowfields.IsBuiltIn.
func IsBuiltInRowField(name string) bool {
	return rowfields.IsBuiltIn(name)
}

// DropBuiltInRowFields removes from data, the new values a request sends for a row, every column the library
// sets itself (IsBuiltInRowField), and returns the names removed, sorted. An edit handler calls it before writing
// the values, so a request cannot undelete, re-date, re-attribute or re-key a row, whatever the endpoint
// declares or passes through. It is rowfields.Drop.
func DropBuiltInRowFields(data utils.JSON) []string {
	return rowfields.Drop(data)
}
