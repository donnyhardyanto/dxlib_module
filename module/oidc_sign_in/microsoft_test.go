package oidc_sign_in

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
)

const otherTenant = "99999999-2222-4333-8444-55555555bbbb"

func TestMicrosoftLinksTheTenantAndTheObjectID(t *testing.T) {
	r := newRig(t, msIssuer, func(c *Config) { c.Microsoft = &Microsoft{Tenant: strings.ToUpper(msTenant)} })
	if _, err := r.signInAll(); err != nil {
		t.Fatal(err)
	}
	want := MemoryIdentity{ProviderID: 7, UserUUID: r.alice, Subject: msOID, Organization: msTenant}
	if len(r.store.Identities) != 1 || r.store.Identities[0] != want {
		t.Fatalf("identities %+v, want %+v", r.store.Identities, want)
	}
	// Another person whom the administrator gave the same address.
	r.sessions.made = nil
	r.provider.claims = set("oid", "aaaaaaaa-bbbb-4ccc-8ddd-ffffffffffff")
	_, err := r.signInAll()
	r.mustRefuse(err, ErrOtherSubject.Error())
	// The linked person with other addresses.
	r.provider.claims = func(c map[string]any) { c["email"], c["preferred_username"] = "new@example.test", "new@example.test" }
	if res, err := r.signInAll(); err != nil || res.Session.UserUUID != r.alice {
		t.Fatal(err)
	}
	// The other tenant is refused also after the link.
	r.sessions.made = nil
	r.provider.claims = set("tid", otherTenant)
	_, err = r.signInAll()
	r.mustRefuse(err, "of the organization")
}

func TestMicrosoftTokens(t *testing.T) {
	const guest = "it is a guest of the tenant"
	for name, x := range map[string]struct {
		claims map[string]any // nil takes the claim out
		reason string         // empty: the user is linked
	}{
		"another tid":                   {map[string]any{"tid": otherTenant}, "of the organization"},
		"no tid":                        {map[string]any{"tid": nil}, `no claim "tid"`},
		"no oid":                        {map[string]any{"oid": nil}, `no usable claim "oid"`},
		"oid is no UUID":                {map[string]any{"oid": "alice"}, "not a UUID"},
		"oid is the zero UUID":          {map[string]any{"oid": "00000000-0000-0000-0000-000000000000"}, "not a UUID"},
		"issuer of another tenant":      {map[string]any{"iss": microsoftIssuer(otherTenant)}, "issued by a different provider"},
		"issuer and tid of another":     {map[string]any{"iss": microsoftIssuer(otherTenant), "tid": otherTenant}, "issued by a different provider"},
		"the user name when no email":   {map[string]any{"email": nil, "preferred_username": "Alice@example.test"}, ""},
		"the email before the name":     {map[string]any{"email": "nobody@example.test", "preferred_username": "alice@example.test"}, ErrUnknownUser.Error()},
		"a user name that is a phone":   {map[string]any{"email": nil, "preferred_username": "+3100000000"}, "no usable email"},
		"no address at all":             {map[string]any{"email": nil, "preferred_username": nil}, "no usable email"},
		"verified":                      {map[string]any{"email_verified": true}, ""},
		"idp of another tenant":         {map[string]any{"idp": "https://sts.windows.net/" + otherTenant + "/"}, guest},
		"idp of personal accounts":      {map[string]any{"idp": "live.com"}, guest},
		"idp is no text":                {map[string]any{"idp": 1}, guest},
		"idp is this tenant":            {map[string]any{"idp": "https://sts.windows.net/" + msTenant + "/"}, ""},
		"idp is the issuer":             {map[string]any{"idp": msIssuer}, ""},
		"acct of a guest":               {map[string]any{"acct": 1}, guest},
		"acct of a guest, as a text":    {map[string]any{"acct": "1"}, guest},
		"acct of a member":              {map[string]any{"acct": 0}, ""},
		"acct of a member, as a text":   {map[string]any{"acct": "0"}, ""},
		"oid in capitals is the same":   {map[string]any{"oid": strings.ToUpper(msOID)}, ""},
		"the claim sub is not the user": {map[string]any{"sub": nil}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, msIssuer, nil)
			r.provider.claims = func(c map[string]any) {
				maps.Copy(c, x.claims)
				maps.DeleteFunc(c, func(_ string, v any) bool { return v == nil })
			}
			_, err := r.signInAll()
			if x.reason != "" {
				r.mustRefuse(err, x.reason)
				if len(r.store.Identities) != 0 {
					t.Fatalf("identities %+v", r.store.Identities)
				}
				return
			}
			if err != nil || len(r.store.Identities) != 1 || r.store.Identities[0].Subject != msOID {
				t.Fatalf("%v, identities %+v", err, r.store.Identities)
			}
		})
	}
}

func TestMicrosoftGuestSignsInWithALinkOfTheAdministrator(t *testing.T) {
	r := newRig(t, msIssuer, nil)
	r.link(r.alice, msOID, false)
	r.provider.claims = set("idp", "https://sts.windows.net/"+otherTenant+"/")
	if _, err := r.signInAll(); err != nil {
		t.Fatal(err)
	}
}

func TestMicrosoftConfigIsChecked(t *testing.T) {
	f := newFakeProvider(t, msIssuer)
	try := func(change func(*Config)) error {
		c := testConfig(f)
		change(&c)
		_, err := New(c, noConnection{}, &MemoryStore{}, &fakeSessions{}, &fakeAccounts{}, &auth_audit.Memory{})
		return err
	}
	for _, tenant := range []string{"", "common", "organizations", "consumers", "Common", "example.test", " " + msTenant, "{" + msTenant + "}", "urn:uuid:" + msTenant,
		strings.ReplaceAll(msTenant, "-", ""), msTenant + "/", "00000000-0000-0000-0000-000000000000", microsoftPersonalTenant, strings.ToUpper(microsoftPersonalTenant)} {
		if err := try(func(c *Config) { c.Microsoft = &Microsoft{Tenant: tenant} }); err == nil || !strings.Contains(err.Error(), "Config.Microsoft.Tenant") {
			t.Errorf("tenant %q: error %v", tenant, err)
		}
	}
	if err := try(func(c *Config) { c.RequiredOrganization = otherTenant }); err == nil || !strings.Contains(err.Error(), "RequiredOrganization") {
		t.Errorf("two organizations: error %v", err)
	}
	if err := try(func(*Config) {}); err != nil {
		t.Error(err)
	}
}

func TestMicrosoftNeedsTheProviderOfTheTenant(t *testing.T) {
	for column, change := range map[string]func(*Provider){
		"issuer_address":          func(p *Provider) { p.Issuer = microsoftIssuer(otherTenant) },
		"user_claim_name":         func(p *Provider) { p.UserClaim = "sub" },
		"organization_claim_name": func(p *Provider) { p.OrganizationClaim = "" },
	} {
		r := newRig(t, msIssuer, nil)
		change(&r.store.Providers[0])
		if _, err := r.signIn.BeginSignIn(context.Background(), ""); err == nil || errors.Is(err, ErrReturnPath) || !strings.Contains(err.Error(), column) {
			t.Errorf("%s: error %v", column, err)
		}
	}
}
