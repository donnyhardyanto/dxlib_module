// Package identitylock has the lock that everything takes before it writes a link of a user to an identity provider, a
// row of user_management.user_identity. module/oidc_sign_in adds the first link, and module/user_management adds and
// removes links for an administrator.
package identitylock

import (
	"context"
	"fmt"

	"github.com/donnyhardyanto/dxlib/databases"
)

// seed is the seed of hashtextextended: a fixed number, so the keys of this lock are told apart from other advisory locks
// that hash the same text with another seed.
const seed = 0x6f696463 // "oidc"

// Lock takes a transaction-level advisory lock of PostgreSQL on the links of the user with this uid, as the database has
// it. It is held until dtx ends. Read the links after it, so that one that another transaction just stored is seen.
func Lock(ctx context.Context, dtx *databases.DXDatabaseTx, userUID string) error {
	if _, err := dtx.Tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, $2))`, "oidc-link:"+userUID, seed); err != nil {
		return fmt.Errorf("locking the links of user %s: %w", userUID, err)
	}
	return nil
}
