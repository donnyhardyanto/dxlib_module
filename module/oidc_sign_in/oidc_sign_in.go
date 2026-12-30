// Package oidc_sign_in signs a user in with an OpenID Connect provider, for example Google, and starts a session
// through session.Store with the auth method "oidc". It uses the authorization code flow with PKCE (S256), a state and
// a nonce, on github.com/coreos/go-oidc/v3 and golang.org/x/oauth2.
//
// BeginSignIn gives the address at the provider and a cookie that binds the sign-in to this browser. The state, the
// nonce and the PKCE verifier are 256 random bits each. They are kept in Valkey for at most ten minutes under
// Config.KeyPrefix + "s:" + SHA-256(state), and FinishSignIn takes them (reads and deletes them in one step) before any
// check, so a state works one time, also when a later check fails.
//
// FinishSignIn checks the ID token (signature with RS256 or ES256 by the provider's published keys, issuer, audience,
// expiry, nonce, and the organization when Config.RequiredOrganization is set) and finds the user by the provider and
// the user id in the token. An email address is used one time only: to link a user who has no identity at the provider
// yet. For that link the provider must say that the email is verified (Microsoft: see below), exactly one user must have
// it, and the user must be active and have no password (Config.LinkUsersWithPassword lifts the last one). A link that
// was removed does not come back by email. After the link the email decides nothing.
//
// Every refusal wraps ErrRefused. Its text, the log and the audit record hold the real reason, and never the client
// secret, the code or a token. The browser gets WriteRefused, which takes no reason, so it is the same for all of them.
//
// Google's rules, from "OpenID Connect" at developers.google.com/identity/openid-connect: Google vouches for an email
// address only when it ends in @gmail.com or when the token has the hd claim. Another address does not make a link.
//
// BeginSignIn is called before any sign-in, so anyone can call it, and each call keeps a record in Valkey for
// Config.StateTTL: rate-limit the endpoint that calls it, per client address.
//
// Microsoft's rules, with Config.Microsoft, from "ID token claims reference" at
// learn.microsoft.com/en-us/entra/identity-platform/id-token-claims-reference (updated 2026-12-05, read 2026-12-30; acct
// is from "Optional claims reference" next to it): tid is the tenant and oid the user, and neither changes; oid and
// preferred_username need the scope profile; email and preferred_username can change and are not guaranteed to be
// correct. So the issuer and tid must be of the one tenant in Config, and the user is linked by tid and oid. Microsoft does
// not say for each account that the email is verified: for the first link, and only then, this package trusts the
// administrator of that tenant for the address in email, or in preferred_username when there is no email. A guest of the
// tenant (idp names another one, or acct is 1) gets no link by email, because another organization controls the address.
//
// The providers and the identities are kept by an IdentityStore: DBStore reads the tables user_identity_provider and
// user_identity of the schema user_management; MemoryStore is for tests.
package oidc_sign_in

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib_module/v2/module/session"
)

// AuthMethod is the session's auth method after a sign-in with OpenID Connect.
const AuthMethod = "oidc"

// Provider is one row of user_identity_provider.
type Provider struct {
	ID int64
	// NameID is the provider's own name in the service, for example "GOOGLE".
	NameID string
	// Issuer is the issuer exactly as the provider writes it, for example "https://accounts.google.com".
	Issuer string
	// UserClaim names the claim that holds the user, "sub" for most providers and "oid" for Microsoft. A claim that a
	// person or an administrator can change (email, preferred_username, upn) is refused.
	UserClaim string
	// OrganizationClaim names the claim that holds the organization, "hd" for Google and "tid" for Microsoft. Empty when
	// there is none.
	OrganizationClaim string
}

// User is the user that an identity belongs to.
type User struct {
	UUID string
	// HasPassword is set in LinkByEmail only: the store itself holds a password of the user.
	HasPassword bool
}

// Link is the identity that LinkByEmail stores.
type Link struct {
	// Subject is the user at the provider (the value of Provider.UserClaim).
	Subject string
	// Organization is the value of Provider.OrganizationClaim, or empty.
	Organization string
	// Email is the address the user is looked up with, one time. It passed the rules of the provider for a first link.
	Email string
}

// IdentityStore keeps the providers and the identities. A removed provider or identity is never used.
type IdentityStore interface {
	// Provider returns the provider with this name. ErrUnknownProvider when there is none.
	Provider(ctx context.Context, nameID string) (Provider, error)
	// ByIdentity returns the user linked to the subject at the provider. ErrUnknownUser when there is no link;
	// ErrNotActive, together with the user, when the user is not active.
	ByIdentity(ctx context.Context, p Provider, subject string) (User, error)
	// LinkByEmail finds the one user with the address (compared without the case of A to Z) and links them to the
	// subject. Before the link is stored, and while no other LinkByEmail of the same user can run, it calls allow;
	// an error from allow refuses the link and is returned. It returns the user with every error that concerns one.
	// ErrUnknownUser, ErrEmailNotUnique, ErrNotActive, ErrOtherSubject and ErrLinkRemoved are its refusals. When the
	// same link was stored by another sign-in at the same moment, it returns the user without calling allow.
	LinkByEmail(ctx context.Context, p Provider, l Link, allow func(User) error) (User, error)
}

// Accounts is the service's side of a sign-in. A type that implements passkey.Accounts implements it too.
type Accounts interface {
	// LoginProfile returns the profile the session starts with, read from the authoritative store. An error refuses
	// the sign-in: return one when the user is disabled, deleted or locked, or the store failed. Its text goes into
	// the audit record.
	LoginProfile(ctx context.Context, userUUID string) (session.Profile, error)
	// HasPassword reports whether the user can log in with a password. Asked before a link by email, unless
	// Config.LinkUsersWithPassword is set; an error refuses the link.
	HasPassword(ctx context.Context, userUUID string) (bool, error)
}

// Client describes the caller, for the session and the audit record.
type Client struct {
	Address   string
	UserAgent string
}

var (
	// ErrRefused wraps every sign-in that did not pass. Answer it with WriteRefused; the text is for the log. It
	// wraps its cause as well, so test for ErrRefused before any other error.
	ErrRefused = errors.New("oidc_sign_in: not accepted")
	// ErrReturnPath: the page to return to is not a path of the own site. BeginSignIn returns it; answer it as 400.
	ErrReturnPath = errors.New("oidc_sign_in: the return address must be a path of the own site")
	// ErrUnknownProvider: the store has no such provider, or it was removed.
	ErrUnknownProvider = errors.New("oidc_sign_in: unknown provider")

	// The causes of a refusal, for the log and for tests. Never tell them to the browser.
	ErrUnknownUser    = errors.New("no user is linked to this identity or has this email address")
	ErrNotActive      = errors.New("the user is not active")
	ErrOtherSubject   = errors.New("the user, or the identity, is linked to another one at this provider")
	ErrLinkRemoved    = errors.New("a link of this user or identity was removed, so an administrator must add it again")
	ErrEmailNotUnique = errors.New("more than one user has this email address")
	ErrHasPassword    = errors.New("the user has a password, so an administrator must add the link")
)

// Config is set by the service.
type Config struct {
	// Provider is the NameID of the provider in the IdentityStore.
	Provider string
	// ClientID is the service's id at the provider.
	ClientID string
	// ClientSecret reads the client secret from the service's secret store. It is called when a code is exchanged,
	// so a rotated secret is used at once. Its error goes into the log: it must not hold the secret.
	ClientSecret func(ctx context.Context) (string, error)
	// RedirectURL is the https address of the endpoint that calls FinishSignIn, exactly as registered at the provider.
	RedirectURL string
	// KeyPrefix starts every Valkey key, for example "myapp:oidc:". Letters, digits and : _ . - only.
	KeyPrefix string
	// RequiredOrganization, when set, refuses each token whose organization claim is missing or is another one. For
	// Google it is the hosted domain, for example "example.test". The case of A to Z does not count.
	RequiredOrganization string
	// Microsoft, when set, makes the provider Microsoft 365 for one tenant. The stored provider must then have the issuer
	// "https://login.microsoftonline.com/<tenant>/v2.0", the user claim "oid" and the organization claim "tid". Leave
	// RequiredOrganization empty: it becomes the tenant.
	Microsoft *Microsoft
	// LinkUsersWithPassword lets the first sign-in link a user who has a password too. Off by default, because then
	// whoever controls the mailbox at the provider gets into the account without its password.
	LinkUsersWithPassword bool
	// StateTTL is how long a sign-in may take. Default and longest 10 minutes.
	StateTTL time.Duration
	// Timeout bounds each request to the provider. Default 10 seconds.
	Timeout time.Duration
	// OperationTimeout bounds a first link, with its password check and its audit record, and the audit record of a
	// refusal, which is written also when the browser has gone. Default 5 seconds.
	OperationTimeout time.Duration
	// Transport carries the requests to the provider, for example through a proxy. Default http.DefaultTransport.
	Transport http.RoundTripper
}

const (
	DefaultStateTTL = 10 * time.Minute
	MaxStateTTL     = 10 * time.Minute
	DefaultTimeout  = 10 * time.Second
	// DefaultOperationTimeout is the default of Config.OperationTimeout.
	DefaultOperationTimeout = 5 * time.Second
	// MaxReturnPathLength bounds the page to return to, in bytes.
	MaxReturnPathLength = 2048
	// CookieName is the cookie that binds a sign-in to its browser.
	CookieName = "__Host-oidc_sign_in"
)

var keyPrefixPattern = regexp.MustCompile(`^[A-Za-z0-9:_.\-]{1,64}$`)

func (c Config) withDefaults() (Config, error) {
	if !keyPrefixPattern.MatchString(c.KeyPrefix) {
		return c, fmt.Errorf("oidc_sign_in: Config.KeyPrefix %q must be 1 to 64 letters, digits or : _ . -", c.KeyPrefix)
	}
	if c.Provider == "" || c.ClientID == "" || c.ClientSecret == nil {
		return c, errors.New("oidc_sign_in: Config needs Provider, ClientID and ClientSecret")
	}
	if err := checkHTTPS(c.RedirectURL); err != nil {
		return c, fmt.Errorf("oidc_sign_in: Config.RedirectURL: %w", err)
	}
	if c.RequiredOrganization != strings.TrimSpace(c.RequiredOrganization) {
		return c, fmt.Errorf("oidc_sign_in: Config.RequiredOrganization %q has space around it", c.RequiredOrganization)
	}
	if c.Microsoft != nil {
		if c.RequiredOrganization != "" {
			return c, fmt.Errorf("oidc_sign_in: Config.RequiredOrganization %q must be empty with Config.Microsoft, whose tenant is the required one", c.RequiredOrganization)
		}
		m, err := c.Microsoft.checked()
		if err != nil {
			return c, err
		}
		c.Microsoft, c.RequiredOrganization = m, m.Tenant
	}
	if c.StateTTL == 0 {
		c.StateTTL = DefaultStateTTL
	}
	if c.StateTTL < time.Second || c.StateTTL > MaxStateTTL {
		return c, fmt.Errorf("oidc_sign_in: Config.StateTTL %s must be between 1s and %s", c.StateTTL, MaxStateTTL)
	}
	if c.Timeout == 0 {
		c.Timeout = DefaultTimeout
	}
	if c.Timeout < 0 {
		return c, fmt.Errorf("oidc_sign_in: Config.Timeout %s must not be negative", c.Timeout)
	}
	if c.OperationTimeout == 0 {
		c.OperationTimeout = DefaultOperationTimeout
	}
	if c.OperationTimeout < 0 {
		return c, fmt.Errorf("oidc_sign_in: Config.OperationTimeout %s must not be negative", c.OperationTimeout)
	}
	if c.Transport == nil {
		c.Transport = http.DefaultTransport
	}
	return c, nil
}

// checkHTTPS refuses anything but an absolute https address without user, query or fragment.
func checkHTTPS(address string) error {
	u, err := url.Parse(address)
	if err != nil {
		return fmt.Errorf("%q is not an address", truncate(address, 200))
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(address, "#") {
		return fmt.Errorf("%q must be an https address without a user, a query or a fragment", truncate(address, 200))
	}
	return nil
}

// checkReturnPath gives the path to return to, "/" for an empty one. It accepts printable ASCII only: a browser drops a
// tab or a line break and reads a backslash as a slash, so each of them could turn a path into another site.
func checkReturnPath(p string) (string, error) {
	if p == "" {
		return "/", nil
	}
	if len(p) > MaxReturnPathLength {
		return "", fmt.Errorf("%w: it is longer than %d bytes", ErrReturnPath, MaxReturnPathLength)
	}
	for i := 0; i < len(p); i++ {
		if p[i] <= ' ' || p[i] > '~' || p[i] == '\\' {
			return "", fmt.Errorf("%w: it holds a space, a backslash, a control character or a character that is not ASCII", ErrReturnPath)
		}
	}
	u, err := url.Parse(p)
	if err != nil || p[0] != '/' || strings.HasPrefix(p, "//") || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "", fmt.Errorf("%w: %q", ErrReturnPath, truncate(p, 200))
	}
	return p, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
