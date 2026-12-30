package oidc_sign_in

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/donnyhardyanto/dxlib/log"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
	"github.com/donnyhardyanto/dxlib_module/v2/module/session"
)

// SignIn runs the sign-in with one provider.
type SignIn struct {
	cfg      Config
	client   *http.Client
	metadata *metadataCache
	states   stateStore
	store    IdentityStore
	sessions session.Store
	accounts Accounts
	audit    auth_audit.Sink
	now      func() time.Time
}

// New returns a sign-in with one provider. conn keeps the states in Valkey (credentials.RedisConnection); store keeps
// the provider and the identities; sessions starts the session; accounts answers whether a user may log in and whether
// they have a password; audit receives every link and failure. All are required. New makes no request: the provider is
// read at the first BeginSignIn.
func New(cfg Config, conn Connection, store IdentityStore, sessions session.Store, accounts Accounts, audit auth_audit.Sink) (*SignIn, error) {
	if conn == nil || store == nil || sessions == nil || accounts == nil || audit == nil {
		return nil, errors.New("oidc_sign_in: New needs a Connection, an IdentityStore, a session.Store, Accounts and an audit Sink")
	}
	c, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}
	client := newHTTPClient(c)
	return &SignIn{cfg: c, client: client, metadata: newMetadataCache(client, c.Timeout), states: valkeyStates{conn: conn, prefix: c.KeyPrefix},
		store: store, sessions: sessions, accounts: accounts, audit: audit, now: time.Now}, nil
}

// Start is what the browser needs to go to the provider.
type Start struct {
	// URL is the address at the provider: answer with a redirect (302 or 303) to it.
	URL string
	// Cookie binds the sign-in to this browser: set it in the same answer.
	Cookie *http.Cookie
}

// Result is a finished sign-in.
type Result struct {
	// Token is the session token, for the session cookie only.
	Token   string
	Session *session.Session
	// ReturnPath is the page BeginSignIn was given. Go there with WriteContinue, not with a redirect.
	ReturnPath string
}

func (s *SignIn) provider(ctx context.Context) (Provider, *metadata, error) {
	p, err := s.store.Provider(ctx, s.cfg.Provider)
	if err != nil {
		return p, nil, fmt.Errorf("reading the provider %q: %w", s.cfg.Provider, err)
	}
	if s.cfg.Microsoft != nil {
		if err := s.cfg.Microsoft.checkProvider(p); err != nil {
			return p, nil, err
		}
	}
	if changeableClaims[p.UserClaim] {
		return p, nil, fmt.Errorf("the provider %s names the user by the claim %q, which can change or move to another person; use sub", p.NameID, p.UserClaim)
	}
	md, err := s.metadata.get(ctx, p.Issuer, s.now())
	return p, md, err
}

// BeginSignIn starts a sign-in. returnPath is the page of the own site to open afterwards: a path that starts with one
// slash, "/" when it is empty; ErrReturnPath for anything else. One browser runs one sign-in at a time: a second start
// replaces the cookie, and the first one is then refused.
//
// Anyone may call it, so the service must rate-limit the endpoint, per client address. Its errors are not audited: no
// user and no answer exist yet. They name the cause: show the browser a general error and log the text.
func (s *SignIn) BeginSignIn(ctx context.Context, returnPath string) (*Start, error) {
	back, err := checkReturnPath(returnPath)
	if err != nil {
		return nil, err
	}
	p, md, err := s.provider(ctx)
	if err != nil {
		return nil, fmt.Errorf("oidc_sign_in: starting the sign-in: %w", err)
	}
	var random [4]string
	for i := range random {
		if random[i], err = newRandom(); err != nil {
			return nil, err
		}
	}
	state, nonce, verifier, browser := random[0], random[1], random[2], random[3]
	v, err := json.Marshal(stateRecord{Provider: p.NameID, Issuer: p.Issuer, Nonce: nonce, Verifier: verifier, ReturnPath: back, Browser: hashHex(browser)})
	if err != nil {
		return nil, fmt.Errorf("oidc_sign_in: encoding the state: %w", err)
	}
	if err := s.states.put(ctx, state, v, s.cfg.StateTTL); err != nil {
		return nil, fmt.Errorf("oidc_sign_in: the state could not be stored in Valkey: %w", err)
	}
	options := []oauth2.AuthCodeOption{oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)}
	if p.OrganizationClaim == "hd" && s.cfg.RequiredOrganization != "" {
		// Only a hint for the provider's page: the claim of the ID token is what is checked.
		options = append(options, oauth2.SetAuthURLParam("hd", s.cfg.RequiredOrganization))
	}
	return &Start{URL: s.oauth(md, "").AuthCodeURL(state, options...), Cookie: cookie(browser, int(s.cfg.StateTTL/time.Second))}, nil
}

// cookie is SameSite=Lax: the browser must send it when the provider sends the person back.
func cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: CookieName, Value: value, Path: "/", MaxAge: maxAge, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

// FinishSignIn checks the answer of the provider in r, the GET request to Config.RedirectURL, and starts the session.
// On success set the session cookie and call WriteContinue. On any error call WriteRefused: the reason is in the log
// and in the audit record. A refusal wraps ErrRefused; a failure of the session store is returned as
// session.Store.Create gives it (Create audits it).
func (s *SignIn) FinishSignIn(ctx context.Context, r *http.Request, client Client) (*Result, error) {
	d := map[string]string{"auth_method": AuthMethod, "provider": s.cfg.Provider, "client_address": client.Address, "user_agent": truncate(client.UserAgent, 256)}
	user := User{}
	refuse := func(cause error) (*Result, error) { return nil, s.refuse(ctx, user.UUID, cause, d) }

	if r.Method != http.MethodGet {
		return refuse(fmt.Errorf("the answer of the provider came as %s, not GET", errorCode(r.Method)))
	}
	q := r.URL.Query()
	one := func(name string) (string, error) {
		if len(q[name]) != 1 || q[name][0] == "" {
			return "", fmt.Errorf("the answer of the provider has no single %s", name)
		}
		return q[name][0], nil
	}
	state, err := one("state")
	if err != nil {
		return refuse(err)
	}
	rec, err := s.takeState(ctx, state)
	if err != nil {
		return refuse(err)
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		return refuse(errors.New("the browser has no sign-in cookie, so the sign-in was started in another browser"))
	}
	if subtle.ConstantTimeCompare([]byte(hashHex(c.Value)), []byte(rec.Browser)) != 1 {
		return refuse(errors.New("the sign-in cookie does not match the state, so the sign-in was started in another browser or started again"))
	}
	if q.Has("error") {
		return refuse(fmt.Errorf("the provider answered %s", errorCode(q.Get("error"))))
	}
	code, err := one("code")
	if err != nil {
		return refuse(err)
	}
	p, md, err := s.provider(ctx)
	if err != nil {
		return refuse(err)
	}
	if rec.Provider != p.NameID || rec.Issuer != p.Issuer {
		return refuse(fmt.Errorf("the sign-in was started with the provider %q at %q, not with %q at %q", rec.Provider, rec.Issuer, p.NameID, p.Issuer))
	}
	raw, err := s.exchange(ctx, md, code, rec.Verifier)
	if err != nil {
		return refuse(err)
	}
	id, err := s.verify(ctx, md, p, raw, rec.Nonce)
	if err != nil {
		return refuse(err)
	}
	d["provider_user_id"] = id.Subject
	user, err = s.findUser(ctx, p, id, d)
	if err != nil {
		return refuse(err)
	}
	if u, err := uuid.Parse(user.UUID); err != nil || u == uuid.Nil {
		return refuse(fmt.Errorf("the store gave %q, which is not a user uuid", truncate(user.UUID, 64)))
	}
	profile, err := s.accounts.LoginProfile(ctx, user.UUID)
	if err != nil {
		return refuse(fmt.Errorf("the account may not log in: %w", err))
	}
	token, sess, err := s.sessions.Create(ctx, session.LoginInfo{UserUUID: user.UUID, AuthMethod: AuthMethod, Profile: profile,
		ClientAddress: client.Address, UserAgent: client.UserAgent, AuditDetail: map[string]string{"provider": p.NameID, "provider_user_id": id.Subject}})
	if err != nil {
		return nil, fmt.Errorf("oidc_sign_in: the identity was accepted, but the session could not be started: %w", err)
	}
	return &Result{Token: token, Session: sess, ReturnPath: rec.ReturnPath}, nil
}

// takeState reads and deletes the state in one step, so it is used once even when the answer is refused.
func (s *SignIn) takeState(ctx context.Context, state string) (*stateRecord, error) {
	if err := checkRandom(state); err != nil {
		return nil, fmt.Errorf("the state of the answer: %w", err)
	}
	v, err := s.states.take(ctx, state)
	if err != nil {
		return nil, fmt.Errorf("the state could not be read from Valkey: %w", err)
	}
	if v == nil {
		return nil, errors.New("the state is unknown, already used or expired")
	}
	var rec stateRecord
	if err := json.Unmarshal(v, &rec); err != nil {
		return nil, errors.New("the stored state is not readable")
	}
	return &rec, nil
}

// findUser gives the user of the identity, and links one by email when there is no link yet.
func (s *SignIn) findUser(ctx context.Context, p Provider, id identity, d map[string]string) (User, error) {
	user, err := s.store.ByIdentity(ctx, p, id.Subject)
	if err == nil || !errors.Is(err, ErrUnknownUser) {
		return user, err
	}
	d["email"] = truncate(id.Email, maxEmailLength)
	if err := id.checkEmail(p.Issuer); err != nil {
		return User{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	return s.store.LinkByEmail(ctx, p, Link{Subject: id.Subject, Organization: id.Organization, Email: id.Email}, func(u User) error {
		if !s.cfg.LinkUsersWithPassword {
			has := u.HasPassword
			if !has {
				var err error
				if has, err = s.accounts.HasPassword(ctx, u.UUID); err != nil {
					return fmt.Errorf("whether the user has a password could not be read: %w", err)
				}
			}
			if has {
				return ErrHasPassword
			}
		}
		// Written before the link is stored: no link exists without its audit record.
		if err := s.audit.Write(ctx, auth_audit.Event{Time: s.now(), Kind: auth_audit.CredentialRegistered, UserUUID: u.UUID, Outcome: auth_audit.OutcomeOK, Detail: d}); err != nil {
			return fmt.Errorf("the audit record of the link could not be written: %w", err)
		}
		return nil
	})
}

// refuse logs and audits a refused sign-in and returns its error, which wraps ErrRefused and the cause. The audit record
// is written also when the caller's context has ended, for example because the browser has gone.
func (s *SignIn) refuse(ctx context.Context, userUUID string, cause error, d map[string]string) error {
	err := fmt.Errorf("%w: sign-in with %s refused: %w", ErrRefused, s.cfg.Provider, cause)
	log.Log.Warnf("%s (user %q, client address %q)", err, userUUID, d["client_address"])
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.OperationTimeout)
	defer cancel()
	if aerr := s.audit.Write(ctx, auth_audit.Event{Time: s.now(), Kind: auth_audit.LoginFailed, UserUUID: userUUID, Outcome: auth_audit.OutcomeFailed, Reason: err.Error(), Detail: d}); aerr != nil {
		return errors.Join(err, fmt.Errorf("oidc_sign_in: the audit record of this refusal could not be written: %w", aerr))
	}
	return err
}
