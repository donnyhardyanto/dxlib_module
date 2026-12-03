package user_management

import (
	"reflect"
	"testing"

	"github.com/donnyhardyanto/dxlib/utils"
)

func TestDropBuiltInRowFields(t *testing.T) {
	data := utils.JSON{
		"name": "kept", "status": "kept", "fullname": "kept",
		"id": 1, "uid": "x", "is_deleted": false, "created_at": "t", "last_modified_at": "t", "deleted_at": "t",
		"created_by_user_id": "1", "created_by_user_nameid": "a", "last_modified_by_user_id": "1",
		"last_modified_by_user_nameid": "a", "deleted_by_user_id": "1",
	}
	dropped := DropBuiltInRowFields(data)
	want := []string{"created_at", "created_by_user_id", "created_by_user_nameid", "deleted_at", "deleted_by_user_id",
		"id", "is_deleted", "last_modified_at", "last_modified_by_user_id", "last_modified_by_user_nameid", "uid"}
	if !reflect.DeepEqual(dropped, want) {
		t.Errorf("dropped %v, want %v", dropped, want)
	}
	if !reflect.DeepEqual(data, utils.JSON{"name": "kept", "status": "kept", "fullname": "kept"}) {
		t.Errorf("left %v", data)
	}
	if DropBuiltInRowFields(nil) != nil {
		t.Error("nil data")
	}
}
