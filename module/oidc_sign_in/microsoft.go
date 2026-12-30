package oidc_sign_in

import (
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// Microsoft makes the provider Microsoft 365 (Microsoft Entra ID), for the accounts of one tenant.
type Microsoft struct {
	// Tenant is the id of the tenant, a UUID with hyphens. New refuses common, organizations and consumers, and the
	// UUID that stands for the personal accounts: with them anyone could sign in.
	Tenant string
}

const (
	microsoftUserClaim   = "oid"
	microsoftTenantClaim = "tid"
	// microsoftPersonalTenant is the tenant of the personal accounts, which consumers stands for.
	microsoftPersonalTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"
)

func microsoftIssuer(tenant string) string {
	return "https://login.microsoftonline.com/" + tenant + "/v2.0"
}

// canonicalUUID gives the UUID in small letters. It takes the form with hyphens only, and not the zero UUID.
func canonicalUUID(s string) (string, bool) {
	u, err := uuid.Parse(s)
	if err != nil || len(s) != 36 || u == uuid.Nil {
		return "", false
	}
	return u.String(), true
}

// checked gives a copy with the tenant in small letters, as Microsoft writes it.
func (m Microsoft) checked() (*Microsoft, error) {
	tenant, ok := canonicalUUID(m.Tenant)
	if !ok {
		return nil, fmt.Errorf("oidc_sign_in: Config.Microsoft.Tenant %q must be the UUID of one tenant; common, organizations and consumers are not accepted", truncate(m.Tenant, 200))
	}
	if tenant == microsoftPersonalTenant {
		return nil, fmt.Errorf("oidc_sign_in: Config.Microsoft.Tenant %q stands for all personal accounts (consumers); it must be the UUID of one organization", tenant)
	}
	return &Microsoft{Tenant: tenant}, nil
}

// checkProvider refuses a stored provider that is not this tenant or names the user in another way.
func (m Microsoft) checkProvider(p Provider) error {
	for _, x := range []struct{ column, got, want string }{
		{"issuer_address", p.Issuer, microsoftIssuer(m.Tenant)},
		{"user_claim_name", p.UserClaim, microsoftUserClaim},
		{"organization_claim_name", p.OrganizationClaim, microsoftTenantClaim},
	} {
		if x.got != x.want {
			return fmt.Errorf("the provider %s has the %s %q, and Config.Microsoft needs %q", p.NameID, x.column, truncate(x.got, 200), x.want)
		}
	}
	return nil
}

// readClaims completes the identity from a token whose tid is already checked.
func (m Microsoft) readClaims(id *identity, claims map[string]any) error {
	oid, ok := canonicalUUID(id.Subject)
	if !ok {
		return fmt.Errorf("the claim %q of the ID token is not a UUID", microsoftUserClaim)
	}
	id.Subject, id.Organization = oid, m.Tenant
	if id.Email == "" {
		// The user name can also be a phone number or a plain name.
		name, _ := claims["preferred_username"].(string)
		if at := strings.IndexByte(name, '@'); at > 0 && at < len(name)-1 {
			id.Email = name
		}
	}
	// Microsoft does not say for each account whether the address is verified. The administrator of the one tenant sets
	// it, so silence is accepted here. A plain no is not.
	if _, given := claims["email_verified"]; !given {
		id.EmailVerified = true
	}
	if m.isGuest(claims) {
		id.noLink = errors.New("no user is linked to this identity, and it is a guest of the tenant, whose email address another organization controls, so an administrator must add the link")
	}
	return nil
}

// isGuest reports an account whose home is not this tenant: Microsoft names another identity provider in idp, or the
// optional claim acct is not 0. A token without idp is of an account of the tenant.
func (m Microsoft) isGuest(claims map[string]any) bool {
	if idp, given := claims["idp"]; given {
		s, _ := idp.(string)
		s = strings.TrimSuffix(asciiLower(s), "/")
		if s != microsoftIssuer(m.Tenant) && s != "https://sts.windows.net/"+m.Tenant {
			return true
		}
	}
	acct, given := claims["acct"]
	return given && fmt.Sprint(acct) != "0" // a number or a text
}
