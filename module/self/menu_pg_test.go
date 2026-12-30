package self

// These tests run against a real PostgreSQL, see privilege_refresh_pg_test.go. Without it they are skipped.

import (
	"encoding/json"
	"fmt"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
)

// menuRow is one row of menu_item. The columns are SQL literals; an empty one is NULL.
type menuRow struct{ id, index, parent, privilege string }

// held is the privilege of the user of newPrivilegeRefresh, and notHeld one that the user does not have.
const held, notHeld = "11", "12"

// signInMenu makes a session for the test user with these menu items. It gives the menu as the client reads it, and the
// warnings in the log.
func signInMenu(t *testing.T, rows ...menuRow) (menu string, warnings string) {
	t.Helper()
	s, _ := newPrivilegeRefresh(t, "'en'")
	null := func(v string) string {
		if v == "" {
			return "NULL"
		}
		return v
	}
	for _, r := range rows {
		execSQL(t, "INSERT INTO %s.menu_item (id, uid, nameid, item_index, parent_id, privilege_id) VALUES ("+
			r.id+", 'uid-"+r.id+"', 'item-"+r.id+"', "+null(r.index)+", "+null(r.parent)+", "+null(r.privilege)+")")
	}
	return menuOf(t, s)
}

func menuOf(t *testing.T, s *DxmSelf) (menu string, warnings string) {
	t.Helper()
	var lines []string
	saved := log.OnError
	defer func() { log.OnError = saved }()
	log.OnError = func(_ *log.DXLog, _ error, severity log.DXLogLevel, _ string, text string, _ string) error {
		if severity == log.DXLogLevelWarn {
			lines = append(lines, text)
		}
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("the sign-in panics: %v", r)
		}
	}()
	aepr, _ := signedInRequest()
	session, allowed, err := s.RegenerateSessionObject(aepr, refreshTestUserId, refreshTestSessionKey,
		utils.JSON{"id": refreshTestUserId}, 3, "uid-3", utils.JSON{"id": int64(3)}, []any{})
	if err != nil || !allowed {
		t.Fatalf("session: allowed %v, error %v", allowed, err)
	}
	encoded, err := json.Marshal(session["menu_tree_root"])
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return menuText(decoded), strings.Join(lines, "\n")
}

// menuText writes a level of the menu as its ids in their order, each with its children: [1[2 3[]]]. A level that is
// not a list is written as its JSON type.
func menuText(level any) string {
	items, ok := level.([]any)
	if !ok {
		return fmt.Sprintf("(%T)", level)
	}
	texts := make([]string, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return fmt.Sprintf("(item %T)", item)
		}
		texts = append(texts, fmt.Sprint(m["id"])+menuText(m["children"]))
	}
	return "[" + strings.Join(texts, " ") + "]"
}

func wantMenu(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("menu %s, want %s", got, want)
	}
}

func wantWarnings(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("no warning says %q; the warnings are %q", w, got)
		}
	}
}

func TestMenuLeavesOutAnItemWithoutItsParent(t *testing.T) {
	menu, warnings := signInMenu(t,
		menuRow{id: "1", index: "1", privilege: held},
		menuRow{id: "2", index: "2", parent: "99", privilege: held},
		menuRow{id: "3", index: "1", parent: "2", privilege: held})
	wantMenu(t, menu, "[1[]]")
	wantWarnings(t, warnings, "2 (its parent 99 ", "3 (its parent 2 ")
}

func TestMenuShowsNoItemWithoutARight(t *testing.T) {
	for _, c := range []struct {
		name string
		rows []menuRow
		want string
	}{
		{"no item at all", nil, "[]"},
		{"items of another right", []menuRow{
			{id: "1", index: "1", privilege: notHeld},
			{id: "2", index: "1", parent: "1", privilege: notHeld}}, "[]"},
		{"items without a privilege", []menuRow{
			{id: "1", index: "1"},
			{id: "2", index: "1", parent: "1"}}, "[]"},
		{"a parent stays for a child that the user may see", []menuRow{
			{id: "1", index: "1", privilege: notHeld},
			{id: "2", index: "1", parent: "1"},
			{id: "3", index: "1", parent: "2", privilege: held},
			{id: "4", index: "2", parent: "2", privilege: notHeld}}, "[1[2[3[]]]]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			menu, warnings := signInMenu(t, c.rows...)
			wantMenu(t, menu, c.want)
			if warnings != "" {
				t.Errorf("warnings for a menu without a fault: %s", warnings)
			}
		})
	}
}

func TestMenuHasTheSameOrderAtEachSignIn(t *testing.T) {
	var rows []menuRow
	want := make([]string, 12)
	for id := 1; id <= len(want); id++ {
		index := len(want) - id // the order of the menu is not the order of the ids
		rows = append(rows, menuRow{id: fmt.Sprint(id), index: fmt.Sprint(index), privilege: held})
		want[index] = fmt.Sprintf("%d[]", id)
	}
	menu, _ := signInMenu(t, rows...)
	wantMenu(t, menu, "["+strings.Join(want, " ")+"]")
}

func TestMenuIsASortedListAtEachLevel(t *testing.T) {
	menu, _ := signInMenu(t,
		menuRow{id: "1", index: "1", privilege: held},
		menuRow{id: "2", index: "2", parent: "1", privilege: held},
		menuRow{id: "3", index: "1", parent: "1", privilege: held},
		menuRow{id: "4", index: "10", parent: "2", privilege: held},
		menuRow{id: "5", index: "9", parent: "2", privilege: held},
		menuRow{id: "6", index: "2", parent: "5", privilege: held},
		menuRow{id: "7", index: "1", parent: "5", privilege: held})
	wantMenu(t, menu, "[1[3[] 2[5[7[] 6[]] 4[]]]]")
}

func TestMenuKeepsItemsWithTheSameIndex(t *testing.T) {
	menu, _ := signInMenu(t,
		menuRow{id: "4", index: "0", parent: "1", privilege: held},
		menuRow{id: "3", index: "0", parent: "1", privilege: held},
		menuRow{id: "2", index: "0", privilege: held},
		menuRow{id: "1", index: "0", privilege: held})
	wantMenu(t, menu, "[1[3[] 4[]] 2[]]")
}

func TestMenuLeavesOutAnItemWithoutAnIndex(t *testing.T) {
	menu, warnings := signInMenu(t,
		menuRow{id: "1", index: "1", privilege: held},
		menuRow{id: "2", parent: "1", privilege: held},
		menuRow{id: "3", index: "1", parent: "2", privilege: held},
		menuRow{id: "4", privilege: held})
	wantMenu(t, menu, "[1[]]")
	wantWarnings(t, warnings, "2 (it has no item_index)", "3 (its parent 2 ", "4 (it has no item_index)")
}

// The last test of this file: without the protection it ends the whole test run, because Go cannot recover from a stack
// that is full.
func TestMenuLeavesOutACircle(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(16 << 20))
	menu, warnings := signInMenu(t,
		menuRow{id: "1", index: "1", privilege: held},
		menuRow{id: "2", index: "1", parent: "3", privilege: held},
		menuRow{id: "3", index: "1", parent: "2", privilege: held},
		menuRow{id: "4", index: "1", parent: "3", privilege: held},
		menuRow{id: "5", index: "1", parent: "5", privilege: held})
	wantMenu(t, menu, "[1[]]")
	wantWarnings(t, warnings, "2 (its parents form a circle)", "3 (its parents form a circle)", "4 (its parent 3 ", "5 (its parents form a circle)")
}
