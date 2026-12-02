package device

// These tests run against a real PostgreSQL, as tools/test-postgres.sh starts one. Each test makes its own schema,
// the table README documents, and a role holding only SELECT, INSERT and UPDATE on it; the store connects as that
// role through dxlib. Without the variables they are skipped.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/google/uuid"
)

var _ Database = (*databases.DXDatabase)(nil)

func pgDatabase(t *testing.T, addr, user, password string) *databases.DXDatabase {
	t.Helper()
	d := &databases.DXDatabase{NameId: "device-test-" + user, IsConfigured: true, DatabaseType: base.DXDatabaseTypePostgreSQL,
		Address: addr, UserName: user, UserPassword: password, DatabaseName: "postgres", ConnectionOptions: "sslmode=disable"}
	cs, err := d.GetConnectionString()
	if err != nil {
		t.Fatal(err)
	}
	d.ConnectionString = cs
	if err := d.Connect(); err != nil {
		t.Fatalf("connecting to PostgreSQL at %s as %s: %v", addr, user, err)
	}
	t.Cleanup(func() { _ = d.Disconnect() })
	return d
}

func newPGStore(t *testing.T) *DBStore {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_POSTGRES")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_POSTGRES is not set; run tools/test-postgres.sh")
	}
	admin := pgDatabase(t, addr, "postgres", os.Getenv("DXLIB_MODULE_TEST_POSTGRES_ADMIN_PASSWORD"))
	tag := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	schema, role, pw := "dev_"+tag, "devw_"+tag, "pw"+strings.ReplaceAll(uuid.NewString(), "-", "")
	table := schema + ".devices"
	ddl := []string{
		"CREATE SCHEMA " + schema,
		`CREATE TABLE ` + table + ` (
			id                 uuid PRIMARY KEY,
			user_uuid          uuid NOT NULL,
			platform           text NOT NULL,
			model              text NOT NULL,
			os_version         text NOT NULL,
			app_version        text NOT NULL,
			installed_at       timestamptz,
			enrolled_at        timestamptz NOT NULL,
			public_key         text NOT NULL,
			key_id             text NOT NULL UNIQUE,
			attestation_format text NOT NULL,
			attestation_detail text NOT NULL,
			status             text NOT NULL,
			verified_method    text NOT NULL,
			verified_by        text NOT NULL,
			verified_at        timestamptz,
			revoked_by         text NOT NULL,
			revoke_reason      text NOT NULL,
			revoked_at         timestamptz,
			last_seen_at       timestamptz
		)`,
		"CREATE INDEX ON " + table + " (user_uuid)",
		"CREATE ROLE " + role + " LOGIN PASSWORD '" + pw + "'",
		"GRANT USAGE ON SCHEMA " + schema + " TO " + role,
		"GRANT SELECT, INSERT, UPDATE ON " + table + " TO " + role,
	}
	ctx := context.Background()
	for _, s := range ddl {
		if _, err := admin.Connection.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	t.Cleanup(func() {
		_, _ = admin.Connection.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_, _ = admin.Connection.ExecContext(context.Background(), "DROP ROLE "+role)
	})
	s, err := NewDBStore(pgDatabase(t, addr, role, pw), table)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sampleDevice(t *testing.T, user string) Device {
	p := newPhone(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	return Device{ID: uuid.NewString(), UserUUID: user, Platform: Android, Model: `Pixel 9'); DROP TABLE devices;-- "\ ünïcode`, OSVersion: "16",
		AppVersion: "2.0.1", InstalledAt: now.Add(-48 * time.Hour), EnrolledAt: now, PublicKey: p.pub, KeyID: keyID(p.pub),
		AttestationFormat: "play-integrity", AttestationDetail: map[string]string{"device_recognition": "[MEETS_DEVICE_INTEGRITY]"}, Status: Pending}
}

func TestPostgresRegistryKeepsEveryField(t *testing.T) {
	s := newPGStore(t)
	ctx := context.Background()
	user := uuid.NewString()
	d := sampleDevice(t, user)
	if err := s.Add(ctx, d, 5); err != nil {
		t.Fatal(err)
	}
	got, err := s.ByID(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != d.ID || got.UserUUID != user || got.Platform != Android || got.Model != d.Model || got.OSVersion != "16" || got.AppVersion != "2.0.1" ||
		!got.InstalledAt.Equal(d.InstalledAt) || !got.EnrolledAt.Equal(d.EnrolledAt) || !bytes.Equal(got.PublicKey, d.PublicKey) || got.KeyID != d.KeyID ||
		got.AttestationFormat != "play-integrity" || got.AttestationDetail["device_recognition"] != "[MEETS_DEVICE_INTEGRITY]" || got.Status != Pending ||
		!got.VerifiedAt.IsZero() || !got.RevokedAt.IsZero() || !got.LastSeenAt.IsZero() {
		t.Fatalf("stored %+v\nread   %+v", d, *got)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	admin := uuid.NewString()
	if err := s.SetVerified(ctx, user, d.ID, "admin_approval", admin, at); err != nil {
		t.Fatal(err)
	}
	if err := s.Touch(ctx, d.ID, at); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ByID(ctx, d.ID)
	if got.Status != Active || got.VerifiedMethod != "admin_approval" || got.VerifiedBy != admin || !got.VerifiedAt.Equal(at) || !got.LastSeenAt.Equal(at) {
		t.Fatalf("after verify %+v", *got)
	}
	if err := s.SetVerified(ctx, uuid.NewString(), d.ID, "x", "", at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("verify as another user: %v", err)
	}
	if err := s.SetRevoked(ctx, uuid.NewString(), d.ID, admin, "x", at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke as another user: %v", err)
	}
	if err := s.SetRevoked(ctx, user, d.ID, admin, "lost", at); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRevoked(ctx, user, d.ID, "someone", "again", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ByID(ctx, d.ID)
	if got.Status != Revoked || got.RevokedBy != admin || got.RevokeReason != "lost" || !got.RevokedAt.Equal(at) {
		t.Fatalf("after revoke %+v", *got)
	}
	if err := s.SetVerified(ctx, user, d.ID, "x", "", at); !errors.Is(err, ErrRevoked) {
		t.Fatalf("verify a revoked device: %v", err)
	}
	if _, err := s.ByID(ctx, uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if err := s.Touch(ctx, uuid.NewString(), at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("touch unknown: %v", err)
	}
}

func TestPostgresRegistryLimitAndDuplicates(t *testing.T) {
	s := newPGStore(t)
	ctx := context.Background()
	user := uuid.NewString()
	a, b := sampleDevice(t, user), sampleDevice(t, user)
	if err := s.Add(ctx, a, 2); err != nil {
		t.Fatal(err)
	}
	dup := sampleDevice(t, uuid.NewString())
	dup.PublicKey, dup.KeyID = a.PublicKey, a.KeyID
	if err := s.Add(ctx, dup, 2); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("another user's device with the same key: %v", err)
	}
	if err := s.Add(ctx, b, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(ctx, sampleDevice(t, user), 2); !errors.Is(err, ErrTooMany) {
		t.Fatalf("over the limit: %v", err)
	}
	if err := s.SetRevoked(ctx, user, a.ID, user, "old", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(ctx, sampleDevice(t, user), 2); err != nil {
		t.Fatalf("after a revocation: %v", err)
	}
	list, err := s.ByUser(ctx, user)
	if err != nil || len(list) != 3 {
		t.Fatalf("ByUser: %d, %v", len(list), err)
	}
	// Concurrent enrolments of one user cannot both pass the limit.
	other := uuid.NewString()
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = s.Add(ctx, sampleDevice(t, other), 3)
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrTooMany) {
			t.Fatalf("concurrent add: %v", err)
		}
	}
	if mine, _ := s.ByUser(ctx, other); ok != 3 || len(mine) != 3 {
		t.Fatalf("%d adds passed, %d stored; want 3", ok, len(mine))
	}
}
