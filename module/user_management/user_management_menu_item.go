package user_management

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/db"
	"github.com/donnyhardyanto/dxlib/errors"
	dxlibLog "github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
	utilsJson "github.com/donnyhardyanto/dxlib/utils/json"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/rowbool"
)

// The reason codes of the menu handlers.
const (
	ReasonMenuItemNameIdExists   = "MENU_ITEM_NAMEID_EXISTS"
	ReasonMenuItemNameIdFixed    = "MENU_ITEM_NAMEID_FIXED"
	ReasonMenuItemParentFixed    = "MENU_ITEM_PARENT_FIXED"
	ReasonMenuItemParentNotFound = "PARENT_MENU_ITEM_NOT_FOUND"
	ReasonMenuItemHasChildren    = "MENU_ITEM_HAS_CHILDREN"
)

// menuPathSeparator stands between the nameids in composite_nameid, so a nameid cannot hold it.
const menuPathSeparator = "/"

// menuLockSeed is the seed of hashtextextended for the lock of menuTx: a fixed number, so its key is told apart from
// other advisory locks that hash the same text with another seed.
const menuLockSeed = 0x6d656e75 // "menu"

const nothingWasChanged = "nothing was changed; "

// menuChange is one change of the menu: its transaction, and the items that are not deleted as they are in it.
type menuChange struct {
	um   *DxmUserManagement
	aepr *api.DXAPIEndPointRequest // nil when a service calls MenuSynchronize
	dtx  *databases.DXDatabaseTx
	rows []utils.JSON
}

// menuTx runs change in one transaction. A transaction-level advisory lock of PostgreSQL is held from before the first
// read, so that two changes of the menu wait for each other and each one checks what the other one saved.
func (um *DxmUserManagement) menuTx(ctx context.Context, l *dxlibLog.DXLog, aepr *api.DXAPIEndPointRequest, change func(m *menuChange) error) error {
	return databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(ctx, l, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		_, err := dtx.Tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, $2))", um.MenuItem.GetFullTableName(), menuLockSeed)
		if err != nil {
			return errors.Wrapf(err, "cannot lock %s for a change", um.MenuItem.GetFullTableName())
		}
		m := &menuChange{um: um, aepr: aepr, dtx: dtx}
		_, m.rows, err = um.MenuItem.TxDirectSelect(dtx, []string{"id", "uid", "nameid", "composite_nameid", "name", "parent_id", "privilege_id", "level", "item_index"},
			nil, nil, db.DXDatabaseTableFieldsOrderBy{"id": "ASC"}, nil, nil)
		if err != nil {
			return err
		}
		return change(m)
	})
}

// rowNumber is a whole number of a row, 0 for NULL.
func rowNumber(row utils.JSON, column string) int64 {
	n, _ := row[column].(int64)
	return n
}

func rowText(row utils.JSON, column string) string {
	s, _ := row[column].(string)
	return s
}

// rowIsDeleted says whether a row is deleted. A row that was read without is_deleted is not; one whose is_deleted does not
// say true or false is, so that nothing uses it.
func rowIsDeleted(row utils.JSON) bool {
	if _, isThere := row["is_deleted"]; !isThere {
		return false
	}
	deleted, err := rowbool.Read(row, "is_deleted")
	return deleted || err != nil
}

// idOrNull is the value of a column that links to a row; 0 is no link.
func idOrNull(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func isBlank(text string) bool { return strings.TrimSpace(text) == "" }

// find gives the first item with this value, or nil.
func (m *menuChange) find(column string, value any) utils.JSON {
	for _, row := range m.rows {
		if row[column] == value {
			return row
		}
	}
	return nil
}

func (m *menuChange) children(id int64) (children []utils.JSON) {
	for _, row := range m.rows {
		if row["parent_id"] == id {
			children = append(children, row)
		}
	}
	return children
}

// ancestors gives the parent of the row, its parent, and so on. ok is false when they do not end at the top level: they
// form a circle, or one is deleted.
func (m *menuChange) ancestors(row utils.JSON) (ancestors []utils.JSON, ok bool) {
	seen := map[int64]bool{}
	for parentId := rowNumber(row, "parent_id"); parentId != 0; {
		parent := m.find("id", parentId)
		if parent == nil || seen[parentId] {
			return ancestors, false
		}
		seen[parentId] = true
		ancestors = append(ancestors, parent)
		parentId = rowNumber(parent, "parent_id")
	}
	return ancestors, true
}

// path gives composite_nameid and level of the row. It reads the nameids and not the composite_nameid of the parent, which
// can be empty in a row that a service wrote itself. ok is as in ancestors.
func (m *menuChange) path(row utils.JSON) (path string, level int64, ok bool) {
	ancestors, ok := m.ancestors(row)
	names := []string{rowText(row, "nameid")}
	for _, ancestor := range ancestors {
		names = append(names, rowText(ancestor, "nameid"))
	}
	slices.Reverse(names)
	return strings.Join(names, menuPathSeparator), int64(len(ancestors)), ok
}

// insert saves a new item, with its path.
func (m *menuChange) insert(row utils.JSON, operation string) (utils.JSON, error) {
	t := m.um.MenuItem
	if path, level, ok := m.path(row); ok {
		row["composite_nameid"], row["level"] = path, level
	}
	data := maps.Clone(row)
	t.SetInsertAuditFields(m.aepr, data)
	_, returned, err := t.DXRawTable.TxInsert(m.dtx, data, []string{t.FieldNameForRowId, t.FieldNameForRowUid})
	if databases.IsDuplicateKeyError(err) {
		// Written by something that does not take the lock
		return nil, menuNameIdExists(rowText(row, "nameid"), operation)
	}
	if err != nil {
		return nil, err
	}
	id, err := utils.GetInt64FromKV(returned, t.FieldNameForRowId)
	if err != nil {
		return nil, err
	}
	row["id"], row["uid"] = id, returned[t.FieldNameForRowUid]
	m.rows = append(m.rows, row)
	return row, nil
}

// update saves the values that differ from the row. Without a difference it writes nothing.
func (m *menuChange) update(table *tables.DXTable, row, values utils.JSON) error {
	data := utils.JSON{}
	for column, value := range values {
		if row[column] != value {
			data[column] = value
		}
	}
	if len(data) == 0 {
		return nil
	}
	maps.Copy(row, data)
	table.SetUpdateAuditFields(m.aepr, data)
	_, err := table.DXRawTable.TxUpdateById(m.dtx, rowNumber(row, "id"), data)
	return err
}

// updatePaths saves composite_nameid and level of the item and of each item below it. An item below a circle or below a
// deleted item has no path and keeps what it has.
func (m *menuChange) updatePaths(row utils.JSON) error {
	path, level, ok := m.path(row)
	if !ok {
		return nil
	}
	if err := m.update(m.um.MenuItem, row, utils.JSON{"composite_nameid": path, "level": level}); err != nil {
		return err
	}
	for _, child := range m.children(rowNumber(row, "id")) {
		if err := m.updatePaths(child); err != nil {
			return err
		}
	}
	return nil
}

func menuNameIdExists(nameId, operation string) error {
	return api.NewAPIError(http.StatusConflict, ReasonMenuItemNameIdExists, operation,
		errors.Errorf("there is a menu item with the nameid %q", nameId), nothingWasChanged+"choose another nameid, or edit the item that exists")
}

func menuBadRequest(reason, operation, next, format string, args ...any) error {
	return api.NewAPIError(http.StatusBadRequest, reason, operation, errors.Errorf(format, args...), nothingWasChanged+next)
}

// link reads the link name of the fields, sent as <name>_id or <name>_uid; a null is no link and gives 0. sent is false
// when neither is there. A row that is deleted or does not exist is refused with a 422 and the reason. Only the row that
// the item links to now (current) passes when it is deleted, so that a client can send back what it read.
func (m *menuChange) link(table *tables.DXTable, fields utils.JSON, name string, current int64, reason, operation string) (id int64, sent bool, err error) {
	column := "id"
	value, sent := fields[name+"_id"]
	if byUid, uidSent := fields[name+"_uid"]; uidSent {
		if sent {
			return 0, false, menuBadRequest("FIELD_SENT_TWICE", operation, "send one of them", "both %s_id and %s_uid are sent", name, name)
		}
		column, value, sent = "uid", byUid, true
	}
	if value == nil {
		return 0, sent, nil
	}
	ok := false
	if column == "id" {
		value, ok = int64FromJSONNumber(value)
	} else {
		value, ok = value.(string)
	}
	if !ok {
		return 0, false, menuBadRequest("INVALID_ID", operation, "send an id as a whole number and a uid as a text",
			"%s_%s is not valid: %v", name, column, fields[name+"_"+column])
	}
	_, row, err := table.DXRawTable.TxDirectSelectOne(m.dtx, []string{"id", "is_deleted"}, utils.JSON{column: value}, nil, nil, nil)
	if err != nil {
		return 0, false, err
	}
	id = rowNumber(row, "id")
	if row == nil || rowIsDeleted(row) && id != current {
		return 0, false, api.NewAPIError(http.StatusUnprocessableEntity, reason, operation,
			errors.Errorf("the %s with the %s %v is deleted or does not exist", name, column, value), nothingWasChanged+"send a "+name+" that exists")
	}
	return id, true, nil
}

func menuItemIndex(fields utils.JSON, operation string) (index int64, sent bool, err error) {
	value, sent := fields["item_index"]
	if !sent {
		return 0, false, nil
	}
	index, ok := int64FromJSONNumber(value)
	if !ok {
		return 0, false, menuBadRequest("INVALID_ITEM_INDEX", operation, "send item_index as a whole number", "item_index is not a whole number: %v", value)
	}
	return index, true, nil
}

// MenuItemCreate makes a menu item. Parameters: nameid and name, and as an option parent_id or parent_uid (without one the
// item is at the top level), privilege_id or privilege_uid (without one it shows only when an item below it shows) and
// item_index (its place under the parent, 0 without it). It answers with the uid.
//
// The nameid is the only one in the database and never changes. Put the name of the app in front, as in the nameid of a
// privilege.
func (um *DxmUserManagement) MenuItemCreate(aepr *api.DXAPIEndPointRequest) error {
	const operation = "creating a menu item"
	nameId, _ := parameterValue[string](aepr, "nameid")
	if isBlank(nameId) {
		return menuBadRequest("NAMEID_MISSING", operation, "send a nameid", "the nameid is missing or empty")
	}
	if strings.Contains(nameId, menuPathSeparator) {
		return menuBadRequest("INVALID_NAMEID", operation, "send a nameid without it",
			"the nameid %q has a %q, which stands between the nameids of a path", nameId, menuPathSeparator)
	}
	name, _ := parameterValue[string](aepr, "name")
	if isBlank(name) {
		return menuBadRequest("NAME_MISSING", operation, "send a name", "the name is missing or empty")
	}
	fields := utils.JSON{}
	for _, field := range []string{"parent_id", "parent_uid", "privilege_id", "privilege_uid", "item_index"} {
		if value, ok := parameterValue[any](aepr, field); ok {
			fields[field] = value
		}
	}
	index, _, err := menuItemIndex(fields, operation)
	if err != nil {
		return err
	}
	t := um.MenuItem
	var uid any
	err = um.menuTx(aepr.Context, &aepr.Log, aepr, func(m *menuChange) error {
		parentId, _, err := m.link(t, fields, "parent", 0, ReasonMenuItemParentNotFound, operation)
		if err != nil {
			return err
		}
		privilegeId, _, err := m.link(um.Privilege, fields, "privilege", 0, "PRIVILEGE_NOT_FOUND", operation)
		if err != nil {
			return err
		}
		if m.find("nameid", nameId) != nil {
			return menuNameIdExists(nameId, operation)
		}
		row, err := m.insert(utils.JSON{
			"nameid": nameId, "name": name, "parent_id": idOrNull(parentId), "privilege_id": idOrNull(privilegeId), "item_index": index,
		}, operation)
		if err != nil {
			return err
		}
		uid = row["uid"]
		return nil
	})
	if err != nil {
		return err
	}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, utilsJson.Encapsulate(t.ResponseEnvelopeObjectName, utils.JSON{t.FieldNameForRowUid: uid}))
	return nil
}

// MenuItemEdit changes the item with the parameter id. The parameter new has the new values: name, privilege_id or
// privilege_uid (null: no privilege) and item_index. A nameid or a parent in it must be the one that the item has;
// MenuItemMove changes the parent. Other fields are ignored. It answers with the saved item.
//
// A session that is open shows a change of the menu after its next reload, which a change of the rights of its user makes,
// or after a new sign-in.
func (um *DxmUserManagement) MenuItemEdit(aepr *api.DXAPIEndPointRequest) error {
	return um.menuItemEdit(aepr, um.MenuItem.FieldNameForRowId)
}

// MenuItemEditByUid is MenuItemEdit for the item with the parameter uid.
func (um *DxmUserManagement) MenuItemEditByUid(aepr *api.DXAPIEndPointRequest) error {
	return um.menuItemEdit(aepr, um.MenuItem.FieldNameForRowUid)
}

func (um *DxmUserManagement) menuItemEdit(aepr *api.DXAPIEndPointRequest, key string) error {
	const operation = "editing a menu item"
	return um.changeMenuItem(aepr, key, operation, func(m *menuChange, row, fields utils.JSON) error {
		if nameId, sent := fields["nameid"]; sent && nameId != row["nameid"] {
			return menuBadRequest(ReasonMenuItemNameIdFixed, operation, "leave the nameid out, or make a new item",
				"the nameid %q of a menu item cannot change", row["nameid"])
		}
		current := rowNumber(row, "parent_id")
		parentId, sent, err := m.link(um.MenuItem, fields, "parent", current, ReasonMenuItemParentNotFound, operation)
		if err != nil {
			return err
		}
		if sent && parentId != current {
			return menuBadRequest(ReasonMenuItemParentFixed, operation, "leave the parent out and move the item",
				"an edit does not change the parent of a menu item")
		}
		values := utils.JSON{}
		if value, sent := fields["name"]; sent {
			name, _ := value.(string)
			if isBlank(name) {
				return menuBadRequest("NAME_MISSING", operation, "send a name, or leave the field out", "the name is empty or not a text")
			}
			values["name"] = name
		}
		privilegeId, sent, err := m.link(um.Privilege, fields, "privilege", rowNumber(row, "privilege_id"), "PRIVILEGE_NOT_FOUND", operation)
		if err != nil {
			return err
		}
		if sent {
			values["privilege_id"] = idOrNull(privilegeId)
		}
		index, sent, err := menuItemIndex(fields, operation)
		if err != nil {
			return err
		}
		if sent {
			values["item_index"] = index
		}
		return m.update(um.MenuItem, row, values)
	})
}

// MenuItemMove gives the item with the parameter id another parent; the items below it go with it. The parameter new has
// parent_id or parent_uid (null: the top level) and, as an option, item_index, its place there. A parent that is the item
// itself or below it is refused. Other fields are ignored. It answers with the saved item.
func (um *DxmUserManagement) MenuItemMove(aepr *api.DXAPIEndPointRequest) error {
	return um.menuItemMove(aepr, um.MenuItem.FieldNameForRowId)
}

// MenuItemMoveByUid is MenuItemMove for the item with the parameter uid.
func (um *DxmUserManagement) MenuItemMoveByUid(aepr *api.DXAPIEndPointRequest) error {
	return um.menuItemMove(aepr, um.MenuItem.FieldNameForRowUid)
}

func (um *DxmUserManagement) menuItemMove(aepr *api.DXAPIEndPointRequest, key string) error {
	const operation = "moving a menu item"
	return um.changeMenuItem(aepr, key, operation, func(m *menuChange, row, fields utils.JSON) error {
		current := rowNumber(row, "parent_id")
		parentId, sent, err := m.link(um.MenuItem, fields, "parent", current, ReasonMenuItemParentNotFound, operation)
		if err != nil {
			return err
		}
		if !sent {
			return menuBadRequest("PARENT_MISSING", operation, "send parent_id or parent_uid in new, null for the top level", "new has no parent")
		}
		values := utils.JSON{"parent_id": idOrNull(parentId)}
		if parentId != current {
			above, _ := m.ancestors(values)
			if slices.ContainsFunc(above, func(a utils.JSON) bool { return a["id"] == row["id"] }) {
				return menuBadRequest("CIRCULAR_REFERENCE", operation, "send a parent that is not the item and not below it",
					"the new parent is the item itself or below it")
			}
		}
		index, sent, err := menuItemIndex(fields, operation)
		if err != nil {
			return err
		}
		if sent {
			values["item_index"] = index
		}
		if err = m.update(um.MenuItem, row, values); err != nil {
			return err
		}
		return m.updatePaths(row)
	})
}

// changeMenuItem runs change for the item that the parameter key names, with the fields of the parameter new, and answers
// with the saved item.
func (um *DxmUserManagement) changeMenuItem(aepr *api.DXAPIEndPointRequest, key, operation string, change func(m *menuChange, row, fields utils.JSON) error) error {
	fields, ok := parameterValue[utils.JSON](aepr, "new")
	if !ok {
		return menuBadRequest("PARAMETER_NEW_REQUIRED", operation, "send the new values in new", "the parameter new is missing")
	}
	err := useColumnNames(aepr, fields, "nameid", "name", "parent_id", "parent_uid", "privilege_id", "privilege_uid", "item_index")
	if err != nil {
		return err
	}
	t := um.MenuItem
	var saved utils.JSON
	err = um.menuTx(aepr.Context, &aepr.Log, aepr, func(m *menuChange) error {
		row, err := m.itemOfRequest(key, operation)
		if err != nil {
			return err
		}
		if err = change(m, row, fields); err != nil {
			return err
		}
		_, saved, err = t.TxShouldGetById(m.dtx, rowNumber(row, "id"))
		return err
	})
	if err != nil {
		return err
	}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, utilsJson.Encapsulate(t.ResponseEnvelopeObjectName, utils.JSON{t.ResultObjectName: saved}))
	return nil
}

// itemOfRequest is the item that the parameter key (id or uid) names. One that is deleted or does not exist is a 404.
func (m *menuChange) itemOfRequest(key, operation string) (utils.JSON, error) {
	value, ok := parameterValue[any](m.aepr, key)
	if ok {
		if row := m.find(key, value); row != nil {
			return row, nil
		}
	}
	return nil, api.NewAPIError(http.StatusNotFound, "RECORD_NOT_FOUND", operation,
		errors.Errorf("the menu item with the %s %v is deleted or does not exist", key, value), nothingWasChanged+"send the "+key+" of a menu item that exists")
}

// MenuItemDelete marks the item with the parameter id as deleted. An item that has items below it is refused with a 409.
// MenuItem.RequestSoftDelete does not check this.
func (um *DxmUserManagement) MenuItemDelete(aepr *api.DXAPIEndPointRequest) error {
	return um.menuItemDelete(aepr, um.MenuItem.FieldNameForRowId)
}

// MenuItemDeleteByUid is MenuItemDelete for the item with the parameter uid.
func (um *DxmUserManagement) MenuItemDeleteByUid(aepr *api.DXAPIEndPointRequest) error {
	return um.menuItemDelete(aepr, um.MenuItem.FieldNameForRowUid)
}

func (um *DxmUserManagement) menuItemDelete(aepr *api.DXAPIEndPointRequest, key string) error {
	const operation = "deleting a menu item"
	t := um.MenuItem
	err := um.menuTx(aepr.Context, &aepr.Log, aepr, func(m *menuChange) error {
		row, err := m.itemOfRequest(key, operation)
		if err != nil {
			return err
		}
		id := rowNumber(row, "id")
		if children := m.children(id); len(children) > 0 {
			return api.NewAPIError(http.StatusConflict, ReasonMenuItemHasChildren, operation,
				errors.Errorf("the number of items below the menu item %q is %d", row["nameid"], len(children)),
				nothingWasChanged+"delete or move the items below it first")
		}
		// is_deleted comes after the audit fields, which drop it from data
		data := utils.JSON{}
		t.SetUpdateAuditFields(aepr, data)
		data["is_deleted"] = true
		_, err = t.DXRawTable.TxUpdateById(m.dtx, id, data)
		return err
	})
	if err != nil {
		return err
	}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, nil)
	return nil
}

// MenuItemList answers with all menu items that are not deleted, whatever the rights of the caller, in the order of the
// menu: each item is followed by the items below it. Items that no menu shows, because a parent is deleted or their
// parents form a circle, come last. The answer has the form of MenuItem.RequestSearchPagingList, as one page.
func (um *DxmUserManagement) MenuItemList(aepr *api.DXAPIEndPointRequest) error {
	rowsInfo, rows, err := um.MenuItem.Select(aepr.Context, &aepr.Log, nil, nil, nil, db.DXDatabaseTableFieldsOrderBy{"id": "ASC"}, nil, nil)
	if err != nil {
		return err
	}
	below := map[int64][]utils.JSON{} // 0 has the top level
	for _, row := range rows {
		parentId := rowNumber(row, "parent_id")
		below[parentId] = append(below[parentId], row)
	}
	list := make([]utils.JSON, 0, len(rows)) // never nil, which JSON writes as null
	listed := map[int64]bool{}
	var add func(level []utils.JSON)
	add = func(level []utils.JSON) {
		slices.SortStableFunc(level, func(a, b utils.JSON) int {
			return cmp.Compare(rowNumber(a, "item_index"), rowNumber(b, "item_index"))
		})
		for _, row := range level {
			id := rowNumber(row, "id")
			listed[id] = true
			list = append(list, row)
			add(below[id])
		}
	}
	add(below[0])
	for _, row := range rows {
		if !listed[rowNumber(row, "id")] {
			list = append(list, row)
		}
	}
	result := tables.PagingResult{Rows: list, TotalRows: int64(len(list)), TotalPages: 1, RowsInfo: rowsInfo}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, result.ToResponseJSON())
	return nil
}

// PrivilegeDefinition is a privilege in the list of a service.
type PrivilegeDefinition struct {
	NameId      string
	Name        string
	Description string
}

// MenuItemDefinition is a menu item in the list of a service, with the items below it.
type MenuItemDefinition struct {
	NameId string
	Name   string
	// PrivilegeNameId is the privilege that shows the item: one of the list, or one that is in the database. An item
	// without one shows only when an item below it shows.
	PrivilegeNameId string
	// ItemIndex is the place of the item under its parent. 0 stands for its position in the list, from 1.
	ItemIndex int64
	Items     []MenuItemDefinition
}

// MenuDefinition is the list of a service for MenuSynchronize.
type MenuDefinition struct {
	Privileges []PrivilegeDefinition
	Items      []MenuItemDefinition
	// NameIdPrefix limits what MenuSynchronize names as not in the list to nameids that start with it, for example
	// "app-a.". Set it when more than one service has a menu in the database. It does not limit what the list can hold.
	NameIdPrefix string
}

// MenuNotInList has the nameids that are in the database and not in the list of the service, sorted.
type MenuNotInList struct {
	MenuItems  []string
	Privileges []string
}

// MenuSynchronize writes the privileges and the menu items of a service that are missing or different in the database, in
// one transaction. A service calls it at its start. It can run again, and writes nothing when nothing differs; two
// services that call it at the same time wait for each other.
//
// The list wins: a listed item that a user changed, moved or deleted is again as in the list (a deleted one as a new row).
// An item or a privilege that is not in the list stays, and notInList names it; when a listed item above it moves, it goes
// along. MenuSynchronize deletes nothing, and gives no privilege to a role.
//
// It returns an error and writes nothing when the list has a fault (an empty or double nameid, an empty name, a "/" in the
// nameid of an item), when an item names a privilege that is not there, when a listed privilege is marked as deleted (the
// roles that had it would get it back), and when the nameid of a listed item is in the database two times. The error names
// each fault.
func (um *DxmUserManagement) MenuSynchronize(ctx context.Context, l *dxlibLog.DXLog, definition MenuDefinition) (notInList MenuNotInList, err error) {
	listed, err := definition.check()
	if err != nil {
		return MenuNotInList{}, err
	}
	err = um.menuTx(ctx, l, nil, func(m *menuChange) error {
		_, rows, err := um.Privilege.DXRawTable.TxDirectSelect(m.dtx, []string{"id", "nameid", "name", "description", "is_deleted"}, nil, nil, nil, nil, nil)
		if err != nil {
			return err
		}
		privileges := map[string]utils.JSON{}
		for _, row := range rows {
			privileges[rowText(row, "nameid")] = row
		}
		if err = m.checkDefinition(listed, privileges); err != nil {
			return err
		}
		if err = m.writePrivileges(definition.Privileges, privileges); err != nil {
			return err
		}
		if err = m.writeItems(definition.Items, 0, privileges); err != nil {
			return err
		}
		for _, item := range definition.Items {
			if err = m.updatePaths(m.find("nameid", item.NameId)); err != nil {
				return err
			}
		}
		notInList = m.notInList(definition.NameIdPrefix, listed, privileges)
		return nil
	})
	if err != nil {
		return MenuNotInList{}, errors.Wrap(err, "the menu of the service is not written")
	}
	return notInList, nil
}

// menuListed has the nameids of a list. An item has the nameid of its privilege, or "".
type menuListed struct {
	privileges map[string]bool
	items      map[string]string
}

// check finds the faults that are in the list itself.
func (d MenuDefinition) check() (menuListed, error) {
	listed := menuListed{privileges: map[string]bool{}, items: map[string]string{}}
	var faults []string
	fault := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	for _, privilege := range d.Privileges {
		switch {
		case isBlank(privilege.NameId):
			fault("a privilege with the name %q has no nameid", privilege.Name)
		case listed.privileges[privilege.NameId]:
			fault("the privilege %q is in the list two times", privilege.NameId)
		case isBlank(privilege.Name):
			fault("the privilege %q has no name", privilege.NameId)
		}
		listed.privileges[privilege.NameId] = true
	}
	var checkItems func(items []MenuItemDefinition)
	checkItems = func(items []MenuItemDefinition) {
		for _, item := range items {
			_, twice := listed.items[item.NameId]
			switch {
			case isBlank(item.NameId):
				fault("a menu item with the name %q has no nameid", item.Name)
			case strings.Contains(item.NameId, menuPathSeparator):
				fault("the nameid of the menu item %q has a %q", item.NameId, menuPathSeparator)
			case twice:
				fault("the menu item %q is in the list two times", item.NameId)
			case isBlank(item.Name):
				fault("the menu item %q has no name", item.NameId)
			}
			listed.items[item.NameId] = item.PrivilegeNameId
			checkItems(item.Items)
		}
	}
	checkItems(d.Items)
	return listed, menuFaults(faults)
}

func menuFaults(faults []string) error {
	if len(faults) == 0 {
		return nil
	}
	return errors.Errorf("nothing is written; correct the list or the database, number of faults %d: %s", len(faults), strings.Join(faults, "; "))
}

// checkDefinition finds what stops the list in this database, before anything is written.
func (m *menuChange) checkDefinition(listed menuListed, privileges map[string]utils.JSON) error {
	var faults []string
	for _, nameId := range slices.Sorted(maps.Keys(listed.privileges)) {
		if rowIsDeleted(privileges[nameId]) {
			faults = append(faults, fmt.Sprintf("the privilege %q is marked as deleted", nameId))
		}
	}
	live := map[string]int{}
	for _, row := range m.rows {
		live[rowText(row, "nameid")]++
	}
	for _, nameId := range slices.Sorted(maps.Keys(listed.items)) {
		privilege := listed.items[nameId]
		if privilege != "" && !listed.privileges[privilege] && (privileges[privilege] == nil || rowIsDeleted(privileges[privilege])) {
			faults = append(faults, fmt.Sprintf("the menu item %q names the privilege %q, which is deleted or does not exist", nameId, privilege))
		}
		if live[nameId] > 1 {
			faults = append(faults, fmt.Sprintf("the database has %d menu items with the nameid %q", live[nameId], nameId))
		}
	}
	return menuFaults(faults)
}

// writePrivileges writes the listed privileges, and adds the new ones to privileges.
func (m *menuChange) writePrivileges(definitions []PrivilegeDefinition, privileges map[string]utils.JSON) error {
	t := m.um.Privilege
	for _, definition := range definitions {
		values := utils.JSON{"name": definition.Name, "description": definition.Description}
		if row := privileges[definition.NameId]; row != nil {
			row["description"] = rowText(row, "description") // NULL is the same as no description
			if err := m.update(t, row, values); err != nil {
				return err
			}
			continue
		}
		values["nameid"] = definition.NameId
		t.SetInsertAuditFields(nil, values)
		id, err := t.DXRawTable.TxInsertReturningId(m.dtx, values)
		if err != nil {
			return err
		}
		privileges[definition.NameId] = utils.JSON{"id": id}
	}
	return nil
}

// writeItems writes one level of the list and the levels below it.
func (m *menuChange) writeItems(definitions []MenuItemDefinition, parentId int64, privileges map[string]utils.JSON) error {
	for i, definition := range definitions {
		values := utils.JSON{
			"name":         definition.Name,
			"parent_id":    idOrNull(parentId),
			"privilege_id": idOrNull(rowNumber(privileges[definition.PrivilegeNameId], "id")),
			"item_index":   cmp.Or(definition.ItemIndex, int64(i+1)),
		}
		row := m.find("nameid", definition.NameId)
		var err error
		if row == nil {
			values["nameid"] = definition.NameId
			row, err = m.insert(values, "writing the menu of a service")
		} else {
			err = m.update(m.um.MenuItem, row, values)
		}
		if err != nil {
			return err
		}
		if err = m.writeItems(definition.Items, rowNumber(row, "id"), privileges); err != nil {
			return err
		}
	}
	return nil
}

func (m *menuChange) notInList(prefix string, listed menuListed, privileges map[string]utils.JSON) (n MenuNotInList) {
	for _, row := range m.rows {
		nameId := rowText(row, "nameid")
		if _, ok := listed.items[nameId]; !ok && strings.HasPrefix(nameId, prefix) {
			n.MenuItems = append(n.MenuItems, nameId)
		}
	}
	slices.Sort(n.MenuItems)
	for _, nameId := range slices.Sorted(maps.Keys(privileges)) {
		if !listed.privileges[nameId] && !rowIsDeleted(privileges[nameId]) && strings.HasPrefix(nameId, prefix) {
			n.Privileges = append(n.Privileges, nameId)
		}
	}
	return n
}
