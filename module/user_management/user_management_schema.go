package user_management

import (
	_ "embed"
	"strings"
	"text/template"

	"github.com/donnyhardyanto/dxlib/databases/models"
	"github.com/donnyhardyanto/dxlib/errors"
)

//go:embed user_management_schema_postgresql.sql
var postgreSQLSchemaText string

var postgreSQLSchemaTemplate = template.Must(template.New("user_management_schema_postgresql.sql").Parse(postgreSQLSchemaText))

// PostgreSQLSchema gives the SQL text that makes the schema user_management with every table and view that Init names,
// and three tables that Init does not name: user_photo, user_photo_file and user_session_detail. The schema is the
// same in every service: a service puts its own tables in a schema of its own.
// Run it in one transaction. It can run again: it changes no row, adds to a table that exists only the column
// ip_address_web_app of user_session_detail when it is not there, and makes the views again. It
// fails when two menu items that are not deleted have the same nameid.
// It is for a database whose user_management tables come from it; it does not bring tables of another origin up to date.
//
// Two settings of um change the text, so set them first (Init sets the first one):
//   - UserPasswordEncryptionKeyDef: v_user_password decrypts with its SessionKey, and the text makes the extension
//     pgcrypto. When it is nil, the service has no passwords: the text needs no extension and user_password stays empty.
//   - UserOrganizationMembershipType: with SINGLE_ORGANIZATION_PER_USER a user has one organization, and a role once.
//     Otherwise a user has each organization once, and a role once in each organization.
//
// Running the text again after a change from SINGLE_ORGANIZATION_PER_USER to MULTIPLE_ORGANIZATION_PER_USER is not
// enough: it leaves the two old unique indexes in place, and they still hold a user to one organization. Drop them in
// the same change:
//
//	DROP INDEX user_management.user_organization_membership_single_key;
//	DROP INDEX user_management.user_role_membership_single_key;
//
// The text makes no rows. The organization with id 1 is the root, whose members reach every organization: make it
// first.
func (um *DxmUserManagement) PostgreSQLSchema() (string, error) {
	var settings struct {
		PasswordSessionKey        string
		SingleOrganizationPerUser bool
	}
	if um.UserPasswordEncryptionKeyDef != nil {
		settings.PasswordSessionKey = um.UserPasswordEncryptionKeyDef.SessionKey
		// The name goes into the text of the view as it is
		if err := models.ValidateSessionConfigKey(settings.PasswordSessionKey); err != nil {
			return "", errors.Wrapf(err, "UserPasswordEncryptionKeyDef.SessionKey %q cannot be used in v_user_password", settings.PasswordSessionKey)
		}
	}
	switch um.UserOrganizationMembershipType {
	case UserOrganizationMembershipTypeSingleOrganizationPerUser:
		settings.SingleOrganizationPerUser = true
	case UserOrganizationMembershipTypeMultipleOrganizationPerUser, "":
	default:
		return "", errors.Errorf("UserOrganizationMembershipType %q is not known: use %s or %s", um.UserOrganizationMembershipType,
			UserOrganizationMembershipTypeSingleOrganizationPerUser, UserOrganizationMembershipTypeMultipleOrganizationPerUser)
	}
	var text strings.Builder
	if err := postgreSQLSchemaTemplate.Execute(&text, settings); err != nil {
		return "", errors.Wrap(err, "cannot fill in user_management_schema_postgresql.sql")
	}
	return text.String(), nil
}
