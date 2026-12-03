package device

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/db"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
)

// Database runs a transaction. *databases.DXDatabase implements it.
type Database interface {
	Tx(ctx context.Context, log *log.DXLog, isolationLevel sql.IsolationLevel, callback databases.DXDatabaseTxCallback) error
}

// DBStore keeps the devices in a PostgreSQL table the service names, through dxlib's databases package. Every
// statement is built by dxlib from fixed column names with the values bound as parameters. The table (README,
// "Mobile devices"):
//
//	CREATE TABLE <schema>.<table> (
//	    id                 uuid PRIMARY KEY,
//	    user_uuid          uuid NOT NULL,
//	    platform           text NOT NULL,
//	    model              text NOT NULL,
//	    os_version         text NOT NULL,
//	    app_version        text NOT NULL,
//	    installed_at       timestamptz,
//	    enrolled_at        timestamptz NOT NULL,
//	    public_key         text NOT NULL,          -- base64 DER SubjectPublicKeyInfo
//	    key_id             text NOT NULL UNIQUE,   -- hex SHA-256 of the public key
//	    attestation_format text NOT NULL,
//	    attestation_detail text NOT NULL,          -- JSON object
//	    status             text NOT NULL,
//	    verified_method    text NOT NULL,
//	    verified_by        text NOT NULL,
//	    verified_at        timestamptz,
//	    revoked_by         text NOT NULL,
//	    revoke_reason      text NOT NULL,
//	    revoked_at         timestamptz,
//	    last_seen_at       timestamptz
//	);
//	CREATE INDEX ON <schema>.<table> (user_uuid);
type DBStore struct {
	db    Database
	table string
	// Log receives dxlib's transaction errors. Default dxlib's log.Log.
	Log *log.DXLog
}

var _ Registry = (*DBStore)(nil)

var tableNamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}(\.[a-z_][a-z0-9_]{0,62})?$`)

// The columns; nothing else ever names a column.
const (
	colID                = "id"
	colUserUUID          = "user_uuid"
	colPlatform          = "platform"
	colModel             = "model"
	colOSVersion         = "os_version"
	colAppVersion        = "app_version"
	colInstalledAt       = "installed_at"
	colEnrolledAt        = "enrolled_at"
	colPublicKey         = "public_key"
	colKeyID             = "key_id"
	colAttestationFormat = "attestation_format"
	colAttestationDetail = "attestation_detail"
	colStatus            = "status"
	colVerifiedMethod    = "verified_method"
	colVerifiedBy        = "verified_by"
	colVerifiedAt        = "verified_at"
	colRevokedBy         = "revoked_by"
	colRevokeReason      = "revoke_reason"
	colRevokedAt         = "revoked_at"
	colLastSeenAt        = "last_seen_at"
)

var allColumns = []string{colID, colUserUUID, colPlatform, colModel, colOSVersion, colAppVersion, colInstalledAt, colEnrolledAt, colPublicKey,
	colKeyID, colAttestationFormat, colAttestationDetail, colStatus, colVerifiedMethod, colVerifiedBy, colVerifiedAt, colRevokedBy,
	colRevokeReason, colRevokedAt, colLastSeenAt}

// NewDBStore returns a store on the table, named "table" or "schema.table" in lower-case letters, digits and _.
func NewDBStore(database Database, table string) (*DBStore, error) {
	if database == nil {
		return nil, errors.New("device: NewDBStore needs a Database")
	}
	if !tableNamePattern.MatchString(table) {
		return nil, fmt.Errorf("device: table name %q must be table or schema.table, each a lower-case letter or _ followed by up to 62 lower-case letters, digits or _", truncate(table, 140))
	}
	return &DBStore{db: database, table: table, Log: &log.Log}, nil
}

// tx runs fn in a READ COMMITTED transaction; fn returns its own refusal in result, so a refusal commits a
// transaction that wrote nothing instead of being logged by dxlib as a database error.
func (s *DBStore) tx(ctx context.Context, op string, fn func(dtx *databases.DXDatabaseTx) (result error, err error)) error {
	var result error
	err := s.db.Tx(ctx, s.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		r, err := fn(dtx)
		result = r
		return err
	})
	if err != nil {
		return fmt.Errorf("device store %s on table %s: %w", op, s.table, err)
	}
	return result
}

// rows selects the devices matching where, ordered by id, locking them when forUpdate is set.
func (s *DBStore) rows(ctx context.Context, dtx *databases.DXDatabaseTx, where utils.JSON, forUpdate bool) ([]Device, error) {
	_, rr, err := dtx.Select(ctx, s.table, nil, allColumns, where, nil, nil, nil,
		db.DXDatabaseTableFieldsOrderBy{colID: "asc"}, nil, nil, forUpdate)
	if err != nil {
		return nil, err
	}
	out := make([]Device, 0, len(rr))
	for _, r := range rr {
		d, err := rowToDevice(r)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// enrolLockSeed is the seed of hashtextextended for the per-user enrolment lock: a fixed number, so this lock's
// keys are told apart from other advisory locks that hash the same text with another seed.
const enrolLockSeed = 2757

// Add stores a new device. A transaction-level advisory lock on the user (PostgreSQL's pg_advisory_xact_lock, keyed
// by the user uuid) is held from the count to the insert, so two enrolments of one user cannot both pass the limit,
// also when the user holds no device yet (when there is no row to lock).
func (s *DBStore) Add(ctx context.Context, d Device, maxPerUser int) error {
	detail, err := json.Marshal(nonNil(d.AttestationDetail))
	if err != nil {
		return fmt.Errorf("device: encoding the attestation detail: %w", err)
	}
	return s.tx(ctx, "add", func(dtx *databases.DXDatabaseTx) (error, error) {
		if _, err := dtx.Tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, $2))", "device-enrol:"+d.UserUUID, enrolLockSeed); err != nil {
			return nil, fmt.Errorf("locking the enrolments of user %s: %w", d.UserUUID, err)
		}
		mine, err := s.rows(ctx, dtx, utils.JSON{colUserUUID: d.UserUUID}, false)
		if err != nil {
			return nil, err
		}
		held := 0
		for _, x := range mine {
			if x.ID == d.ID || x.KeyID == d.KeyID {
				return ErrDuplicate, nil
			}
			if x.Status != Revoked {
				held++
			}
		}
		if maxPerUser > 0 && held >= maxPerUser {
			return ErrTooMany, nil
		}
		row := utils.JSON{
			colID: d.ID, colUserUUID: d.UserUUID, colPlatform: string(d.Platform), colModel: d.Model, colOSVersion: d.OSVersion,
			colAppVersion: d.AppVersion, colEnrolledAt: d.EnrolledAt.UTC(), colPublicKey: base64.StdEncoding.EncodeToString(d.PublicKey),
			colKeyID: d.KeyID, colAttestationFormat: d.AttestationFormat, colAttestationDetail: string(detail), colStatus: string(d.Status),
			colVerifiedMethod: d.VerifiedMethod, colVerifiedBy: d.VerifiedBy, colRevokedBy: d.RevokedBy, colRevokeReason: d.RevokeReason,
		}
		for col, t := range map[string]time.Time{colInstalledAt: d.InstalledAt, colVerifiedAt: d.VerifiedAt, colRevokedAt: d.RevokedAt, colLastSeenAt: d.LastSeenAt} {
			if !t.IsZero() {
				row[col] = t.UTC()
			}
		}
		_, _, err = dtx.Insert(ctx, s.table, row, nil)
		if err != nil && strings.Contains(err.Error(), "23505") {
			// The same id or key went in from another user's enrolment between the check and this insert; the
			// aborted transaction rolls back and the duplicate is returned as it is.
			return nil, fmt.Errorf("%w: %v", ErrDuplicate, err)
		}
		return nil, err
	})
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// ByID returns a device.
func (s *DBStore) ByID(ctx context.Context, id string) (*Device, error) {
	var found *Device
	err := s.tx(ctx, "find", func(dtx *databases.DXDatabaseTx) (error, error) {
		rr, err := s.rows(ctx, dtx, utils.JSON{colID: id}, false)
		if err != nil {
			return nil, err
		}
		if len(rr) == 0 {
			return ErrNotFound, nil
		}
		found = &rr[0]
		return nil, nil
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

// ByUser returns the user's devices, oldest first.
func (s *DBStore) ByUser(ctx context.Context, userUUID string) ([]Device, error) {
	var out []Device
	err := s.tx(ctx, "list", func(dtx *databases.DXDatabaseTx) (error, error) {
		var err error
		out, err = s.rows(ctx, dtx, utils.JSON{colUserUUID: userUUID}, false)
		return nil, err
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].EnrolledAt.Before(out[j].EnrolledAt) })
	return out, nil
}

// SetVerified makes a pending or active device active.
func (s *DBStore) SetVerified(ctx context.Context, userUUID, id, method, by string, at time.Time) error {
	return s.tx(ctx, "verify", func(dtx *databases.DXDatabaseTx) (error, error) {
		rr, err := s.rows(ctx, dtx, utils.JSON{colID: id, colUserUUID: userUUID}, true)
		if err != nil {
			return nil, err
		}
		if len(rr) == 0 {
			return ErrNotFound, nil
		}
		if rr[0].Status == Revoked {
			return ErrRevoked, nil
		}
		_, _, err = dtx.Update(ctx, s.table, utils.JSON{colStatus: string(Active), colVerifiedMethod: method, colVerifiedBy: by, colVerifiedAt: at.UTC()},
			utils.JSON{colID: id, colUserUUID: userUUID}, nil)
		return nil, err
	})
}

// SetRevoked revokes a device; one already revoked stays as it was.
func (s *DBStore) SetRevoked(ctx context.Context, userUUID, id, by, reason string, at time.Time) error {
	return s.tx(ctx, "revoke", func(dtx *databases.DXDatabaseTx) (error, error) {
		rr, err := s.rows(ctx, dtx, utils.JSON{colID: id, colUserUUID: userUUID}, true)
		if err != nil {
			return nil, err
		}
		if len(rr) == 0 {
			return ErrNotFound, nil
		}
		if rr[0].Status == Revoked {
			return nil, nil
		}
		_, _, err = dtx.Update(ctx, s.table, utils.JSON{colStatus: string(Revoked), colRevokedBy: by, colRevokeReason: reason, colRevokedAt: at.UTC()},
			utils.JSON{colID: id, colUserUUID: userUUID}, nil)
		return nil, err
	})
}

// Touch records a token issue.
func (s *DBStore) Touch(ctx context.Context, id string, at time.Time) error {
	return s.tx(ctx, "touch", func(dtx *databases.DXDatabaseTx) (error, error) {
		res, _, err := dtx.Update(ctx, s.table, utils.JSON{colLastSeenAt: at.UTC()}, utils.JSON{colID: id}, nil)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if n == 0 {
			return ErrNotFound, nil
		}
		return nil, nil
	})
}

func rowToDevice(r utils.JSON) (Device, error) {
	var d Device
	var err error
	str := func(col string) string {
		if err != nil {
			return ""
		}
		var s string
		s, err = asText(r[col], col)
		return s
	}
	tm := func(col string) time.Time {
		if err != nil || r[col] == nil {
			return time.Time{}
		}
		t, ok := r[col].(time.Time)
		if !ok {
			err = fmt.Errorf("column %s: unexpected value type %T", col, r[col])
			return time.Time{}
		}
		return t.UTC()
	}
	d.ID = strings.ToLower(str(colID))
	d.UserUUID = strings.ToLower(str(colUserUUID))
	d.Platform = Platform(str(colPlatform))
	d.Model, d.OSVersion, d.AppVersion = str(colModel), str(colOSVersion), str(colAppVersion)
	d.InstalledAt, d.EnrolledAt = tm(colInstalledAt), tm(colEnrolledAt)
	pk := str(colPublicKey)
	d.KeyID = str(colKeyID)
	d.AttestationFormat = str(colAttestationFormat)
	detail := str(colAttestationDetail)
	d.Status = Status(str(colStatus))
	d.VerifiedMethod, d.VerifiedBy = str(colVerifiedMethod), str(colVerifiedBy)
	d.VerifiedAt = tm(colVerifiedAt)
	d.RevokedBy, d.RevokeReason = str(colRevokedBy), str(colRevokeReason)
	d.RevokedAt, d.LastSeenAt = tm(colRevokedAt), tm(colLastSeenAt)
	if err != nil {
		return d, err
	}
	if d.PublicKey, err = base64.StdEncoding.DecodeString(pk); err != nil {
		return d, fmt.Errorf("column %s: %w", colPublicKey, err)
	}
	if detail != "" {
		if err = json.Unmarshal([]byte(detail), &d.AttestationDetail); err != nil {
			return d, fmt.Errorf("column %s: %w", colAttestationDetail, err)
		}
	}
	return d, nil
}

func asText(v interface{}, col string) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case []byte:
		return string(x), nil
	case [16]byte:
		return fmt.Sprintf("%x-%x-%x-%x-%x", x[0:4], x[4:6], x[6:8], x[8:10], x[10:16]), nil
	default:
		return "", fmt.Errorf("column %s: unexpected value type %T", col, v)
	}
}
