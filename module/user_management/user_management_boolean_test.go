package user_management

import (
	"slices"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/utils"
)

// BUG-085: a database without a boolean type gives is_deleted as a number or a text.
func TestRowIsDeletedReadsEachTypeOfABoolean(t *testing.T) {
	for _, c := range []struct {
		name string
		row  utils.JSON
		want bool
	}{
		{"no row", nil, false},
		{"no column", utils.JSON{"id": int64(1)}, false},
		{"NULL", utils.JSON{"is_deleted": nil}, false},
		{"true", utils.JSON{"is_deleted": true}, true},
		{"false", utils.JSON{"is_deleted": false}, false},
		{"the number 1", utils.JSON{"is_deleted": int64(1)}, true},
		{"the number 0", utils.JSON{"is_deleted": int64(0)}, false},
		{"the text 1", utils.JSON{"is_deleted": "1"}, true},
		{"the text 0", utils.JSON{"is_deleted": "0"}, false},
		{"a text that is no boolean", utils.JSON{"is_deleted": "unknown"}, true},
	} {
		if got := rowIsDeleted(c.row); got != c.want {
			t.Errorf("%s: deleted %t, want %t", c.name, got, c.want)
		}
	}
}

// The menu of a service refuses a deleted privilege, and does not name it as one that the list leaves out.
func TestTheMenuSeesADeletedPrivilegeAsANumber(t *testing.T) {
	m := &menuChange{}
	privileges := map[string]utils.JSON{
		"ORDER.READ": {"id": int64(1), "nameid": "ORDER.READ", "is_deleted": int64(0)},
		"ORDER.OLD":  {"id": int64(2), "nameid": "ORDER.OLD", "is_deleted": int64(1)},
	}
	for name, listed := range map[string]menuListed{
		"the list has the privilege":   {privileges: map[string]bool{"ORDER.OLD": true}},
		"an item of the list needs it": {items: map[string]string{"old": "ORDER.OLD"}},
	} {
		if err := m.checkDefinition(listed, privileges); err == nil || !strings.Contains(err.Error(), "ORDER.OLD") {
			t.Errorf("%s: error %v, want one that names ORDER.OLD", name, err)
		}
	}
	if err := m.checkDefinition(menuListed{items: map[string]string{"orders": "ORDER.READ"}}, privileges); err != nil {
		t.Errorf("a privilege that is not deleted: %v", err)
	}
	if got := m.notInList("ORDER.", menuListed{}, privileges).Privileges; !slices.Equal(got, []string{"ORDER.READ"}) {
		t.Errorf("the privileges that are not in the list: %v, want ORDER.READ only", got)
	}
}
