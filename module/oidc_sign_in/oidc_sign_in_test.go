package oidc_sign_in

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
)

// forBothProviders runs a test for a provider that follows the standard, as Google does, and for Microsoft.
func forBothProviders(t *testing.T, test func(t *testing.T, issuer string)) {
	for name, issuer := range map[string]string{"standard": testIssuer, "Microsoft": msIssuer} {
		t.Run(name, func(t *testing.T) { test(t, issuer) })
	}
}

func TestFirstSignInLinksAndTheNextOneDoesNotNeedTheEmail(t *testing.T) {
	forBothProviders(t, func(t *testing.T, issuer string) {
		r := newRig(t, issuer, nil)
		res, err := r.signInAll()
		if err != nil {
			t.Fatal(err)
		}
		if res.Token != "session-token" || res.Session.UserUUID != r.alice || res.Session.AuthMethod != "oidc" || res.ReturnPath != "/home" {
			t.Fatalf("result %+v", res)
		}
		if l := r.sessions.made[0]; l.ClientAddress != "192.0.2.7" || l.UserAgent != "test" || l.AuditDetail["provider_user_id"] != r.subject {
			t.Fatalf("login info %+v", l)
		}
		if len(r.store.Identities) != 1 || r.store.Identities[0].UserUUID != r.alice || r.store.Identities[0].Subject != r.subject {
			t.Fatalf("identities %+v", r.store.Identities)
		}
		if ev := r.audit.OfKind(auth_audit.CredentialRegistered); len(ev) != 1 || ev[0].UserUUID != r.alice || ev[0].Detail["provider"] != "TEST" {
			t.Fatalf("link audit %+v", ev)
		}
		// Another address, not verified, and a user who has a password now: the link alone decides.
		r.accounts.hasPassword[r.alice] = true
		r.provider.claims = func(c map[string]any) { c["email"], c["email_verified"] = "other@example.test", false }
		if res, err = r.signInAll(); err != nil || res.Session.UserUUID != r.alice {
			t.Fatalf("the second sign-in: %v", err)
		}
		if len(r.store.Identities) != 1 {
			t.Fatalf("identities %+v", r.store.Identities)
		}
	})
}

func TestSignInWithES256AndWithTheSecretInTheForm(t *testing.T) {
	forBothProviders(t, func(t *testing.T, issuer string) {
		r := newRig(t, issuer, nil)
		r.provider.sign = func(c map[string]any) string { return signToken("ES256", "ec", ecKey, c) }
		r.provider.metadata = set("token_endpoint_auth_methods_supported", []string{"client_secret_post"})
		if _, err := r.signInAll(); err != nil {
			t.Fatal(err)
		}
		if r.provider.codesUsed != 1 {
			t.Fatalf("the code was sent %d times", r.provider.codesUsed)
		}
	})
}

func TestTokensThatAreRefused(t *testing.T) {
	forBothProviders(t, func(t *testing.T, issuer string) {
		past := time.Now().Add(-time.Minute).Unix()
		rs := func(key any) func(map[string]any) string {
			return func(c map[string]any) string { return signToken("RS256", "rsa", key, c) }
		}
		for name, x := range map[string]struct {
			claims func(map[string]any)
			sign   func(map[string]any) string
			reason string
			// standardOnly: TestMicrosoftTokens has Microsoft's own rule for this claim.
			standardOnly bool
		}{
			"wrong nonce":           {claims: set("nonce", "another"), reason: "another nonce"},
			"no nonce":              {claims: drop("nonce"), reason: "another nonce"},
			"wrong audience":        {claims: set("aud", "client-2"), reason: "expected audience"},
			"another party":         {claims: set("azp", "client-2"), reason: "(azp)"},
			"two audiences, no azp": {claims: set("aud", []string{testClientID, "client-2"}), reason: "(azp)"},
			"wrong issuer":          {claims: set("iss", "https://other.example.test"), reason: "issued by a different provider"},
			"expired":               {claims: set("exp", past), reason: "token is expired"},
			"no expiry":             {claims: drop("exp"), reason: "token is expired"},
			"another key":           {sign: rs(otherKey), reason: "failed to verify signature"},
			"alg none":              {sign: func(c map[string]any) string { return signToken("none", "", nil, c) }, reason: "did not verify"},
			"alg HS256":             {sign: func(c map[string]any) string { return signToken("HS256", "rsa", []byte(testSecret), c) }, reason: "did not verify"},
			"not a token":           {sign: func(map[string]any) string { return "not-a-header.not-a-payload.not-a-signature" }, reason: "malformed jwt"},
			"email not verified":    {claims: set("email_verified", false), reason: "did not verify the email"},
			"no subject":            {claims: drop("sub"), reason: `no usable claim "sub"`, standardOnly: true},
			"email_verified absent": {claims: drop("email_verified"), reason: "did not verify the email", standardOnly: true},
			"no email":              {claims: drop("email"), reason: "no usable email", standardOnly: true},
		} {
			if x.standardOnly && issuer != testIssuer {
				continue
			}
			t.Run(name, func(t *testing.T) {
				r := newRig(t, issuer, nil)
				r.provider.claims, r.provider.sign = x.claims, x.sign
				_, err := r.signInAll()
				r.mustRefuse(err, x.reason)
				if !errors.Is(err, ErrRefused) || len(r.store.Identities) != 0 {
					t.Fatalf("%v, identities %+v", err, r.store.Identities)
				}
			})
		}
	})
}

func TestStatesThatAreRefused(t *testing.T) {
	forBothProviders(t, func(t *testing.T, issuer string) {
		t.Run("wrong state", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			q := r.provider.authorize(st.URL)
			q.Set("state", must(newRandom()))
			_, err := r.finish(callback(q, st.Cookie))
			r.mustRefuse(err, "unknown, already used or expired")
		})
		t.Run("malformed, missing and double state", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			for reason, states := range map[string][]string{"malformed": {"x"}, "no single state": nil, "has no single state": {must(newRandom()), must(newRandom())}} {
				q := r.provider.authorize(st.URL)
				q["state"] = states
				_, err := r.finish(callback(q, st.Cookie))
				r.mustRefuse(err, reason)
			}
		})
		t.Run("used two times", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			q := r.provider.authorize(st.URL)
			if _, err := r.finish(callback(q, st.Cookie)); err != nil {
				t.Fatal(err)
			}
			r.sessions.made = nil
			_, err := r.finish(callback(q, st.Cookie))
			r.mustRefuse(err, "unknown, already used or expired")
		})
		t.Run("another browser, and then its own", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			q := r.provider.authorize(st.URL)
			_, err := r.finish(callback(q, r.begin("").Cookie))
			r.mustRefuse(err, "another browser")
			// The state is gone although the check after it failed.
			_, err = r.finish(callback(q, st.Cookie))
			r.mustRefuse(err, "unknown, already used or expired")
			if r.provider.codesUsed != 0 {
				t.Fatal("the code was sent to the provider")
			}
		})
		t.Run("no cookie", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			_, err := r.finish(callback(r.provider.authorize(r.begin("").URL)))
			r.mustRefuse(err, "no sign-in cookie")
		})
		t.Run("expired", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			q := r.provider.authorize(st.URL)
			r.clock = DefaultStateTTL + time.Second
			_, err := r.finish(callback(q, st.Cookie))
			r.mustRefuse(err, "unknown, already used or expired")
		})
		t.Run("an error of the provider uses the state", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			q := r.provider.authorize(st.URL)
			_, err := r.finish(callback(url.Values{"state": q["state"], "error": {"access_denied"}}, st.Cookie))
			r.mustRefuse(err, "the provider answered access_denied")
			_, err = r.finish(callback(q, st.Cookie))
			r.mustRefuse(err, "unknown, already used or expired")
		})
		t.Run("an error that is no code is not repeated", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			_, err := r.finish(callback(url.Values{"state": r.provider.authorize(st.URL)["state"], "error": {"x\nforged log line"}}, st.Cookie))
			r.mustRefuse(err, "not readable")
			if strings.Contains(err.Error(), "forged") {
				t.Fatal(err)
			}
		})
		t.Run("a POST", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			req := callback(r.provider.authorize(st.URL), st.Cookie)
			req.Method = http.MethodPost
			_, err := r.finish(req)
			r.mustRefuse(err, "not GET")
		})
	})
}

func TestTheRequiredOrganizationIsCheckedInTheToken(t *testing.T) {
	need := func(c *Config) { c.RequiredOrganization = "example.test" }
	for name, x := range map[string]struct {
		claims func(map[string]any)
		reason string
	}{
		"missing": {nil, `no claim "hd"`},
		"wrong":   {set("hd", "other.test"), `of the organization "other.test"`},
		"right":   {set("hd", "Example.test"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, testIssuer, need)
			r.provider.claims = x.claims
			st := r.begin("")
			if !strings.Contains(st.URL, "hd=example.test") {
				t.Fatal("the hint for the provider is missing")
			}
			q := r.provider.authorize(st.URL)
			q.Set("hd", "example.test") // the request says nothing about the person
			_, err := r.finish(callback(q, st.Cookie))
			if x.reason != "" {
				r.mustRefuse(err, x.reason)
			} else if err != nil || r.store.Identities[0].Organization != "Example.test" {
				t.Fatalf("%v, %+v", err, r.store.Identities)
			}
		})
	}
	t.Run("the provider names no claim", func(t *testing.T) {
		r := newRig(t, testIssuer, need)
		r.store.Providers[0].OrganizationClaim = ""
		_, err := r.signInAll()
		r.mustRefuse(err, "names no organization claim")
	})
}

func TestUsersThatAreRefusedGetOneAnswer(t *testing.T) {
	forBothProviders(t, func(t *testing.T, issuer string) {
		bob := uuid.NewString()
		answers := map[string]string{}
		for name, x := range map[string]struct {
			change func(*rig)
			cause  error
			user   bool // the audit record names the user
		}{
			"unknown":          {func(r *rig) { r.store.Users = nil }, ErrUnknownUser, false},
			"not active":       {func(r *rig) { r.store.Users[0].Active = false }, ErrNotActive, true},
			"linked, inactive": {func(r *rig) { r.link(r.alice, r.subject, false); r.store.Users[0].Active = false }, ErrNotActive, true},
			"another subject":  {func(r *rig) { r.link(r.alice, "subject-0", false) }, ErrOtherSubject, true},
			"link removed":     {func(r *rig) { r.link(r.alice, r.subject, true) }, ErrLinkRemoved, true},
			"subject removed":  {func(r *rig) { r.link(bob, r.subject, true) }, ErrLinkRemoved, true},
			"two users": {func(r *rig) {
				r.store.Users = append(r.store.Users, MemoryUser{UUID: bob, Email: "ALICE@example.test"})
			}, ErrEmailNotUnique, false},
			"password in the store":   {func(r *rig) { r.store.Users[0].HasPassword = true }, ErrHasPassword, true},
			"password in the service": {func(r *rig) { r.accounts.hasPassword[r.alice] = true }, ErrHasPassword, true},
		} {
			t.Run(name, func(t *testing.T) {
				r := newRig(t, issuer, nil)
				x.change(r)
				links := len(r.store.Identities)
				// The endpoint of a service, as README describes it.
				var err error
				st := r.begin("/home")
				w := httptest.NewRecorder()
				http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					var res *Result
					if res, err = r.finish(req); err != nil {
						_ = r.signIn.WriteRefused(w)
						return
					}
					_ = r.signIn.WriteContinue(w, res.ReturnPath)
				}).ServeHTTP(w, callback(r.provider.authorize(st.URL), st.Cookie))
				r.mustRefuse(err, x.cause.Error())
				if !errors.Is(err, x.cause) || len(r.store.Identities) != links {
					t.Fatalf("%v, identities %+v", err, r.store.Identities)
				}
				if ev := r.audit.OfKind(auth_audit.LoginFailed)[0]; (ev.UserUUID == r.alice) != x.user {
					t.Fatalf("the audit record names the user %q", ev.UserUUID)
				}
				answers[name] = string(must(httputil.DumpResponse(w.Result(), true))) // status, headers and body
			})
		}
		for name, a := range answers {
			if a != answers["unknown"] || !strings.Contains(a, " 401 ") {
				t.Fatalf("the answers differ: %s %q, unknown %q", name, a, answers["unknown"])
			}
		}
	})
}

func (r *rig) link(user, subject string, removed bool) {
	r.store.Identities = append(r.store.Identities, MemoryIdentity{ProviderID: 7, UserUUID: user, Subject: subject, Removed: removed})
}

func TestLinkUsersWithPassword(t *testing.T) {
	forBothProviders(t, func(t *testing.T, issuer string) {
		r := newRig(t, issuer, func(c *Config) { c.LinkUsersWithPassword = true })
		r.store.Users[0].HasPassword = true
		if _, err := r.signInAll(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFailuresRefuseTheLinkOrTheSignIn(t *testing.T) {
	forBothProviders(t, func(t *testing.T, issuer string) {
		boom := errors.New("the disk is full")
		t.Run("audit of the link", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			r.audit.Fail = boom
			_, err := r.signInAll()
			if !errors.Is(err, ErrRefused) || !errors.Is(err, boom) || len(r.store.Identities) != 0 {
				t.Fatalf("%v, identities %+v", err, r.store.Identities)
			}
		})
		t.Run("HasPassword", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			r.accounts.fail = boom
			_, err := r.signInAll()
			r.mustRefuse(err, "disk is full")
		})
		t.Run("LoginProfile", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			r.accounts.refuse = errors.New("the account is locked")
			_, err := r.signInAll()
			r.mustRefuse(err, "the account is locked")
		})
		t.Run("session store", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			r.sessions.fail = boom
			if _, err := r.signInAll(); !errors.Is(err, boom) {
				t.Fatal(err)
			}
		})
		t.Run("provider removed after the start", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			r.store.Providers = nil
			_, err := r.finish(callback(r.provider.authorize(st.URL), st.Cookie))
			r.mustRefuse(err, ErrUnknownProvider.Error())
		})
		t.Run("state of another provider with the same prefix", func(t *testing.T) {
			r := newRig(t, issuer, nil)
			st := r.begin("")
			q := r.provider.authorize(st.URL)
			other := r.store.Providers[0]
			other.ID, other.NameID = 8, "OTHER"
			r.store.Providers = append(r.store.Providers, other)
			r.signIn.cfg.Provider = "OTHER"
			_, err := r.finish(callback(q, st.Cookie))
			r.mustRefuse(err, `started with the provider "TEST"`)
		})
	})
}

// The fake provider repeats the secret, the code and the verifier in its answer; finish checks that none gets out.
func TestTheAnswerOfTheTokenEndpointIsNotRepeated(t *testing.T) {
	forBothProviders(t, func(t *testing.T, issuer string) {
		for name, x := range map[string]struct {
			status int
			body   string
			reason string
		}{
			"error":      {500, "broken", "HTTP 500"},
			"redirect":   {302, "", "HTTP 302"},
			"not JSON":   {200, "hello", "could not be exchanged"},
			"form error": {400, "error=invalid_grant&", "HTTP 400"},
		} {
			t.Run(name, func(t *testing.T) {
				r := newRig(t, issuer, nil)
				r.provider.tokenStatus, r.provider.tokenBody = x.status, x.body
				_, err := r.signInAll()
				r.mustRefuse(err, x.reason)
				if strings.Contains(err.Error(), "verifier=") {
					t.Fatal(err)
				}
			})
		}
		t.Run("the secret cannot be read", func(t *testing.T) {
			r := newRig(t, issuer, func(c *Config) {
				c.ClientSecret = func(context.Context) (string, error) { return "", errors.New("the vault is sealed") }
			})
			_, err := r.signInAll()
			r.mustRefuse(err, "the vault is sealed")
		})
		t.Run("the secret is empty", func(t *testing.T) {
			r := newRig(t, issuer, func(c *Config) { c.ClientSecret = func(context.Context) (string, error) { return "", nil } })
			_, err := r.signInAll()
			r.mustRefuse(err, "the client secret is empty")
		})
	})
}

// strictAudit refuses a record whose context has ended, as a database does.
type strictAudit struct{ *auth_audit.Memory }

func (a strictAudit) Write(ctx context.Context, e auth_audit.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.Memory.Write(ctx, e)
}

func TestARefusalIsAuditedAfterTheBrowserHasGone(t *testing.T) {
	r := newRig(t, testIssuer, nil)
	r.signIn.audit = strictAudit{r.audit}
	ctx, cancel := context.WithCancel(context.Background())
	r.accounts.ask = func(ctx context.Context) (bool, error) { cancel(); return false, ctx.Err() }
	st := r.begin("")
	_, err := r.signIn.FinishSignIn(ctx, callback(r.provider.authorize(st.URL), st.Cookie), Client{})
	r.mustRefuse(err, "context canceled")
}

func TestALinkHasATimeLimit(t *testing.T) {
	r := newRig(t, testIssuer, func(c *Config) { c.OperationTimeout = 20 * time.Millisecond })
	r.accounts.ask = func(ctx context.Context) (bool, error) { <-ctx.Done(); return false, ctx.Err() }
	_, err := r.signInAll()
	r.mustRefuse(err, "deadline exceeded")
}

func TestWaitingForTheMetadataEndsWithTheCaller(t *testing.T) {
	r := newRig(t, testIssuer, nil)
	r.signIn.metadata.turn <- struct{}{} // another sign-in is reading it
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.signIn.BeginSignIn(ctx, ""); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "another sign-in is reading") {
		t.Fatal(err)
	}
}

func TestRedact(t *testing.T) {
	if got := redact("a s/1 b s%2F1 c cy8x d", "s/1", ""); got != "a [removed] b [removed] c [removed] d" {
		t.Fatal(got)
	}
}

func TestProvidersThatAreRefused(t *testing.T) {
	for name, x := range map[string]struct {
		metadata func(map[string]any)
		row      func(*Provider)
		reason   string
	}{
		"another issuer":         {metadata: set("issuer", "https://other.example.test"), reason: "issuer"},
		"http token endpoint":    {metadata: set("token_endpoint", "http://issuer.example.test/token"), reason: "not an https address"},
		"http sign-in page":      {metadata: set("authorization_endpoint", "http://issuer.example.test/a"), reason: "not an https address"},
		"no keys":                {metadata: drop("jwks_uri"), reason: "jwks_uri"},
		"no secret method":       {metadata: set("token_endpoint_auth_methods_supported", []string{"private_key_jwt"}), reason: "private_key_jwt"},
		"http issuer":            {row: func(p *Provider) { p.Issuer = "http://issuer.example.test" }, reason: "https"},
		"user by email":          {row: func(p *Provider) { p.UserClaim = "email" }, reason: "use sub"},
		"user by nothing":        {row: func(p *Provider) { p.UserClaim = "" }, reason: "use sub"},
		"provider not reachable": {row: func(p *Provider) { p.Issuer = "https://nowhere.example.test" }, reason: "no host nowhere.example.test"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, testIssuer, nil)
			r.provider.metadata = x.metadata
			if x.row != nil {
				x.row(&r.store.Providers[0])
			}
			if _, err := r.signIn.BeginSignIn(context.Background(), ""); err == nil || !strings.Contains(err.Error(), x.reason) {
				t.Fatalf("error %v, want %q", err, x.reason)
			}
		})
	}
}

func TestPlainHTTPIsNeverSent(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://issuer.example.test/keys", nil)
	if _, err := (guardedTransport{http.DefaultTransport}).RoundTrip(req); err == nil || !strings.Contains(err.Error(), "must be https") {
		t.Fatal(err)
	}
}

// Google's issuer, served by the fake provider.
func TestGoogleVouchesForItsOwnAddressesOnly(t *testing.T) {
	for name, x := range map[string]struct {
		email, hd string
		ok        bool
	}{
		"gmail":             {"Alice@Gmail.com", "", true},
		"hosted domain":     {"alice@example.test", "example.test", true},
		"foreign address":   {"alice@example.test", "", false},
		"looks like gmail":  {"alice@notgmail.com", "", false},
		"gmail as a prefix": {"alice@gmail.com.example.test", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, googleIssuer, nil)
			r.store.Users[0].Email = strings.ToLower(x.email)
			r.provider.claims = func(c map[string]any) {
				c["email"], c["iss"] = x.email, "accounts.google.com" // Google writes its issuer in this form too
				if x.hd != "" {
					c["hd"] = x.hd
				}
			}
			_, err := r.signInAll()
			if x.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			r.mustRefuse(err, "Google does not vouch")
		})
	}
}

func TestReturnPaths(t *testing.T) {
	r := newRig(t, testIssuer, nil)
	for _, bad := range []string{"https://evil.example.test/", "//evil.example.test", "/\\evil.example.test", "\\\\evil.example.test", "/\t/evil.example.test",
		"/a\r\nLocation: x", "javascript:alert(1)", "evil", " /a", "/ü", "/a b", "?a=1", "/%zz", "/" + strings.Repeat("a", MaxReturnPathLength)} {
		if _, err := r.signIn.BeginSignIn(context.Background(), bad); !errors.Is(err, ErrReturnPath) {
			t.Errorf("%q: error %v, want ErrReturnPath", bad, err)
		}
		if w := httptest.NewRecorder(); !errors.Is(r.signIn.WriteContinue(w, bad), ErrReturnPath) || w.Body.Len() != 0 {
			t.Errorf("WriteContinue wrote a page for %q", bad)
		}
	}
	for path, want := range map[string]string{"": "/", "/": "/", "/a/b?x=1&y=https://example.test/#z": "/a/b?x=1&y=https://example.test/#z"} {
		if got, err := checkReturnPath(path); err != nil || got != want {
			t.Errorf("%q: %q, %v", path, got, err)
		}
	}
}

func TestPagesAndCookies(t *testing.T) {
	r := newRig(t, testIssuer, nil)
	c := r.begin("").Cookie
	if c.Name != CookieName || !strings.HasPrefix(c.Name, "__Host-") || c.Path != "/" || c.Domain != "" || !c.Secure || !c.HttpOnly ||
		c.SameSite != http.SameSiteLaxMode || c.MaxAge != 600 || checkRandom(c.Value) != nil {
		t.Fatalf("cookie %+v", c)
	}
	w := httptest.NewRecorder()
	if err := r.signIn.WriteContinue(w, `/a?x="><script>&y=1`); err != nil {
		t.Fatal(err)
	}
	body := w.Body.String()
	if w.Code != http.StatusOK || strings.Contains(body, "<script>") || !strings.Contains(body, `content="0;url=/a?x=&#34;&gt;&lt;script&gt;&amp;y=1"`) {
		t.Fatalf("page %d %s", w.Code, body)
	}
	h := w.Result().Header
	if h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") ||
		!strings.Contains(h.Get("Set-Cookie"), CookieName+"=;") || !strings.Contains(h.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("headers %v", h)
	}
}

func TestConfigIsChecked(t *testing.T) {
	f := newFakeProvider(t, testIssuer)
	for name, change := range map[string]func(*Config){
		"no prefix":        func(c *Config) { c.KeyPrefix = "" },
		"no provider":      func(c *Config) { c.Provider = "" },
		"no client":        func(c *Config) { c.ClientID = "" },
		"no secret":        func(c *Config) { c.ClientSecret = nil },
		"http redirect":    func(c *Config) { c.RedirectURL = "http://app.example.test/cb" },
		"query":            func(c *Config) { c.RedirectURL += "?a=1" },
		"fragment":         func(c *Config) { c.RedirectURL += "#" },
		"organization":     func(c *Config) { c.RequiredOrganization = " example.test" },
		"long state":       func(c *Config) { c.StateTTL = 11 * time.Minute },
		"negative timeout": func(c *Config) { c.Timeout = -1 },
		"negative op time": func(c *Config) { c.OperationTimeout = -1 },
	} {
		cfg := testConfig(f)
		change(&cfg)
		if _, err := New(cfg, noConnection{}, &MemoryStore{}, &fakeSessions{}, &fakeAccounts{}, &auth_audit.Memory{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := New(testConfig(f), nil, &MemoryStore{}, &fakeSessions{}, &fakeAccounts{}, &auth_audit.Memory{}); err == nil {
		t.Error("New without a Connection")
	}
}
