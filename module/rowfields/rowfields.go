// Package rowfields names the columns the library or the database sets on a row itself, so an edit handler can
// keep a request from writing them. It imports nothing outside the standard library, so any module can use it
// without pulling in another module's dependencies.
package rowfields

import (
	"sort"
	"strings"
)

// builtInNames are the columns the library or the database sets on a row itself: its id and uid, the
// soft-delete flag and the audit fields. A request never sets them.
var builtInNames = map[string]bool{
	"id":               true,
	"uid":              true,
	"is_deleted":       true,
	"created_at":       true,
	"last_modified_at": true,
	"deleted_at":       true,
}

// builtInPrefixes are the prefixes of the audit columns that name who did something.
var builtInPrefixes = []string{"created_by_", "last_modified_by_", "deleted_"}

// IsBuiltIn says whether name is a column the library sets itself (id, uid, is_deleted, created_at,
// last_modified_at, created_by_*, last_modified_by_*, deleted_*), in any letter case: PostgreSQL folds an
// unquoted name to lower case, and MariaDB and SQL Server ignore its case, so IS_DELETED reaches is_deleted. A name with
// the table in front, such as organization.is_deleted, is judged by its last part, the column.
func IsBuiltIn(name string) bool {
	name = strings.ToLower(name[strings.LastIndex(name, ".")+1:])
	if builtInNames[name] {
		return true
	}
	for _, p := range builtInPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// Drop removes from data, the new values a request sends for a row, every column the library sets itself
// (IsBuiltIn), and returns the names removed, as sent, sorted. An edit handler calls it before writing the
// values, so a request cannot undelete, re-date, re-attribute or re-key a row, whatever the endpoint declares or
// passes through.
func Drop(data map[string]any) []string {
	var dropped []string
	for k := range data {
		if IsBuiltIn(k) {
			dropped = append(dropped, k)
			delete(data, k)
		}
	}
	sort.Strings(dropped)
	return dropped
}
