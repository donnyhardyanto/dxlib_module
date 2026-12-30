package user_management

// Runs against a real PostgreSQL, as tools/test-postgres.sh starts one; skipped without it.

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/tealeg/xlsx"
)

// A user from a file gets a role, so the hook of a new role membership runs, with the row in the transaction, as it does
// for a user from UserCreateV2.
func TestPostgresBulkUserRunsTheRoleMembershipHook(t *testing.T) {
	s := newSchemaStore(t, passwordKey(t), "")
	s.fill()
	const file = "loginid;email;fullname;phonenumber;organization_id;role_id\n" +
		"ana;ana@example.com;Ana;0800;2;2\n" +
		"budi;budi@example.com;Budi;0800;1;1\n"
	var got []string
	var result error
	s.um.OnUserRoleMembershipAfterCreate = func(aepr *api.DXAPIEndPointRequest, dtx *databases.DXDatabaseTx, membership utils.JSON, organizationId int64) error {
		if aepr == nil {
			t.Error("the hook gets no request")
		}
		var loginId string
		if err := dtx.Tx.QueryRowContext(dtx.Ctx, `SELECT u.loginid FROM user_management.user_role_membership m
			JOIN user_management.user u ON u.id = m.user_id WHERE m.id = $1`, membership["id"]).Scan(&loginId); err != nil {
			t.Errorf("the hook does not see the membership %v: %v", membership, err)
		}
		got = append(got, fmt.Sprintf("%s: role %v in %v, organization %d", loginId, membership["role_id"], membership["organization_id"], organizationId))
		return result
	}
	if status, body, err := s.sendFile(s.um.UserCreateBulk, "text/csv", []byte(file)); status != http.StatusOK {
		t.Errorf("answer %d %s, error %v, want 200", status, body, err)
	}
	if want := "[ana: role 2 in 2, organization 2 budi: role 1 in 1, organization 1]"; fmt.Sprint(got) != want {
		t.Errorf("the hook got %v, want %s", got, want)
	}

	// An error of the hook stops the line, and nothing of its user is saved
	result = errors.New("the side table refuses it")
	status, body, _ := s.sendFile(s.um.UserCreateBulk, "text/csv", []byte(
		"loginid;email;fullname;phonenumber;organization_id;role_id\ncitra;citra@example.com;Citra;0800;2;2\n"))
	if status != http.StatusUnprocessableEntity {
		t.Errorf("an error of the hook: answer %d %s, want 422", status, body)
	}
	s.want("0", `SELECT count(*) FROM user_management.user WHERE loginid = 'citra'`)

	// An answer that the hook writes itself stays, as in UserCreateV2
	s.um.OnUserRoleMembershipAfterCreate = func(aepr *api.DXAPIEndPointRequest, _ *databases.DXDatabaseTx, _ utils.JSON, _ int64) error {
		return aepr.WriteResponseAndNewErrorf(http.StatusConflict, "PLACE_FULL", "NOT_ERROR:PLACE_FULL")
	}
	status, body, _ = s.sendFile(s.um.UserCreateBulk, "text/csv", []byte(
		"loginid;email;fullname;phonenumber;organization_id;role_id\ncitra;citra@example.com;Citra;0800;2;2\n"))
	s.wantAnswer("the own answer of the hook", status, body, http.StatusConflict, "PLACE_FULL")
	s.want("0", `SELECT count(*) FROM user_management.user WHERE loginid = 'citra'`)
}

// A line without a role_id is refused and named. The user gets no role by default, since the role with the id 1 can be the
// one of the superadmin. The users of the lines before it stay.
func TestPostgresBulkUserWithoutARoleIdIsRefused(t *testing.T) {
	header := []string{"loginid", "email", "fullname", "phonenumber", "organization_id", "role_id"}
	ana := []string{"ana", "ana@example.com", "Ana", "0800", "1", "2"}
	budi := []string{"budi", "budi@example.com", "Budi", "0800", "1", ""}
	citra := []string{"citra", "citra@example.com", "Citra", "0800", "1", "2"}
	for _, c := range []struct {
		name, line, created string
		rows                [][]string
	}{
		{"an empty cell", "line 3 of the file", "first,ana", [][]string{header, ana, budi, citra}},
		{"no column", "line 2 of the file", "first", [][]string{header[:5], ana[:5], citra[:5]}},
	} {
		for contentType, file := range map[string][]byte{"text/csv": csvFile(c.rows), "application/vnd.ms-excel": xlsxFile(t, c.rows)} {
			t.Run(c.name+", "+contentType, func(t *testing.T) {
				s := newSchemaStore(t, passwordKey(t), "")
				s.fill()
				status, body, _ := s.sendFile(s.um.UserCreateBulk, contentType, file)
				s.wantAnswer("UserCreateBulk", status, body, http.StatusUnprocessableEntity, ReasonRoleIdMissing)
				if !strings.Contains(body, c.line) {
					t.Errorf("the answer does not name %s: %s", c.line, body)
				}
				s.want(c.created, `SELECT string_agg(loginid, ',' ORDER BY id) FROM user_management.user`)
				s.want("0", `SELECT count(*) FROM user_management.user_role_membership WHERE role_id = 1`)
			})
		}
	}
}

func csvFile(rows [][]string) []byte {
	var text strings.Builder
	for _, row := range rows {
		text.WriteString(strings.Join(row, ";") + "\n")
	}
	return []byte(text.String())
}

func xlsxFile(t *testing.T, rows [][]string) []byte {
	t.Helper()
	file := xlsx.NewFile()
	sheet, err := file.AddSheet("users")
	if err != nil {
		t.Fatal(err)
	}
	for _, values := range rows {
		row := sheet.AddRow()
		for _, value := range values {
			row.AddCell().SetString(value)
		}
	}
	var buf bytes.Buffer
	if err = file.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
