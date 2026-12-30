package self

import (
	"net/http"
	"strings"
	"testing"
)

// BUG-085: a database without a boolean type gives is_deleted as a number or a text. The organization is deleted then
// too, also when its status still says ACTIVE.
func TestADeletedOrganizationForEachTypeOfABoolean(t *testing.T) {
	for _, c := range []struct {
		column    string
		isDeleted bool
	}{
		{"boolean DEFAULT true", true},
		{"boolean DEFAULT false", false},
		{"boolean", false}, // NULL
		{"bigint DEFAULT 1", true},
		{"bigint DEFAULT 0", false},
		{"text DEFAULT '1'", true},
		{"text DEFAULT '0'", false},
	} {
		t.Run(c.column, func(t *testing.T) {
			newPrivilegeRefresh(t, "'en'")
			execSQL(t, "ALTER TABLE %s.organization DROP COLUMN is_deleted")
			execSQL(t, "ALTER TABLE %s.organization ADD is_deleted "+c.column)
			aepr, _ := signedInRequest()
			_, organization, ended, step, err := currentUserAndOrganization(aepr, refreshTestUserId, 3)
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			if !c.isDeleted {
				if ended != nil || organization == nil {
					t.Errorf("ended %+v, organization %v, want the organization", ended, organization)
				}
				return
			}
			if ended == nil || ended.status != http.StatusForbidden || ended.reason != "ORGANIZATION_DELETED" {
				t.Errorf("ended %+v, want 403 ORGANIZATION_DELETED", ended)
			}
		})
	}
}

// A request is refused when the row does not say whether the organization is deleted, and the error names the column.
func TestADeletedMarkOfAnOrganizationThatCannotBeRead(t *testing.T) {
	s, _ := newPrivilegeRefresh(t, "'en'")
	execSQL(t, "ALTER TABLE %s.organization DROP COLUMN is_deleted")
	execSQL(t, "ALTER TABLE %s.organization ADD is_deleted text DEFAULT 'unknown'")
	aepr, rec := signedInRequest(refreshTestKept)
	err := s.MiddlewareUserLoggedAndPrivilegeCheck(aepr)
	if err == nil || !strings.Contains(err.Error(), "is_deleted") {
		t.Errorf("the error does not name the column: %v", err)
	}
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "SESSION_REFRESH_FAILED") {
		t.Errorf("status %d, answer %s, want 503 SESSION_REFRESH_FAILED", rec.Code, rec.Body.String())
	}
}

// Without the column, only the status says that an organization is deleted.
func TestAnOrganizationWithoutADeletedMark(t *testing.T) {
	newPrivilegeRefresh(t, "'en'")
	execSQL(t, "ALTER TABLE %s.organization DROP COLUMN is_deleted")
	aepr, _ := signedInRequest()
	_, organization, ended, step, err := currentUserAndOrganization(aepr, refreshTestUserId, 3)
	if err != nil || ended != nil || organization == nil {
		t.Errorf("error %v at %q, ended %+v, organization %v, want the organization", err, step, ended, organization)
	}
}
