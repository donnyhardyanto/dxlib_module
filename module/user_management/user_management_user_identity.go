package user_management

import (
	"database/sql"
	"net/http"
	"strings"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/db"
	"github.com/donnyhardyanto/dxlib/errors"
	"github.com/donnyhardyanto/dxlib/utils"
	utilsJson "github.com/donnyhardyanto/dxlib/utils/json"
	"github.com/donnyhardyanto/dxlib_module/v2/base"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/identitylock"
	"github.com/google/uuid"
)

// The reason codes of UserIdentityCreate (409).
const (
	// ReasonUserIdentityExists: the user has a link at this provider.
	ReasonUserIdentityExists = "USER_IDENTITY_ALREADY_EXISTS"
	// ReasonIdentityOfAnotherUser: another user has the link to this account at the provider.
	ReasonIdentityOfAnotherUser = "IDENTITY_LINKED_TO_ANOTHER_USER"
)

// maxProviderUserIdLength is the longest user of a provider that module/oidc_sign_in accepts.
const maxProviderUserIdLength = 255

// claimMicrosoftObjectId is the user_claim_name of Microsoft 365. Its value is a UUID, which module/oidc_sign_in looks up
// in small letters.
const claimMicrosoftObjectId = "oid"

const operationAddLink = "adding a sign-in link to a user"

// userIdentityKey reads the parameters user_id and provider, which both handlers take.
func userIdentityKey(aepr *api.DXAPIEndPointRequest) (userId int64, provider string, err error) {
	userId, ok := parameterValue[int64](aepr, "user_id")
	if !ok {
		return 0, "", aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "USER_ID_MISSING", "")
	}
	provider, _ = parameterValue[string](aepr, "provider")
	if isBlank(provider) {
		return 0, "", aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "PROVIDER_MISSING", "")
	}
	return userId, provider, nil
}

// lockUserIdentities reads the user, deleted or not, and locks the links of the user until the end of dtx. A user without
// a row is answered 404.
func (um *DxmUserManagement) lockUserIdentities(dtx *databases.DXDatabaseTx, userId int64) error {
	// The raw table: DXTable leaves out a deleted row
	_, user, err := um.User.DXRawTable.TxDirectSelectOne(dtx, []string{"uid"}, utils.JSON{"id": userId}, nil, nil, nil)
	if err != nil {
		return err
	}
	if user == nil {
		return base.NewNotFoundError("USER_NOT_FOUND", "user", map[string]any{"id": userId})
	}
	uid, err := utils.GetStringFromKV(user, "uid")
	if err != nil {
		return err
	}
	return identitylock.Lock(dtx.Ctx, dtx, uid)
}

// checkProviderUserId refuses a value that no sign-in can bring, so that a link with it would never work.
func checkProviderUserId(aepr *api.DXAPIEndPointRequest, claim, providerUserId string) error {
	if len(providerUserId) > maxProviderUserIdLength {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "INVALID_PROVIDER_USER_ID",
			"INVALID_PROVIDER_USER_ID:it has %d bytes, the longest is %d", len(providerUserId), maxProviderUserIdLength)
	}
	if claim != claimMicrosoftObjectId {
		return nil
	}
	if id, err := uuid.Parse(providerUserId); err != nil || id == uuid.Nil || id.String() != providerUserId {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "INVALID_PROVIDER_USER_ID",
			"INVALID_PROVIDER_USER_ID:the provider names a user by an object id, a UUID with hyphens in small letters")
	}
	return nil
}

// UserIdentityCreate links a user to an account at an identity provider, so that the user can sign in with it through
// module/oidc_sign_in. Parameters: user_id, provider (the nameid of the provider), provider_user_id (the account there: the
// value of the claim user_claim_name, for Google sub and for Microsoft 365 oid) and, as an option, provider_organization.
// It answers with the uid of the link.
//
// Whoever owns the account at the provider then has all rights of the user. Give the endpoint a privilege of its own, and
// see CallerMustHoldGivenPrivileges.
//
// A deleted user or provider is answered 404. A user has one link at a provider, and an account belongs to one user: a
// second one is answered 409. A link that was removed can be added again; this makes a new row.
func (um *DxmUserManagement) UserIdentityCreate(aepr *api.DXAPIEndPointRequest) error {
	userId, provider, err := userIdentityKey(aepr)
	if err != nil {
		return err
	}
	providerUserId, _ := parameterValue[string](aepr, "provider_user_id")
	if providerUserId == "" {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "PROVIDER_USER_ID_MISSING", "")
	}
	if strings.TrimSpace(providerUserId) != providerUserId {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "INVALID_PROVIDER_USER_ID", "INVALID_PROVIDER_USER_ID:there is a space around it")
	}
	link := utils.JSON{"user_id": userId, "provider_user_id": providerUserId}
	if organization, _ := parameterValue[string](aepr, "provider_organization"); !isBlank(organization) {
		link["provider_organization"] = organization
	}

	var uid any
	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		if err := um.lockUserIdentities(dtx, userId); err != nil {
			return err
		}
		// Read after the lock, so a link that a sign-in just stored is seen
		_, user, err := um.User.TxGetByIdNotDeleted(dtx, userId, "id")
		if err != nil {
			return err
		}
		if user == nil {
			return base.NewNotFoundError("USER_NOT_FOUND", "user", map[string]any{"id": userId})
		}
		if err = um.refuseRolesOfUser(aepr, dtx, operationAddLink, nextHigherUser, userId); err != nil {
			return err
		}
		_, row, err := um.UserIdentityProvider.TxSelectOne(dtx, []string{"id", "user_claim_name"}, utils.JSON{"nameid": provider}, nil, nil, nil)
		if err != nil {
			return err
		}
		if row == nil {
			return base.NewNotFoundError("USER_IDENTITY_PROVIDER_NOT_FOUND", "user_identity_provider", map[string]any{"nameid": provider})
		}
		if err = checkProviderUserId(aepr, rowText(row, "user_claim_name"), providerUserId); err != nil {
			return err
		}
		providerId := rowNumber(row, "id")

		_, existing, err := um.UserIdentity.TxSelectOne(dtx, []string{"id"}, utils.JSON{"user_identity_provider_id": providerId, "user_id": userId}, nil, nil, nil)
		if err != nil {
			return err
		}
		if existing != nil {
			return api.NewAPIError(http.StatusConflict, ReasonUserIdentityExists, operationAddLink,
				errors.Errorf("user %d has a link at the provider %s", userId, provider), nothingWasChanged+"remove that link first, then add the new one")
		}
		_, existing, err = um.UserIdentity.TxSelectOne(dtx, []string{"id"}, utils.JSON{"user_identity_provider_id": providerId, "provider_user_id": providerUserId}, nil, nil, nil)
		if err != nil {
			return err
		}
		if existing != nil {
			return identityOfAnotherUser(provider)
		}

		link["user_identity_provider_id"] = providerId
		_, returned, err := um.UserIdentity.TxInsertWithAudit(aepr, dtx, link, []string{"uid"})
		if databases.IsDuplicateKeyError(err) {
			// The lock is for one user: another user got this account at the same moment
			return identityOfAnotherUser(provider)
		}
		if err != nil {
			return err
		}
		uid = returned["uid"]
		return nil
	})
	if err != nil {
		return err
	}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, utilsJson.Encapsulate(um.UserIdentity.ResponseEnvelopeObjectName, utils.JSON{"uid": uid}))
	return nil
}

func identityOfAnotherUser(provider string) error {
	return api.NewAPIError(http.StatusConflict, ReasonIdentityOfAnotherUser, operationAddLink,
		errors.Errorf("another user has the link to this account at the provider %s", provider),
		nothingWasChanged+"check the account; to move it, remove the link of the other user first")
}

// UserIdentitySoftDelete removes the link of a user at an identity provider. Parameters: user_id and provider (the nameid
// of the provider). It answers with the uid of the link, and 404 when there is none. The user and the provider may be
// deleted.
//
// The row stays, marked as deleted. module/oidc_sign_in makes no link by email for a user or an account that has such a
// row, so the link does not come back by itself; UserIdentityCreate adds it again. A row that is erased loses this
// protection, so there is no handler that does it.
//
// A session that is open stays open. To end it, call RevokeAll of the session.Store after this handler.
func (um *DxmUserManagement) UserIdentitySoftDelete(aepr *api.DXAPIEndPointRequest) error {
	userId, provider, err := userIdentityKey(aepr)
	if err != nil {
		return err
	}
	var uid any
	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(dtx *databases.DXDatabaseTx) error {
		if err := um.lockUserIdentities(dtx, userId); err != nil {
			return err
		}
		_, row, err := um.UserIdentityProvider.DXRawTable.TxDirectSelectOne(dtx, []string{"id"}, utils.JSON{"nameid": provider}, nil, nil, nil)
		if err != nil {
			return err
		}
		if row == nil {
			return base.NewNotFoundError("USER_IDENTITY_PROVIDER_NOT_FOUND", "user_identity_provider", map[string]any{"nameid": provider})
		}
		// The table lets a user have more than one, when a service wrote them itself. All of them go
		where := utils.JSON{"user_id": userId, "user_identity_provider_id": rowNumber(row, "id"), "is_deleted": false}
		_, existing, err := um.UserIdentity.TxDirectSelectOne(dtx, []string{"uid"}, where, nil, db.DXDatabaseTableFieldsOrderBy{"id": "ASC"}, nil)
		if err != nil {
			return err
		}
		if existing == nil {
			return base.NewNotFoundError("USER_IDENTITY_NOT_FOUND", "user_identity", map[string]any{"user_id": userId, "provider": provider})
		}
		uid = existing["uid"]
		data := utils.JSON{}
		um.UserIdentity.SetUpdateAuditFields(aepr, data)
		data["is_deleted"] = true // after the line above, which drops it
		_, _, err = um.UserIdentity.DXRawTable.TxUpdate(dtx, data, where, nil)
		return err
	})
	if err != nil {
		return err
	}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, utilsJson.Encapsulate(um.UserIdentity.ResponseEnvelopeObjectName, utils.JSON{"uid": uid}))
	return nil
}
