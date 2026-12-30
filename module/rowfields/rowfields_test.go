package rowfields

import (
	"reflect"
	"testing"
)

func TestIsBuiltInIgnoresCase(t *testing.T) {
	for _, name := range []string{"id", "UID", "Is_Deleted", "CREATED_AT", "Last_Modified_By_User_Nameid", "deleted_by_user_id",
		"organization.is_deleted", "Organization.UID", "user_management.user.created_by_user_id"} {
		if !IsBuiltIn(name) {
			t.Errorf("%s: not built in", name)
		}
	}
	for _, name := range []string{"name", "nameid", "uid_hint", "created", "ID_card", "organization.name", "id.name", "deleted_rows.name"} {
		if IsBuiltIn(name) {
			t.Errorf("%s: built in", name)
		}
	}
}

func TestDrop(t *testing.T) {
	data := map[string]any{"name": "kept", "IS_DELETED": true, "Uid": "x", "app.id": 1}
	if got := Drop(data); !reflect.DeepEqual(got, []string{"IS_DELETED", "Uid", "app.id"}) {
		t.Errorf("dropped %v", got)
	}
	if !reflect.DeepEqual(data, map[string]any{"name": "kept"}) {
		t.Errorf("left %v", data)
	}
	if Drop(nil) != nil {
		t.Error("nil data")
	}
}
