package oidc_sign_in

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
)

// Database runs a transaction. *databases.DXDatabase and credentials.PostgresConnection implement it.
type Database interface {
	Tx(ctx context.Context, log *log.DXLog, isolationLevel sql.IsolationLevel, callback databases.DXDatabaseTxCallback) error
}

// DBStore reads the providers and keeps the identities in the tables of the PostgreSQL schema user_management, as
// user_management.PostgreSQLSchema makes them: user_identity_provider, user_identity, user and user_password. Every
// statement is fixed text with the values bound as parameters. It never reads the value of a password.
type DBStore struct {
	db Database
	// link holds one value while LinkByEmail runs, see there.
	link chan struct{}
	// Log receives dxlib's transaction errors. Default dxlib's log.Log.
	Log *log.DXLog
}

var _ IdentityStore = (*DBStore)(nil)

// NewDBStore returns a store on the schema user_management of the database.
func NewDBStore(database Database) (*DBStore, error) {
	if database == nil {
		return nil, errors.New("oidc_sign_in: NewDBStore needs a Database")
	}
	return &DBStore{db: database, link: make(chan struct{}, 1), Log: &log.Log}, nil
}

// tx runs fn in a READ COMMITTED transaction. fn returns its own refusal in result, so a refusal commits a transaction
// that wrote nothing instead of being logged by dxlib as a database error.
func (s *DBStore) tx(ctx context.Context, op string, fn func(dtx *databases.DXDatabaseTx) (result error, err error)) error {
	var result error
	err := s.db.Tx(ctx, s.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		r, err := fn(dtx)
		result = r
		return err
	})
	if err != nil {
		return fmt.Errorf("oidc_sign_in store %s: %w", op, err)
	}
	return result
}

const statusActive = "ACTIVE" // user_management.UserStatusActive

const sqlProvider = `SELECT id, issuer_address, user_claim_name, COALESCE(organization_claim_name, '')
FROM user_management.user_identity_provider WHERE nameid = $1 AND NOT is_deleted`

// Provider returns the provider with this nameid.
func (s *DBStore) Provider(ctx context.Context, nameID string) (Provider, error) {
	p := Provider{NameID: nameID}
	err := s.tx(ctx, "find provider", func(dtx *databases.DXDatabaseTx) (error, error) {
		err := dtx.Tx.QueryRowContext(ctx, sqlProvider, nameID).Scan(&p.ID, &p.Issuer, &p.UserClaim, &p.OrganizationClaim)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnknownProvider, nil
		}
		return nil, err
	})
	return p, err
}

const sqlByIdentity = `SELECT u.uid, u.status = $3 AND NOT u.is_deleted
FROM user_management.user_identity i JOIN user_management.user u ON u.id = i.user_id
WHERE i.user_identity_provider_id = $1 AND i.provider_user_id = $2 AND NOT i.is_deleted`

// ByIdentity returns the user linked to the subject at the provider.
func (s *DBStore) ByIdentity(ctx context.Context, p Provider, subject string) (User, error) {
	var u User
	err := s.tx(ctx, "find identity", func(dtx *databases.DXDatabaseTx) (error, error) {
		var active bool
		err := dtx.Tx.QueryRowContext(ctx, sqlByIdentity, p.ID, subject, statusActive).Scan(&u.UUID, &active)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnknownUser, nil
		}
		if err == nil && !active {
			return ErrNotActive, nil
		}
		return nil, err
	})
	return u, err
}

// The collation "C" folds A to Z only, so two different addresses never become the same.
const sqlUsersByEmail = `SELECT id, uid FROM user_management.user
WHERE lower(email COLLATE "C") = lower($1::text COLLATE "C") AND NOT is_deleted AND status <> 'DELETED' ORDER BY id LIMIT 2`

const sqlLinkLock = `SELECT pg_advisory_xact_lock(hashtextextended($1, $2))`

// linkLockSeed is the seed of hashtextextended for the per-user link lock: a fixed number, so this lock's keys are told
// apart from other advisory locks that hash the same text with another seed.
const linkLockSeed = 0x6f696463 // "oidc"

const sqlLinkState = `SELECT u.status = $2 AND NOT u.is_deleted,
EXISTS (SELECT 1 FROM user_management.user_password w WHERE w.user_id = u.id AND NOT w.is_deleted)
FROM user_management.user u WHERE u.id = $1`

const sqlIdentities = `SELECT user_id = $2, provider_user_id = $3, is_deleted FROM user_management.user_identity
WHERE user_identity_provider_id = $1 AND (user_id = $2 OR provider_user_id = $3)`

const sqlInsertIdentity = `INSERT INTO user_management.user_identity (user_id, user_identity_provider_id, provider_organization, provider_user_id)
VALUES ($1, $2, NULLIF($3, ''), $4)`

// LinkByEmail links the one user with the address to the subject. A transaction-level advisory lock on the user is held
// from the checks to the insert, so two first sign-ins of one user make one link, also from two servers.
//
// A DBStore makes one link at a time. allow runs inside the transaction and may need a second connection of the same
// pool (the service's password check, the audit store): many links at once could take the whole pool and then wait for
// each other. The pool needs two connections or more; with one, the link fails when ctx ends.
func (s *DBStore) LinkByEmail(ctx context.Context, p Provider, l Link, allow func(User) error) (User, error) {
	var u User
	select {
	case s.link <- struct{}{}:
		defer func() { <-s.link }()
	case <-ctx.Done():
		return u, fmt.Errorf("oidc_sign_in store link: waiting for the link of another user: %w", ctx.Err())
	}
	err := s.tx(ctx, "link", func(dtx *databases.DXDatabaseTx) (error, error) {
		userID, found, err := usersByEmail(ctx, dtx, l.Email, &u)
		if err != nil {
			return nil, err
		}
		if found == 0 {
			return ErrUnknownUser, nil
		}
		if found > 1 {
			u = User{}
			return ErrEmailNotUnique, nil
		}
		if _, err := dtx.Tx.ExecContext(ctx, sqlLinkLock, "oidc-link:"+u.UUID, linkLockSeed); err != nil {
			return nil, fmt.Errorf("locking the links of user %s: %w", u.UUID, err)
		}
		// Read after the lock, so a link that another sign-in just stored is seen.
		var active bool
		if err := dtx.Tx.QueryRowContext(ctx, sqlLinkState, userID, statusActive).Scan(&active, &u.HasPassword); err != nil {
			return nil, err
		}
		if !active {
			return ErrNotActive, nil
		}
		linked, refusal, err := existingLink(ctx, dtx, p.ID, userID, l.Subject)
		if err != nil || refusal != nil || linked {
			return refusal, err
		}
		if err := allow(u); err != nil {
			return err, nil
		}
		_, err = dtx.Tx.ExecContext(ctx, sqlInsertIdentity, userID, p.ID, l.Organization, l.Subject)
		if err != nil && strings.Contains(err.Error(), "23505") {
			// Another user was linked to the same subject at the same moment. The failed insert has aborted the
			// transaction, so the refusal goes back as the callback's error and dxlib rolls back.
			return nil, fmt.Errorf("%w: %v", ErrOtherSubject, err)
		}
		return nil, err
	})
	return u, err
}

func usersByEmail(ctx context.Context, dtx *databases.DXDatabaseTx, email string, u *User) (id int64, found int, err error) {
	rows, err := dtx.Tx.QueryContext(ctx, sqlUsersByEmail, email)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := rows.Scan(&id, &u.UUID); err != nil {
			return 0, 0, err
		}
		found++
	}
	return id, found, rows.Err()
}

// existingLink looks at every link of the user and of the subject at the provider, removed ones included.
func existingLink(ctx context.Context, dtx *databases.DXDatabaseTx, providerID, userID int64, subject string) (linked bool, refusal, err error) {
	rows, err := dtx.Tx.QueryContext(ctx, sqlIdentities, providerID, userID, subject)
	if err != nil {
		return false, nil, err
	}
	defer func() { _ = rows.Close() }()
	var links []linkState
	for rows.Next() {
		var x linkState
		if err := rows.Scan(&x.sameUser, &x.sameSubject, &x.removed); err != nil {
			return false, nil, err
		}
		links = append(links, x)
	}
	if err := rows.Err(); err != nil {
		return false, nil, err
	}
	linked, refusal = judgeLinks(links)
	return linked, refusal, nil
}

// linkState is one stored link that has the user or the subject of the sign-in.
type linkState struct{ sameUser, sameSubject, removed bool }

// judgeLinks says what the stored links mean for a new one: it exists already, it is refused, or (false, nil) it may be
// made. A live link counts before a removed one.
func judgeLinks(links []linkState) (linked bool, refusal error) {
	for _, x := range links {
		switch {
		case x.removed:
			if refusal == nil {
				refusal = ErrLinkRemoved
			}
		case x.sameUser && x.sameSubject:
			return true, nil
		default:
			refusal = ErrOtherSubject
		}
	}
	return false, refusal
}
