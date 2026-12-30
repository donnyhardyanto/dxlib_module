package user_management

// These tests run against a real PostgreSQL, as tools/test-postgres.sh starts one:
//
//	DXLIB_MODULE_TEST_POSTGRES=127.0.0.1:<port> DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD=... go test ./module/user_management
//
// Each test makes its own schema holding a plain user_password table (no column encryption: what is tested is
// which rows the rehash writes, not how the value is stored). Without the variables they are skipped.

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	dxlibLog "github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/google/uuid"
)

// newPGTestDatabase connects to the test PostgreSQL, registers it under a name of its own in databases.Manager and
// makes an empty schema for the test, dropped when it ends. It returns the name, the database and the schema.
func newPGTestDatabase(t *testing.T, prefix string) (string, *databases.DXDatabase, string) {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	tag := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	nameId := "user-management-" + prefix + "-test-" + tag
	d := databases.Manager.NewDatabase(nameId, false, false)
	d.DatabaseType = base.DXDatabaseTypePostgreSQL
	d.Address = addr
	d.UserName = "postgres"
	d.UserPassword = os.Getenv("DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD")
	d.DatabaseName = "postgres"
	d.ConnectionOptions = "sslmode=disable"
	d.IsConfigured = true
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString = cs
	d.NonSensitiveConnectionString = "test"
	if err := d.Connect(); err != nil {
		t.Fatal(err)
	}
	schema := "um_" + tag
	if _, err := d.Connection.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Connection.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		_ = d.Disconnect() // the server takes 100 connections, fewer than all tests together hold open
	})
	return nameId, d, schema
}

// newRehashTestStore makes a schema with user_password and its view and returns a DxmUserManagement whose
// UserPassword points at it.
func newRehashTestStore(t *testing.T) (*DxmUserManagement, *databases.DXDatabase, string) {
	t.Helper()
	nameId, d, schema := newPGTestDatabase(t, "rehash")
	ddl := []string{
		`CREATE TABLE ` + schema + `.user_password (
			id bigserial PRIMARY KEY,
			uid text NOT NULL DEFAULT gen_random_uuid()::text,
			user_id bigint NOT NULL,
			value text NOT NULL,
			is_deleted boolean NOT NULL DEFAULT false,
			created_at timestamptz NOT NULL DEFAULT now(),
			last_modified_at timestamptz,
			last_modified_by_user_id text,
			last_modified_by_user_nameid text)`,
		"CREATE VIEW " + schema + ".v_user_password AS SELECT * FROM " + schema + ".user_password",
	}
	for _, q := range ddl {
		if _, err := d.Connection.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	um := &DxmUserManagement{}
	um.DatabaseNameId = nameId
	um.UserPassword = tables.NewDXTableSimple(nameId,
		schema+".user_password", schema+".user_password", schema+".v_user_password",
		"id", "uid", "", "data", nil, nil, nil, nil, nil)
	return um, d, schema
}

func insertPasswordRow(t *testing.T, d *databases.DXDatabase, schema string, userId int64, value string) int64 {
	t.Helper()
	var id int64
	if err := d.Connection.QueryRow(`INSERT INTO `+schema+`.user_password (user_id, value) VALUES ($1, $2) RETURNING id`,
		userId, value).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func passwordRowValue(t *testing.T, d *databases.DXDatabase, schema string, id int64) string {
	t.Helper()
	var v string
	if err := d.Connection.QueryRow(`SELECT value FROM `+schema+`.user_password WHERE id = $1`, id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// A login that rehashes the current password (stored with an older method) must rewrite that row only: the
// user's earlier password rows, and those of other users, keep their values. Before the fix the rehash updated
// every row WHERE user_id = X, so the history held the current password's hash, and a password row inserted by a
// concurrent change or reset between the read and the rehash got the old password's hash (BUG-010).
func TestUserPasswordVerifyRehashWritesOnlyTheVerifiedRow(t *testing.T) {
	for _, viaTx := range []bool{false, true} {
		name := "UserPasswordVerify"
		if viaTx {
			name = "TxUserPasswordVerify"
		}
		t.Run(name, func(t *testing.T) {
			um, d, schema := newRehashTestStore(t)
			old := &DxmUserManagement{CurrentPasswordHashMethod: 2}
			um.CurrentPasswordHashMethod = 3

			earlierHash, err := old.passwordHashCreate("earlier password")
			if err != nil {
				t.Fatal(err)
			}
			currentHash, err := old.passwordHashCreate("current password")
			if err != nil {
				t.Fatal(err)
			}
			otherHash, err := old.passwordHashCreate("other user password")
			if err != nil {
				t.Fatal(err)
			}
			const userId, otherUserId = int64(41), int64(42)
			earlierId := insertPasswordRow(t, d, schema, userId, earlierHash)
			otherId := insertPasswordRow(t, d, schema, otherUserId, otherHash)
			currentId := insertPasswordRow(t, d, schema, userId, currentHash)

			var ok bool
			if viaTx {
				err = d.Tx(context.Background(), &dxlibLog.Log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) error {
					var err2 error
					ok, err2 = um.TxUserPasswordVerify(tx, userId, "current password")
					return err2
				})
			} else {
				ok, err = um.UserPasswordVerify(context.Background(), &dxlibLog.Log, userId, "current password")
			}
			if err != nil || !ok {
				t.Fatalf("right password not accepted (ok=%v, err=%v)", ok, err)
			}

			rehashed := passwordRowValue(t, d, schema, currentId)
			if rehashed == currentHash {
				t.Fatalf("current row was not rehashed")
			}
			if method, err := um.extractSaltMethodFromHash(rehashed); err != nil || method != 3 {
				t.Fatalf("current row rehashed with method %d (err %v), want 3", method, err)
			}
			if got := passwordRowValue(t, d, schema, earlierId); got != earlierHash {
				t.Errorf("the user's earlier password row was rewritten by the rehash")
			}
			if ok, err := um.passwordHashVerify("earlier password", passwordRowValue(t, d, schema, earlierId)); err != nil || !ok {
				t.Errorf("earlier password row no longer verifies its own password (ok=%v, err=%v)", ok, err)
			}
			if got := passwordRowValue(t, d, schema, otherId); got != otherHash {
				t.Errorf("another user's password row was rewritten by the rehash")
			}
		})
	}
}
