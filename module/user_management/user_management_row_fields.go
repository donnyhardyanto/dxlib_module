package user_management

import (
	"sort"
	"strings"

	"github.com/donnyhardyanto/dxlib/utils"
)

// builtInRowFieldNames are the columns the library or the database sets on a row itself: its id and uid, the
// soft-delete flag and the audit fields. A request never sets them.
var builtInRowFieldNames = map[string]bool{
	"id":               true,
	"uid":              true,
	"is_deleted":       true,
	"created_at":       true,
	"last_modified_at": true,
	"deleted_at":       true,
}

// builtInRowFieldPrefixes are the prefixes of the audit columns that name who did something.
var builtInRowFieldPrefixes = []string{"created_by_", "last_modified_by_", "deleted_"}

// IsBuiltInRowField says whether name is a column the library sets itself (id, uid, is_deleted, created_at,
// last_modified_at, created_by_*, last_modified_by_*, deleted_*).
func IsBuiltInRowField(name string) bool {
	if builtInRowFieldNames[name] {
		return true
	}
	for _, p := range builtInRowFieldPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// DropBuiltInRowFields removes from data, the new values a request sends for a row, every column the library
// sets itself (IsBuiltInRowField), and returns the names removed, sorted. An edit handler calls it before writing
// the values, so a request cannot undelete, re-date, re-attribute or re-key a row, whatever the endpoint
// declares or passes through.
func DropBuiltInRowFields(data utils.JSON) []string {
	var dropped []string
	for k := range data {
		if IsBuiltInRowField(k) {
			dropped = append(dropped, k)
			delete(data, k)
		}
	}
	sort.Strings(dropped)
	return dropped
}
