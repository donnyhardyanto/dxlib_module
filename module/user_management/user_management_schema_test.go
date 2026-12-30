package user_management

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/tables"
)

const testPasswordSessionKey = "app.user_password_key"

// schemaTable is one table of DxmUserManagement as Init describes it.
type schemaTable struct {
	field string
	raw   *tables.DXRawTable
}

// schemaTables finds every table of um by its type, so a table that is added to Init later is found too.
func schemaTables(um *DxmUserManagement) (found []schemaTable) {
	v := reflect.ValueOf(um).Elem()
	for i := range v.NumField() {
		if !v.Type().Field(i).IsExported() {
			continue
		}
		switch table := v.Field(i).Interface().(type) {
		case *tables.DXTable:
			if table != nil {
				found = append(found, schemaTable{v.Type().Field(i).Name, &table.DXRawTable})
			}
		case *tables.DXRawTable:
			if table != nil {
				found = append(found, schemaTable{v.Type().Field(i).Name, table})
			}
		}
	}
	return found
}

// notMadeBy gives the tables and views that Init names and text does not make.
func notMadeBy(um *DxmUserManagement, text string) (missing []string) {
	for _, table := range schemaTables(um) {
		for _, name := range []string{table.raw.TableNameDirect, table.raw.ListViewNameId} {
			made := regexp.MustCompile(`(?m)^CREATE (TABLE IF NOT EXISTS|OR REPLACE VIEW) ` + regexp.QuoteMeta(name) + ` `)
			if !made.MatchString(text) && !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
		}
	}
	return missing
}

func initializedUserManagement(key *databases.EncryptionKeyDef, membershipType UserOrganizationMembershipType) *DxmUserManagement {
	um := &DxmUserManagement{UserOrganizationMembershipType: membershipType}
	um.Init("user-management-schema-test", key)
	return um
}

func postgreSQLSchema(t *testing.T, um *DxmUserManagement) string {
	t.Helper()
	text, err := um.PostgreSQLSchema()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestPostgreSQLSchemaMakesEveryTableAndViewOfInit(t *testing.T) {
	um := initializedUserManagement(&databases.EncryptionKeyDef{SessionKey: testPasswordSessionKey}, "")
	if n := len(schemaTables(um)); n != 15 {
		t.Errorf("Init makes %d tables, want 15: change this number with Init", n)
	}
	text := postgreSQLSchema(t, um)
	if missing := notMadeBy(um, text); len(missing) != 0 {
		t.Errorf("user_management_schema_postgresql.sql does not make %q", missing)
	}

	// The check itself finds a name that the file does not make
	um.Role.TableNameDirect = "user_management.role_of_tomorrow"
	um.User.ListViewNameId = "user_management.v_user_of_tomorrow"
	missing := notMadeBy(um, text)
	slices.Sort(missing)
	if want := []string{"user_management.role_of_tomorrow", "user_management.v_user_of_tomorrow"}; !slices.Equal(missing, want) {
		t.Errorf("found %q as missing, want %q", missing, want)
	}
}

func TestPostgreSQLSchemaWithoutAPasswordKeyNeedsNoExtension(t *testing.T) {
	text := postgreSQLSchema(t, initializedUserManagement(nil, ""))
	for _, unwanted := range []string{"CREATE EXTENSION", "pgp_sym_decrypt", "{{"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("the text holds %q", unwanted)
		}
	}
}

func TestPostgreSQLSchemaRefusesWrongSettings(t *testing.T) {
	for name, c := range map[string]struct {
		um   *DxmUserManagement
		want string
	}{
		"session key":     {&DxmUserManagement{UserPasswordEncryptionKeyDef: &databases.EncryptionKeyDef{SessionKey: "app.key', true)); DROP TABLE x; --"}}, "SessionKey"},
		"membership type": {&DxmUserManagement{UserOrganizationMembershipType: "SOME"}, `"SOME" is not known`},
	} {
		t.Run(name, func(t *testing.T) {
			if text, err := c.um.PostgreSQLSchema(); err == nil || !strings.Contains(err.Error(), c.want) || text != "" {
				t.Errorf("error %v and %d bytes of text, want an error with %q and no text", err, len(text), c.want)
			}
		})
	}
}

// The unique keys that dxlib checks for the two membership tables are the ones the database has, whether the type is set
// before Init or after it.
func TestMembershipUniqueKeysFollowTheMembershipType(t *testing.T) {
	const single, multiple = UserOrganizationMembershipTypeSingleOrganizationPerUser, UserOrganizationMembershipTypeMultipleOrganizationPerUser
	changed := func(from, to UserOrganizationMembershipType) *DxmUserManagement {
		um := initializedUserManagement(nil, from)
		um.SetUserOrganizationMembershipType(to)
		return um
	}
	early := &DxmUserManagement{}
	early.SetUserOrganizationMembershipType(single)
	early.Init("user-management-schema-test", nil)

	singleKeys := [2][][]string{{{"user_id"}}, {{"user_id", "role_id"}}}
	multipleKeys := [2][][]string{{{"user_id", "organization_id"}}, {{"user_id", "organization_id", "role_id"}}}
	for name, c := range map[string]struct {
		um   *DxmUserManagement
		want [2][][]string
	}{
		"empty":                    {initializedUserManagement(nil, ""), multipleKeys},
		"multiple":                 {initializedUserManagement(nil, multiple), multipleKeys},
		"single":                   {initializedUserManagement(nil, single), singleKeys},
		"single by method, before": {early, singleKeys},
		"single after Init":        {changed(multiple, single), singleKeys},
		"multiple after Init":      {changed(single, multiple), multipleKeys},
	} {
		t.Run(name, func(t *testing.T) {
			got := [2][][]string{c.um.UserOrganizationMembership.ValidationUniqueFieldNameGroups, c.um.UserRoleMembership.ValidationUniqueFieldNameGroups}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("keys %v, want %v", got, c.want)
			}
			text := postgreSQLSchema(t, c.um)
			for i, table := range []*tables.DXTable{c.um.UserOrganizationMembership, c.um.UserRoleMembership} {
				index := "ON " + table.TableNameDirect + " (" + strings.Join(c.want[i][0], ", ") + ") WHERE NOT is_deleted;"
				if !strings.Contains(text, index) {
					t.Errorf("the text has no unique index %q", index)
				}
			}
			if n := strings.Count(text, "_membership_single_key\n") + strings.Count(text, "_membership_multiple_key\n"); n != 2 {
				t.Errorf("the text makes %d unique indexes for the two membership tables, want 2", n)
			}
		})
	}
}
