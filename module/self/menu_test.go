package self

import (
	"slices"
	"testing"

	"github.com/donnyhardyanto/dxlib/utils"
)

// A database can give another type than int64, for example text for a numeric column. The menu leaves such a row out.
func TestBuildMenuLeavesOutAValueThatIsNotAnInteger(t *testing.T) {
	menu, leftOut := buildMenu([]utils.JSON{
		{"id": int64(1), "item_index": int64(1), "privilege_id": int64(11)},
		{"id": "2", "item_index": int64(1), "privilege_id": int64(11)},
		{"id": int64(3), "item_index": "1", "privilege_id": int64(11)},
		{"id": int64(4), "item_index": int64(1), "parent_id": "1", "privilege_id": int64(11)},
	}, []int64{11})
	if len(menu) != 1 || (*menu[0])["id"] != int64(1) {
		t.Errorf("menu %v, want only item 1", menu)
	}
	want := []string{"2 (its id is not an integer)", "3 (its item_index 1 is not an integer)", "4 (its parent_id 1 is not an integer)"}
	if !slices.Equal(leftOut, want) {
		t.Errorf("left out %q, want %q", leftOut, want)
	}
}
