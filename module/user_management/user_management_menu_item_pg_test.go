package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it.

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	dxlibLog "github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
)

// menuStore has the rows of fill, the privileges 2 ORDER.APPROVE and 3 ORDER.OLD (deleted), and this menu:
//
//	1 sales            no privilege
//	  2 orders         ORDER.READ
//	    3 lines        ORDER.READ
//	  5 old            deleted
//	    6 orphan       ORDER.OLD
//	4 reports          ORDER.APPROVE
func menuStore(t *testing.T) *schemaStore {
	t.Helper()
	s := newSchemaStore(t, nil, "")
	s.fill()
	s.exec(`INSERT INTO user_management.privilege (nameid, name, is_deleted) VALUES ('ORDER.APPROVE', 'Approve orders', false), ('ORDER.OLD', 'Old', true)`)
	s.exec(`INSERT INTO user_management.menu_item (nameid, name, parent_id, privilege_id, composite_nameid, level, item_index, is_deleted) VALUES
		('sales', 'Sales', NULL, NULL, 'sales', 0, 1, false),
		('orders', 'Orders', 1, 1, 'sales/orders', 1, 1, false),
		('lines', 'Lines', 2, 1, 'sales/orders/lines', 2, 1, false),
		('reports', 'Reports', NULL, 2, 'reports', 0, 2, false),
		('old', 'Old', 1, NULL, 'sales/old', 1, 2, true),
		('orphan', 'Orphan', 5, 3, 'sales/old/orphan', 2, 1, false)`)
	return s
}

// menu is one line for each item that is not deleted: composite_nameid, level, item_index, privilege, name.
func (s *schemaStore) menu() string {
	s.t.Helper()
	return s.text(`SELECT string_agg(concat_ws(' ', composite_nameid, level, item_index, coalesce(privilege_nameid, '-'), name), E'\n' ORDER BY composite_nameid COLLATE "C")
		FROM user_management.v_menu_item WHERE NOT is_deleted`)
}

func (s *schemaStore) wantMenu(what string, lines ...string) {
	s.t.Helper()
	if got, want := s.menu(), strings.Join(lines, "\n"); got != want {
		s.t.Errorf("%s: the menu is\n%s\nwant\n%s", what, got, want)
	}
}

// written has the version of each row of the two tables, which each write of the row changes, also one with the same values.
func (s *schemaStore) written() string {
	s.t.Helper()
	return s.text(`SELECT string_agg(r, ' ' ORDER BY r) FROM (
		SELECT concat('privilege ', id, ':', xmin) AS r FROM user_management.privilege
		UNION ALL SELECT concat('menu_item ', id, ':', xmin) FROM user_management.menu_item) AS rows`)
}

// itemKey gives the parameters that name the item with this id, for a handler by id or by uid.
func (s *schemaStore) itemKey(key string, id int64) map[string]any {
	if key == "id" {
		return map[string]any{"id": id}
	}
	return map[string]any{"uid": s.text(`SELECT uid FROM user_management.menu_item WHERE id = $1`, id)}
}

func (s *schemaStore) itemNew(key string, id int64, values utils.JSON) map[string]any {
	params := s.itemKey(key, id)
	params["new"] = values
	return params
}

var seededMenu = []string{
	"reports 0 2 ORDER.APPROVE Reports",
	"sales 0 1 - Sales",
	"sales/old/orphan 2 1 ORDER.OLD Orphan",
	"sales/orders 1 1 ORDER.READ Orders",
	"sales/orders/lines 2 1 ORDER.READ Lines",
}

func TestPostgresMenuItemCreate(t *testing.T) {
	s := menuStore(t)
	uid := func(table string, id int64) string {
		return s.text(`SELECT uid FROM user_management.`+table+` WHERE id = $1`, id)
	}
	aepr, rec := organizationRequest(rootOrganizationId, map[string]any{"nameid": "invoices", "name": "Invoices", "parent_id": int64(2), "privilege_id": int64(1), "item_index": int64(7)})
	aepr.CurrentUser.Id, aepr.CurrentUser.LoginId = "77", "someone"
	if err := s.um.MenuItemCreate(aepr); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("error %v, status %d", err, rec.Code)
	}
	if created := s.text(`SELECT uid FROM user_management.menu_item WHERE nameid = 'invoices'`); !strings.Contains(rec.Body.String(), created) {
		t.Errorf("the answer %s has no uid %s", rec.Body.String(), created)
	}
	s.want("77 someone 77 someone", `SELECT concat_ws(' ', created_by_user_id, created_by_user_nameid, last_modified_by_user_id, last_modified_by_user_nameid)
		FROM user_management.menu_item WHERE nameid = 'invoices'`)
	s.call(s.um.MenuItemCreate, map[string]any{"nameid": "help", "name": "Help"})
	s.call(s.um.MenuItemCreate, map[string]any{"nameid": "guide", "name": "Guide", "parent_uid": uid("menu_item", 4), "privilege_uid": uid("privilege", 2)})
	s.call(s.um.MenuItemCreate, map[string]any{"nameid": "old", "name": "Again"}) // a deleted item gave its nameid free
	s.wantMenu("after the four items",
		"help 0 0 - Help",
		"old 0 0 - Again",
		"reports 0 2 ORDER.APPROVE Reports",
		"reports/guide 1 0 ORDER.APPROVE Guide",
		"sales 0 1 - Sales",
		"sales/old/orphan 2 1 ORDER.OLD Orphan",
		"sales/orders 1 1 ORDER.READ Orders",
		"sales/orders/invoices 2 7 ORDER.READ Invoices",
		"sales/orders/lines 2 1 ORDER.READ Lines")
}

func TestPostgresMenuItemCreateRefuses(t *testing.T) {
	s := menuStore(t)
	before := s.written()
	for _, c := range []struct {
		name   string
		more   map[string]any
		status int
		reason string
	}{
		{"no nameid", map[string]any{"nameid": nil}, http.StatusBadRequest, "NAMEID_MISSING"},
		{"an empty nameid", map[string]any{"nameid": " "}, http.StatusBadRequest, "NAMEID_MISSING"},
		{"a nameid with the separator", map[string]any{"nameid": "a/b"}, http.StatusBadRequest, "INVALID_NAMEID"},
		{"no name", map[string]any{"name": nil}, http.StatusBadRequest, "NAME_MISSING"},
		{"an empty name", map[string]any{"name": ""}, http.StatusBadRequest, "NAME_MISSING"},
		{"a nameid that is there", map[string]any{"nameid": "lines"}, http.StatusConflict, ReasonMenuItemNameIdExists},
		{"a deleted parent", map[string]any{"parent_id": int64(5)}, http.StatusUnprocessableEntity, ReasonMenuItemParentNotFound},
		{"an absent parent", map[string]any{"parent_id": int64(99)}, http.StatusUnprocessableEntity, ReasonMenuItemParentNotFound},
		{"an absent parent by uid", map[string]any{"parent_uid": "no such uid"}, http.StatusUnprocessableEntity, ReasonMenuItemParentNotFound},
		{"a deleted privilege", map[string]any{"privilege_id": int64(3)}, http.StatusUnprocessableEntity, "PRIVILEGE_NOT_FOUND"},
		{"an absent privilege", map[string]any{"privilege_id": int64(99)}, http.StatusUnprocessableEntity, "PRIVILEGE_NOT_FOUND"},
		{"an absent privilege by uid", map[string]any{"privilege_uid": "no such uid"}, http.StatusUnprocessableEntity, "PRIVILEGE_NOT_FOUND"},
		{"a parent by id and by uid", map[string]any{"parent_id": int64(1), "parent_uid": "x"}, http.StatusBadRequest, "FIELD_SENT_TWICE"},
		{"a privilege by id and by uid", map[string]any{"privilege_id": int64(1), "privilege_uid": "x"}, http.StatusBadRequest, "FIELD_SENT_TWICE"},
		{"a parent id that is a text", map[string]any{"parent_id": "one"}, http.StatusBadRequest, "INVALID_ID"},
		{"a parent uid that is a number", map[string]any{"parent_uid": int64(1)}, http.StatusBadRequest, "INVALID_ID"},
		{"a privilege id with a fraction", map[string]any{"privilege_id": 1.5}, http.StatusBadRequest, "INVALID_ID"},
		{"an item_index that is a text", map[string]any{"item_index": "first"}, http.StatusBadRequest, "INVALID_ITEM_INDEX"},
	} {
		params := map[string]any{"nameid": "new", "name": "New"}
		for k, v := range c.more {
			params[k] = v
		}
		s.guarded(c.name, 1, s.um.MenuItemCreate, params, c.status, c.reason)
		if after := s.written(); after != before {
			t.Errorf("%s: a row was written", c.name)
			before = after
		}
	}
}

func TestPostgresMenuItemEdit(t *testing.T) {
	for key, edit := range map[string]func(*DxmUserManagement) handler{
		"id":  func(um *DxmUserManagement) handler { return um.MenuItemEdit },
		"uid": func(um *DxmUserManagement) handler { return um.MenuItemEditByUid },
	} {
		t.Run("by "+key, func(t *testing.T) {
			s := menuStore(t)
			// Values as a client reads them, with the nameid and the parent that the item has
			body := s.call(edit(s.um), s.itemNew(key, 2, utils.JSON{"NAME": "All orders", "menu_item.privilege_id": float64(2), "item_index": float64(5),
				"nameid": "orders", "parent_id": float64(1), "level": float64(9), "is_deleted": true}))
			if !strings.Contains(body, "All orders") || !strings.Contains(body, "ORDER.APPROVE") {
				t.Errorf("the answer does not have the saved item: %s", body)
			}
			s.call(edit(s.um), s.itemNew(key, 3, utils.JSON{"privilege_id": nil}))
			s.call(edit(s.um), s.itemNew(key, 4, utils.JSON{"privilege_uid": s.text(`SELECT uid FROM user_management.privilege WHERE id = 1`)}))
			// A deleted parent and a deleted privilege that the item has already can be sent back
			s.call(edit(s.um), s.itemNew(key, 6, utils.JSON{"name": "Lost", "parent_id": int64(5), "privilege_id": int64(3)}))
			want := []string{
				"reports 0 2 ORDER.READ Reports",
				"sales 0 1 - Sales",
				"sales/old/orphan 2 1 ORDER.OLD Lost",
				"sales/orders 1 5 ORDER.APPROVE All orders",
				"sales/orders/lines 2 1 - Lines",
			}
			s.wantMenu("after the edits", want...)

			before := s.written()
			s.call(edit(s.um), s.itemNew(key, 2, utils.JSON{"name": "All orders", "item_index": int64(5)}))
			if s.written() != before {
				t.Error("an edit without a difference wrote a row")
			}
			for _, c := range []struct {
				name   string
				params map[string]any
				status int
				reason string
			}{
				{"no new", s.itemKey(key, 2), http.StatusBadRequest, "PARAMETER_NEW_REQUIRED"},
				{"another nameid", s.itemNew(key, 2, utils.JSON{"nameid": "other"}), http.StatusBadRequest, ReasonMenuItemNameIdFixed},
				{"another parent", s.itemNew(key, 2, utils.JSON{"parent_id": int64(4)}), http.StatusBadRequest, ReasonMenuItemParentFixed},
				{"the top level", s.itemNew(key, 2, utils.JSON{"parent_id": nil}), http.StatusBadRequest, ReasonMenuItemParentFixed},
				{"an absent parent", s.itemNew(key, 2, utils.JSON{"parent_id": int64(99)}), http.StatusUnprocessableEntity, ReasonMenuItemParentNotFound},
				{"an empty name", s.itemNew(key, 2, utils.JSON{"name": ""}), http.StatusBadRequest, "NAME_MISSING"},
				{"a name that is null", s.itemNew(key, 2, utils.JSON{"name": nil}), http.StatusBadRequest, "NAME_MISSING"},
				{"a deleted privilege", s.itemNew(key, 2, utils.JSON{"privilege_id": int64(3)}), http.StatusUnprocessableEntity, "PRIVILEGE_NOT_FOUND"},
				{"a privilege by id and by uid", s.itemNew(key, 2, utils.JSON{"privilege_id": int64(1), "privilege_uid": "x"}), http.StatusBadRequest, "FIELD_SENT_TWICE"},
				{"an item_index that is null", s.itemNew(key, 2, utils.JSON{"item_index": nil}), http.StatusBadRequest, "INVALID_ITEM_INDEX"},
				{"a deleted item", s.itemNew(key, 5, utils.JSON{"name": "x"}), http.StatusNotFound, "RECORD_NOT_FOUND"},
				{"an absent item", map[string]any{key: map[string]any{"id": int64(99), "uid": "no such uid"}[key], "new": utils.JSON{"name": "x"}}, http.StatusNotFound, "RECORD_NOT_FOUND"},
			} {
				s.guarded(c.name, 1, edit(s.um), c.params, c.status, c.reason)
			}
			status, text, err := s.send(edit(s.um), s.itemNew(key, 2, utils.JSON{"name": "a", "NAME": "b"}))
			if err == nil || status != http.StatusBadRequest || !strings.Contains(text, "FIELD_SENT_TWICE") {
				t.Errorf("a name two times: error %v, status %d, answer %s", err, status, text)
			}
			if s.written() != before {
				t.Error("a refused edit wrote a row")
			}
		})
	}
}

func TestPostgresMenuItemMove(t *testing.T) {
	for key, move := range map[string]func(*DxmUserManagement) handler{
		"id":  func(um *DxmUserManagement) handler { return um.MenuItemMove },
		"uid": func(um *DxmUserManagement) handler { return um.MenuItemMoveByUid },
	} {
		t.Run("by "+key, func(t *testing.T) {
			s := menuStore(t)
			before := s.written()
			for _, c := range []struct {
				name   string
				params map[string]any
				status int
				reason string
			}{
				{"no new", s.itemKey(key, 2), http.StatusBadRequest, "PARAMETER_NEW_REQUIRED"},
				{"no parent", s.itemNew(key, 2, utils.JSON{"item_index": int64(1)}), http.StatusBadRequest, "PARENT_MISSING"},
				{"below itself", s.itemNew(key, 1, utils.JSON{"parent_id": int64(1)}), http.StatusBadRequest, "CIRCULAR_REFERENCE"},
				{"below an item under it", s.itemNew(key, 1, utils.JSON{"parent_id": int64(3)}), http.StatusBadRequest, "CIRCULAR_REFERENCE"},
				{"a deleted parent", s.itemNew(key, 2, utils.JSON{"parent_id": int64(5)}), http.StatusUnprocessableEntity, ReasonMenuItemParentNotFound},
				{"an absent parent", s.itemNew(key, 2, utils.JSON{"parent_id": int64(99)}), http.StatusUnprocessableEntity, ReasonMenuItemParentNotFound},
				{"a parent by id and by uid", s.itemNew(key, 2, utils.JSON{"parent_id": int64(4), "parent_uid": "x"}), http.StatusBadRequest, "FIELD_SENT_TWICE"},
				{"an item_index with a fraction", s.itemNew(key, 2, utils.JSON{"parent_id": int64(4), "item_index": 1.5}), http.StatusBadRequest, "INVALID_ITEM_INDEX"},
				{"a deleted item", s.itemNew(key, 5, utils.JSON{"parent_id": nil}), http.StatusNotFound, "RECORD_NOT_FOUND"},
			} {
				s.guarded(c.name, 1, move(s.um), c.params, c.status, c.reason)
			}
			if s.written() != before {
				t.Error("a refused move wrote a row")
			}

			if body := s.call(move(s.um), s.itemNew(key, 2, utils.JSON{"PARENT_ID": float64(4), "item_index": float64(3)})); !strings.Contains(body, "reports/orders") {
				t.Errorf("the answer does not have the saved item: %s", body)
			}
			s.wantMenu("below reports",
				"reports 0 2 ORDER.APPROVE Reports",
				"reports/orders 1 3 ORDER.READ Orders",
				"reports/orders/lines 2 1 ORDER.READ Lines",
				"sales 0 1 - Sales",
				"sales/old/orphan 2 1 ORDER.OLD Orphan")
			s.call(move(s.um), s.itemNew(key, 2, utils.JSON{"parent_id": nil}))
			s.call(move(s.um), s.itemNew(key, 4, utils.JSON{"parent_uid": s.text(`SELECT uid FROM user_management.menu_item WHERE id = 3`)}))
			s.call(move(s.um), s.itemNew(key, 6, utils.JSON{"parent_id": int64(5), "item_index": int64(8)})) // its own deleted parent
			s.wantMenu("orders at the top level, reports below lines",
				"orders 0 3 ORDER.READ Orders",
				"orders/lines 1 1 ORDER.READ Lines",
				"orders/lines/reports 2 2 ORDER.APPROVE Reports",
				"sales 0 1 - Sales",
				"sales/old/orphan 2 8 ORDER.OLD Orphan")
			// A move repairs a circle that was written past the module
			s.exec(`UPDATE user_management.menu_item SET parent_id = 4 WHERE id = 2`)
			s.call(move(s.um), s.itemNew(key, 2, utils.JSON{"parent_id": int64(1)}))
			s.want("sales/orders/lines/reports", `SELECT composite_nameid FROM user_management.menu_item WHERE id = 4`)
		})
	}
}

func TestPostgresMenuItemDelete(t *testing.T) {
	for key, remove := range map[string]func(*DxmUserManagement) handler{
		"id":  func(um *DxmUserManagement) handler { return um.MenuItemDelete },
		"uid": func(um *DxmUserManagement) handler { return um.MenuItemDeleteByUid },
	} {
		t.Run("by "+key, func(t *testing.T) {
			s := menuStore(t)
			before := s.written()
			if text := s.guarded("an item with an item below it", 1, remove(s.um), s.itemKey(key, 2), http.StatusConflict, ReasonMenuItemHasChildren); !strings.Contains(text, "orders") {
				t.Errorf("the refusal does not name the item: %s", text)
			}
			s.guarded("a deleted item", 1, remove(s.um), s.itemKey(key, 5), http.StatusNotFound, "RECORD_NOT_FOUND")
			s.guarded("no item", 1, remove(s.um), nil, http.StatusNotFound, "RECORD_NOT_FOUND")
			if s.written() != before {
				t.Error("a refused delete wrote a row")
			}
			aepr, _ := organizationRequest(rootOrganizationId, s.itemKey(key, 3))
			aepr.CurrentUser.Id = "77"
			if err := remove(s.um)(aepr); err != nil {
				t.Fatal(err)
			}
			s.want("true 77", `SELECT concat(is_deleted::text, ' ', last_modified_by_user_id) FROM user_management.menu_item WHERE id = 3`)
			s.call(remove(s.um), s.itemKey(key, 2)) // nothing is below it now
			s.wantMenu("after the deletes", seededMenu[0], seededMenu[1], seededMenu[2])
		})
	}
}

func TestPostgresMenuItemList(t *testing.T) {
	s := menuStore(t)
	s.exec(`INSERT INTO user_management.menu_item (nameid, name, item_index) VALUES ('first', 'First', 0), ('second', 'Second', 2)`)
	s.exec(`INSERT INTO user_management.menu_item (nameid, name, parent_id) VALUES ('circle', 'Circle', 9)`)
	names := func() (names []string) {
		t.Helper()
		var answer struct {
			Data struct {
				List struct {
					Rows      []struct{ NameId string }
					TotalRows int `json:"total_rows"`
				}
			}
		}
		if err := json.Unmarshal([]byte(s.call(s.um.MenuItemList, nil)), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Data.List.Rows == nil || answer.Data.List.TotalRows != len(answer.Data.List.Rows) {
			t.Errorf("rows %v, total_rows %d", answer.Data.List.Rows, answer.Data.List.TotalRows)
		}
		for _, row := range answer.Data.List.Rows {
			names = append(names, row.NameId)
		}
		return names
	}
	if got, want := names(), []string{"first", "sales", "orders", "lines", "reports", "second", "orphan", "circle"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the list is %v, want %v", got, want)
	}
	s.exec(`UPDATE user_management.menu_item SET is_deleted = true`)
	if got := names(); len(got) != 0 {
		t.Errorf("the list of an empty menu is %v", got)
	}
}

// serviceMenu is the list of a service. ORDER.READ is in the database already, with no description.
func serviceMenu() MenuDefinition {
	return MenuDefinition{
		Privileges: []PrivilegeDefinition{
			{NameId: "app-a.job.read", Name: "Read jobs", Description: "See the jobs"},
			{NameId: "app-a.job.create", Name: "Create jobs"},
			{NameId: "ORDER.READ", Name: "Read orders"},
		},
		Items: []MenuItemDefinition{
			{NameId: "app-a.jobs", Name: "Jobs", Items: []MenuItemDefinition{
				{NameId: "app-a.jobs.list", Name: "All jobs", PrivilegeNameId: "app-a.job.read"},
				{NameId: "app-a.jobs.new", Name: "New job", PrivilegeNameId: "app-a.job.create"},
			}},
			{NameId: "app-a.approve", Name: "Approve", PrivilegeNameId: "ORDER.APPROVE", ItemIndex: 10},
		},
	}
}

var serviceMenuLines = []string{
	"app-a.approve 0 10 ORDER.APPROVE Approve",
	"app-a.jobs 0 1 - Jobs",
	"app-a.jobs/app-a.jobs.list 1 1 app-a.job.read All jobs",
	"app-a.jobs/app-a.jobs.new 1 2 app-a.job.create New job",
}

func (s *schemaStore) synchronize(definition MenuDefinition) MenuNotInList {
	s.t.Helper()
	notInList, err := s.um.MenuSynchronize(context.Background(), &dxlibLog.Log, definition)
	if err != nil {
		s.t.Fatal(err)
	}
	return notInList
}

func TestPostgresMenuSynchronizeWritesOnlyWhatDiffers(t *testing.T) {
	s := menuStore(t)
	orderRead := `SELECT concat(xmin, coalesce(description, ' null')) FROM user_management.privilege WHERE nameid = 'ORDER.READ'`
	orderReadBefore := s.text(orderRead)
	want := MenuNotInList{MenuItems: []string{"lines", "orders", "orphan", "reports", "sales"}, Privileges: []string{"ORDER.APPROVE"}}
	if got := s.synchronize(serviceMenu()); !reflect.DeepEqual(got, want) {
		t.Errorf("not in the list: %v, want %v", got, want)
	}
	s.wantMenu("after the first run", append(append([]string{}, serviceMenuLines...), seededMenu...)...)
	s.want("Read jobs|See the jobs|SYSTEM", `SELECT concat_ws('|', name, description, last_modified_by_user_nameid) FROM user_management.privilege WHERE nameid = 'app-a.job.read'`)
	s.want(orderReadBefore, orderRead)
	s.want("0", `SELECT count(*) FROM user_management.role_privilege`)

	before := s.written()
	if got := s.synchronize(serviceMenu()); !reflect.DeepEqual(got, want) {
		t.Errorf("not in the list at the second run: %v, want %v", got, want)
	}
	if after := s.written(); after != before {
		t.Errorf("the second run wrote rows:\n%s\nbefore\n%s", after, before)
	}

	limited := serviceMenu()
	limited.NameIdPrefix = "app-a."
	if got := s.synchronize(limited); !reflect.DeepEqual(got, MenuNotInList{}) {
		t.Errorf("not in the list with the prefix: %v, want nothing", got)
	}
	limited.Privileges, limited.Items = limited.Privileges[:1], limited.Items[:1]
	limited.Items[0].Items = limited.Items[0].Items[:1]
	want = MenuNotInList{MenuItems: []string{"app-a.approve", "app-a.jobs.new"}, Privileges: []string{"app-a.job.create"}}
	if got := s.synchronize(limited); !reflect.DeepEqual(got, want) {
		t.Errorf("not in the shorter list: %v, want %v", got, want)
	}
	if s.written() != before {
		t.Error("a shorter list wrote rows")
	}
}

func TestPostgresMenuSynchronizeTheListWins(t *testing.T) {
	s := menuStore(t)
	s.synchronize(serviceMenu())
	id := func(nameId string) int64 {
		return s.id(`SELECT id FROM user_management.menu_item WHERE nameid = $1 AND NOT is_deleted`, nameId)
	}
	removed := id("app-a.jobs.new")
	s.call(s.um.MenuItemEdit, s.itemNew("id", id("app-a.approve"), utils.JSON{"name": "Changed", "privilege_id": nil, "item_index": int64(3)}))
	s.call(s.um.MenuItemMove, s.itemNew("id", id("app-a.jobs.list"), utils.JSON{"parent_id": id("app-a.approve")}))
	s.call(s.um.MenuItemDelete, s.itemKey("id", removed))
	s.call(s.um.MenuItemCreate, map[string]any{"nameid": "custom", "name": "Custom", "parent_id": id("app-a.jobs.list"), "privilege_id": int64(1)})
	s.exec(`UPDATE user_management.privilege SET name = 'Changed', description = 'Changed' WHERE nameid = 'app-a.job.create'`)

	if got := s.synchronize(serviceMenu()).MenuItems; !reflect.DeepEqual(got, []string{"custom", "lines", "orders", "orphan", "reports", "sales"}) {
		t.Errorf("not in the list: %v", got)
	}
	s.wantMenu("after the list came back", append([]string{
		serviceMenuLines[0], serviceMenuLines[1], serviceMenuLines[2],
		"app-a.jobs/app-a.jobs.list/custom 2 0 ORDER.READ Custom",
		serviceMenuLines[3]}, seededMenu...)...)
	s.want("Create jobs|", `SELECT concat_ws('|', name, description) FROM user_management.privilege WHERE nameid = 'app-a.job.create'`)
	s.want("true", `SELECT is_deleted::text FROM user_management.menu_item WHERE id = $1`, removed)
	if id("app-a.jobs.new") == removed {
		t.Error("the deleted row came back; want a new row")
	}

	// A new version of the list turns a parent and its child around, and puts them below another item
	turned := serviceMenu()
	turned.Items = []MenuItemDefinition{{NameId: "app-a.approve", Name: "Approve", PrivilegeNameId: "ORDER.APPROVE", Items: []MenuItemDefinition{
		{NameId: "app-a.jobs.list", Name: "All jobs", PrivilegeNameId: "app-a.job.read", Items: []MenuItemDefinition{{NameId: "app-a.jobs", Name: "Jobs"}}}}}}
	if got := s.synchronize(turned).MenuItems; !reflect.DeepEqual(got, []string{"app-a.jobs.new", "custom", "lines", "orders", "orphan", "reports", "sales"}) {
		t.Errorf("not in the new list: %v", got)
	}
	s.wantMenu("after the new list", append([]string{
		"app-a.approve 0 1 ORDER.APPROVE Approve",
		"app-a.approve/app-a.jobs.list 1 1 app-a.job.read All jobs",
		"app-a.approve/app-a.jobs.list/app-a.jobs 2 1 - Jobs",
		"app-a.approve/app-a.jobs.list/app-a.jobs/app-a.jobs.new 3 2 app-a.job.create New job",
		"app-a.approve/app-a.jobs.list/custom 2 0 ORDER.READ Custom"}, seededMenu...)...)
}

func TestPostgresMenuSynchronizeWritesNothingOnAFault(t *testing.T) {
	s := menuStore(t)
	s.exec(`DROP INDEX user_management.menu_item_nameid_key`)
	s.exec(`INSERT INTO user_management.menu_item (nameid, name) VALUES ('double', 'One'), ('double', 'Two')`)
	before := s.written()
	for _, c := range []struct {
		name  string
		fault func(d *MenuDefinition)
		want  string
	}{
		{"a privilege without a nameid", func(d *MenuDefinition) { d.Privileges[1].NameId = "" }, `a privilege with the name "Create jobs" has no nameid`},
		{"a privilege two times", func(d *MenuDefinition) { d.Privileges[1].NameId = "app-a.job.read" }, `the privilege "app-a.job.read" is in the list two times`},
		{"a privilege without a name", func(d *MenuDefinition) { d.Privileges[1].Name = " " }, `the privilege "app-a.job.create" has no name`},
		{"an item without a nameid", func(d *MenuDefinition) { d.Items[0].Items[0].NameId = "" }, `a menu item with the name "All jobs" has no nameid`},
		{"an item with the separator", func(d *MenuDefinition) { d.Items[0].Items[0].NameId = "a/b" }, `the nameid of the menu item "a/b" has a "/"`},
		{"an item two times", func(d *MenuDefinition) { d.Items[0].Items[0].NameId = "app-a.approve" }, `the menu item "app-a.approve" is in the list two times`},
		{"an item without a name", func(d *MenuDefinition) { d.Items[1].Name = "" }, `the menu item "app-a.approve" has no name`},
		{"a deleted privilege in the list", func(d *MenuDefinition) { d.Privileges[1].NameId = "ORDER.OLD" }, `the privilege "ORDER.OLD" is marked as deleted`},
		{"an item of a deleted privilege", func(d *MenuDefinition) { d.Items[1].PrivilegeNameId = "ORDER.OLD" }, `the menu item "app-a.approve" names the privilege "ORDER.OLD", which is deleted or does not exist`},
		{"an item of an absent privilege", func(d *MenuDefinition) { d.Items[1].PrivilegeNameId = "NO.SUCH" }, `the menu item "app-a.approve" names the privilege "NO.SUCH", which is deleted or does not exist`},
		{"an item that the database has two times", func(d *MenuDefinition) { d.Items[1].NameId = "double" }, `the database has 2 menu items with the nameid "double"`},
	} {
		definition := serviceMenu()
		c.fault(&definition)
		notInList, err := s.um.MenuSynchronize(context.Background(), &dxlibLog.Log, definition)
		if err == nil || !strings.Contains(err.Error(), c.want) || !reflect.DeepEqual(notInList, MenuNotInList{}) {
			t.Errorf("%s: error %v, not in the list %v, want an error with %s", c.name, err, notInList, c.want)
		}
		if after := s.written(); after != before {
			t.Errorf("%s: a row was written", c.name)
			before = after
		}
	}
	both := serviceMenu()
	both.Privileges[0].Name, both.Items[0].Name = "", ""
	if _, err := s.um.MenuSynchronize(context.Background(), &dxlibLog.Log, both); err == nil || !strings.Contains(err.Error(), "number of faults 2") {
		t.Errorf("two faults: %v", err)
	}

	// The database refuses the last write: the writes before it are gone too
	s.exec(`ALTER TABLE user_management.menu_item ADD CONSTRAINT no_approve CHECK (nameid <> 'app-a.approve')`)
	if _, err := s.um.MenuSynchronize(context.Background(), &dxlibLog.Log, serviceMenu()); err == nil || !strings.Contains(err.Error(), "no_approve") {
		t.Errorf("a refused row: %v", err)
	}
	if s.written() != before {
		t.Error("a refused row left the rows before it")
	}
}

// waitForLocks returns when n connections to the database of the test wait for a lock.
func (s *schemaStore) waitForLocks(n string) {
	s.t.Helper()
	const waiting = `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`
	for deadline := time.Now().Add(20 * time.Second); s.text(waiting) != n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("%s connections wait for a lock after 20 s, want %s", s.text(waiting), n)
		}
	}
}

// Two instances of a service start together, and a page changes the menu at the same time: each waits for the one before.
func TestPostgresMenuChangesWaitForEachOther(t *testing.T) {
	s := menuStore(t)
	tx, err := s.d.Connection.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended($1, $2))", s.um.MenuItem.GetFullTableName(), int64(menuLockSeed)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 3)
	for range 2 {
		go func() {
			_, err := s.um.MenuSynchronize(context.Background(), &dxlibLog.Log, serviceMenu())
			done <- err
		}()
	}
	go func() {
		_, err := s.as(1, s.um.MenuItemDelete, map[string]any{"id": int64(3)})
		done <- err
	}()
	s.waitForLocks("3")
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	s.wantMenu("after the three changes", append(append([]string{}, serviceMenuLines...), seededMenu[:4]...)...)
}

// A service that writes the table itself does not take the lock. The unique key then stops the second item.
func TestPostgresMenuItemCreateMeetsAnItemWrittenAtTheSameTime(t *testing.T) {
	s := menuStore(t)
	tx, err := s.d.Connection.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec(`INSERT INTO user_management.menu_item (nameid, name) VALUES ('new', 'Theirs')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.as(1, s.um.MenuItemCreate, map[string]any{"nameid": "new", "name": "Ours"})
		done <- err
	}()
	s.waitForLocks("1")
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "the second item", <-done, http.StatusConflict, ReasonMenuItemNameIdExists)
	s.want("Theirs", `SELECT string_agg(name, ' ') FROM user_management.menu_item WHERE nameid = 'new'`)
}
