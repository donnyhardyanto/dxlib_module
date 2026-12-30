package oidc_sign_in

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	// maxProviderBody bounds each answer of the provider.
	maxProviderBody = 1 << 20
	// metadataTTL is how long the provider's metadata is kept. Its keys are read again when a token names a new one.
	metadataTTL = time.Hour

	googleIssuer = "https://accounts.google.com"
)

// guardedTransport refuses plain http and bounds the answer.
type guardedTransport struct{ next http.RoundTripper }

func (g guardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, fmt.Errorf("the address of the provider must be https, not %s", r.URL.Scheme)
	}
	resp, err := g.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, maxProviderBody), resp.Body}
	return resp, nil
}

// newHTTPClient never follows a redirect: the code and the secret go to the address of the metadata only.
func newHTTPClient(c Config) *http.Client {
	return &http.Client{Transport: guardedTransport{c.Transport}, Timeout: c.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// metadata is what the provider publishes about itself.
type metadata struct {
	issuer    string
	endpoint  oauth2.Endpoint
	keys      oidc.KeySet
	fetchedAt time.Time
}

type metadataCache struct {
	client  *http.Client
	timeout time.Duration
	// turn holds one value while a caller reads or fetches: a lock that a caller can stop waiting for.
	turn chan struct{}
	last *metadata
}

func newMetadataCache(client *http.Client, timeout time.Duration) *metadataCache {
	return &metadataCache{client: client, timeout: timeout, turn: make(chan struct{}, 1)}
}

// get waits for its turn and fetches within one timeout, so a provider that does not answer cannot make a long queue.
func (m *metadataCache) get(ctx context.Context, issuer string, now time.Time) (*metadata, error) {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	select {
	case m.turn <- struct{}{}:
		defer func() { <-m.turn }()
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for the metadata of the provider %s, which another sign-in is reading: %w", issuer, ctx.Err())
	}
	if m.last != nil && m.last.issuer == issuer && now.Sub(m.last.fetchedAt) < metadataTTL {
		return m.last, nil
	}
	if err := checkHTTPS(issuer); err != nil {
		return nil, fmt.Errorf("the issuer of the provider: %w", err)
	}
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, m.client), issuer)
	if err != nil {
		return nil, fmt.Errorf("reading the metadata of the provider %s: %s", issuer, truncate(err.Error(), 500))
	}
	var more struct {
		JWKS        string   `json:"jwks_uri"`
		AuthMethods []string `json:"token_endpoint_auth_methods_supported"`
	}
	if err := p.Claims(&more); err != nil {
		return nil, fmt.Errorf("reading the metadata of the provider %s: %w", issuer, err)
	}
	e := p.Endpoint()
	for _, a := range []struct{ name, address string }{{"authorization_endpoint", e.AuthURL}, {"token_endpoint", e.TokenURL}, {"jwks_uri", more.JWKS}} {
		if u, err := url.Parse(a.address); err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("the metadata of the provider %s: %s %q is not an https address", issuer, a.name, truncate(a.address, 200))
		}
	}
	if e.AuthStyle, err = authStyle(more.AuthMethods); err != nil {
		return nil, fmt.Errorf("the metadata of the provider %s: %w", issuer, err)
	}
	m.last = &metadata{issuer: issuer, endpoint: e, fetchedAt: now,
		keys: oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), m.client), more.JWKS)}
	return m.last, nil
}

// authStyle says how the secret is sent. It is never found out by trial: a trial sends the code twice.
func authStyle(methods []string) (oauth2.AuthStyle, error) {
	post := false
	for _, m := range methods {
		switch m {
		case "client_secret_basic":
			return oauth2.AuthStyleInHeader, nil
		case "client_secret_post":
			post = true
		}
	}
	if post {
		return oauth2.AuthStyleInParams, nil
	}
	if len(methods) == 0 { // the default of OpenID Connect Discovery 1.0
		return oauth2.AuthStyleInHeader, nil
	}
	return 0, fmt.Errorf("the token endpoint takes a client secret neither as client_secret_basic nor as client_secret_post, only %q", methods)
}

var errorCodePattern = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,64}$`)

// errorCode gives an OAuth error code of the provider or of the browser when it is one, and nothing else of it.
func errorCode(s string) string {
	if errorCodePattern.MatchString(s) {
		return s
	}
	return "(an error code that is not readable)"
}

// redact takes the given values out of a text, also in the forms that a request holds them in.
func redact(text string, values ...string) string {
	for _, v := range values {
		if v == "" {
			continue
		}
		for _, form := range []string{v, url.QueryEscape(v), base64.StdEncoding.EncodeToString([]byte(v))} {
			text = strings.ReplaceAll(text, form, "[removed]")
		}
	}
	return text
}

// exchange trades the code for the ID token. Its errors never hold the answer of the provider, which can hold a token.
func (s *SignIn) exchange(ctx context.Context, md *metadata, code, verifier string) (string, error) {
	secret, err := s.cfg.ClientSecret(ctx)
	if err != nil {
		return "", fmt.Errorf("the client secret could not be read: %w", err)
	}
	if secret == "" {
		return "", errors.New("the client secret is empty")
	}
	tok, err := s.oauth(md, secret).Exchange(oidc.ClientContext(ctx, s.client), code, oauth2.VerifierOption(verifier))
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		status := 0
		if re.Response != nil {
			status = re.Response.StatusCode
		}
		why := ""
		if re.ErrorCode != "" {
			why = " " + errorCode(re.ErrorCode)
		}
		return "", fmt.Errorf("the token endpoint %s refused the code: HTTP %d%s", md.endpoint.TokenURL, status, why)
	}
	if err != nil {
		return "", fmt.Errorf("the code could not be exchanged at %s: %s", md.endpoint.TokenURL, redact(err.Error(), secret, code, verifier))
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return "", fmt.Errorf("the token endpoint %s gave no ID token", md.endpoint.TokenURL)
	}
	return raw, nil
}

func (s *SignIn) oauth(md *metadata, secret string) *oauth2.Config {
	scopes := []string{oidc.ScopeOpenID, "email"}
	if s.cfg.Microsoft != nil {
		scopes = append(scopes, "profile") // without it the token has no oid
	}
	return &oauth2.Config{ClientID: s.cfg.ClientID, ClientSecret: secret, Endpoint: md.endpoint, RedirectURL: s.cfg.RedirectURL, Scopes: scopes}
}

// identity is what a checked ID token says about the person.
type identity struct {
	Subject       string
	Organization  string
	Email         string
	EmailVerified bool
	// HostedDomain is the hd claim, for Google's rule on email addresses.
	HostedDomain string
	// noLink, when set, is why this identity never gets a first link by email.
	noLink error
}

// verify checks the ID token and reads the claims that the provider's row names.
func (s *SignIn) verify(ctx context.Context, md *metadata, p Provider, raw, nonce string) (identity, error) {
	var id identity
	v := oidc.NewVerifier(md.issuer, md.keys, &oidc.Config{ClientID: s.cfg.ClientID, SupportedSigningAlgs: []string{oidc.RS256, oidc.ES256}, Now: s.now})
	t, err := v.Verify(oidc.ClientContext(ctx, s.client), raw)
	if err != nil {
		values := []string{raw}
		for _, part := range strings.Split(raw, ".") {
			if len(part) >= 8 { // a shorter part is no token, and taking it out would break the words of the reason
				values = append(values, part)
			}
		}
		return id, fmt.Errorf("the ID token did not verify: %s", truncate(redact(err.Error(), values...), 500))
	}
	if subtle.ConstantTimeCompare([]byte(t.Nonce), []byte(nonce)) != 1 {
		return id, errors.New("the ID token has another nonce than this sign-in")
	}
	claims := map[string]any{}
	if err := t.Claims(&claims); err != nil {
		return id, errors.New("the claims of the ID token are not readable")
	}
	azp, given := claims["azp"]
	if (given || len(t.Audience) > 1) && azp != s.cfg.ClientID {
		return id, errors.New("the ID token was given to another client (azp)")
	}
	text := func(name string) string {
		v, _ := claims[name].(string)
		return v
	}
	id.Subject = text(p.UserClaim)
	if id.Subject == "" || len(id.Subject) > maxSubjectLength {
		return id, fmt.Errorf("the ID token has no usable claim %q, which names the user", p.UserClaim)
	}
	if p.OrganizationClaim != "" {
		id.Organization = text(p.OrganizationClaim)
	}
	id.Email, id.HostedDomain = text("email"), text("hd")
	// Some providers write the boolean as a text.
	id.EmailVerified = claims["email_verified"] == true || claims["email_verified"] == "true"
	if want := s.cfg.RequiredOrganization; want != "" {
		if p.OrganizationClaim == "" {
			return id, fmt.Errorf("the organization %q is required, but the provider %s names no organization claim", want, p.NameID)
		}
		if id.Organization == "" {
			return id, fmt.Errorf("the ID token has no claim %q, and the organization %q is required", p.OrganizationClaim, want)
		}
		if asciiLower(id.Organization) != asciiLower(want) {
			return id, fmt.Errorf("the ID token is of the organization %q, and %q is required", truncate(id.Organization, 200), want)
		}
	}
	if s.cfg.Microsoft != nil {
		if err := s.cfg.Microsoft.readClaims(&id, claims); err != nil {
			return id, err
		}
	}
	return id, nil
}

const (
	maxSubjectLength = 255
	maxEmailLength   = 320
)

// changeableClaims can move from one person to another, so none of them may name the user.
var changeableClaims = map[string]bool{"": true, "email": true, "preferred_username": true, "upn": true, "unique_name": true, "name": true}

// checkEmail says whether the address of the token may make a first link.
func (id identity) checkEmail(issuer string) error {
	if id.noLink != nil {
		return id.noLink
	}
	if id.Email == "" || len(id.Email) > maxEmailLength {
		return errors.New("no user is linked to this identity, and the ID token has no usable email address for a first link")
	}
	if !id.EmailVerified {
		return errors.New("no user is linked to this identity, and the provider did not verify the email address")
	}
	if issuer == googleIssuer && id.HostedDomain == "" && !strings.HasSuffix(asciiLower(id.Email), "@gmail.com") {
		return errors.New("no user is linked to this identity, and Google does not vouch for this email address: it is not of gmail.com and the ID token has no hd claim")
	}
	return nil
}

// asciiLower folds A to Z only. Other letters keep their case, so no two different addresses become the same.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
