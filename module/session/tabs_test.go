package session

// The per-tab header token, the mismatch block and the client binding, against a real Valkey (see
// store_valkey_test.go). Every store here runs under an ACL user limited to its prefix and to the commands of
// aclCommands, so these tests also prove the new rules need no new Valkey command.

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
)

const tabHeader = "X-Session-Token"

func tabConfig() Config {
	return Config{TabTokenHeader: tabHeader, BlockClientAddress: true}
}

func loginFrom(t *testing.T, s *ValkeyStore, user, addr, ua string) (string, *Session) {
	t.Helper()
	tok, sess, err := s.Create(context.Background(), LoginInfo{UserUUID: user, AuthMethod: "password", ClientAddress: addr, UserAgent: ua,
		Profile: Profile{Username: "u", DisplayName: "u", Status: "active", Roles: []string{"user"}, Permissions: []string{"read"}, Version: 1}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return tok, sess
}

func req(cookie, tab string) RequestInfo {
	return RequestInfo{CookieToken: cookie, TabToken: tab, ClientAddress: "198.51.100.7", UserAgent: "test-browser/1"}
}

func TestValkeyTwoTabsEachHoldTheirOwnToken(t *testing.T) {
	e := newValkeyEnv(t)
	s := e.store(t, tabConfig(), &auth_audit.Memory{}, nil)
	ctx := context.Background()
	user := uuid.NewString()
	cookie, first := loginFrom(t, s, user, "198.51.100.7", "test-browser/1")
	if first.TabToken == "" || first.TabToken == cookie {
		t.Fatalf("Create gave tab token %q", first.TabToken)
	}
	second, err := s.Resume(ctx, req(cookie, ""))
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if second.TabToken == "" || second.TabToken == first.TabToken || second.ID != first.ID {
		t.Fatalf("Resume gave %+v", second)
	}
	for i, tab := range []string{first.TabToken, second.TabToken, first.TabToken} {
		got, err := s.Check(ctx, req(cookie, tab))
		if err != nil {
			t.Fatalf("Check of tab %d: %v", i, err)
		}
		if got.ID != first.ID || got.UserUUID != user || got.TabToken != "" || got.CSRFToken != first.CSRFToken {
			t.Fatalf("Check of tab %d returned %+v", i, got)
		}
	}
	// No key name or field holds a token: only their hashes.
	keys, _ := e.admin.Keys(ctx, e.prefix+"*").Result()
	for _, k := range keys {
		for _, tok := range []string{cookie, first.TabToken, second.TabToken} {
			if strings.Contains(k, tok) {
				t.Fatalf("key %q holds a token", k)
			}
			if typ, _ := e.admin.Type(ctx, k).Result(); typ == "hash" {
				vals, _ := e.admin.HGetAll(ctx, k).Result()
				for f, v := range vals {
					if strings.Contains(v, tok) {
						t.Fatalf("field %s of %s holds a token", f, k)
					}
				}
			}
		}
	}
}

func TestValkeyResumeAfterReload(t *testing.T) {
	e := newValkeyEnv(t)
	s := e.store(t, tabConfig(), &auth_audit.Memory{}, nil)
	ctx := context.Background()
	cookie, _ := loginFrom(t, s, uuid.NewString(), "198.51.100.7", "test-browser/1")
	// The reloaded page lost its token: it resumes with the cookie alone and goes on with the new one.
	resumed, err := s.Resume(ctx, req(cookie, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Check(ctx, req(cookie, resumed.TabToken)); err != nil {
		t.Fatalf("Check after Resume: %v", err)
	}
	// Resume needs a live cookie.
	if _, err := s.Resume(ctx, req("", "")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Resume without a cookie: %v", err)
	}
	if _, err := s.Resume(ctx, req("not-a-token", "")); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Resume with a malformed cookie: %v", err)
	}
	other, _ := NewToken()
	if _, err := s.Resume(ctx, req(other, "")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Resume with an unknown cookie: %v", err)
	}
	off := e.store(t, Config{}, &auth_audit.Memory{}, nil)
	if _, err := off.Resume(ctx, req(cookie, "")); !errors.Is(err, ErrTabTokensOff) {
		t.Fatalf("Resume with tab tokens off: %v", err)
	}
}

func TestValkeyMismatchIsRefusedReportedAndBlocked(t *testing.T) {
	cases := []struct {
		name string
		kind string
		// build returns the request that breaks the rule, from alice's and bob's sessions.
		build func(aliceCookie, aliceTab, bobCookie, bobTab string) RequestInfo
		// blockedUser is whose account the mismatch blocks.
		blocksBob bool
	}{
		{"cookie without a tab token", WarnTabTokenMissing, func(ac, at, bc, bt string) RequestInfo { return req(ac, "") }, false},
		{"cookie with an unknown tab token", WarnTabTokenUnknown, func(ac, at, bc, bt string) RequestInfo {
			forged, _ := NewToken()
			return req(ac, forged)
		}, false},
		{"cookie with another session's tab token", WarnTabTokenOtherSession, func(ac, at, bc, bt string) RequestInfo { return req(ac, bt) }, false},
		{"tab token without its cookie", WarnSessionCookieMissing, func(ac, at, bc, bt string) RequestInfo { return req("", bt) }, true},
		{"tab token with a malformed cookie", WarnSessionCookieMissing, func(ac, at, bc, bt string) RequestInfo { return req("garbage", bt) }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newValkeyEnv(t)
			audit, alarm := &auth_audit.Memory{}, &auth_audit.MemoryAlarm{}
			cfg := tabConfig()
			cfg.Alarm = alarm
			s := e.store(t, cfg, audit, nil)
			ctx := context.Background()
			alice, bob := uuid.NewString(), uuid.NewString()
			ac, as := loginFrom(t, s, alice, "203.0.113.1", "alice-browser")
			bc, bs := loginFrom(t, s, bob, "203.0.113.2", "bob-browser")
			r := c.build(ac, as.TabToken, bc, bs.TabToken)
			_, err := s.Check(ctx, r)
			if !errors.Is(err, ErrTabTokenMismatch) {
				t.Fatalf("Check: %v, want ErrTabTokenMismatch", err)
			}
			ws := alarm.OfKind(c.kind)
			if len(ws) != 1 || len(alarm.Warnings()) != 1 {
				t.Fatalf("warnings %+v, want one %s", alarm.Warnings(), c.kind)
			}
			w := ws[0]
			wantUser := alice
			if c.blocksBob {
				wantUser = bob
			}
			if w.UserUUID != wantUser || w.ClientAddress != r.ClientAddress || !strings.Contains(w.Action, "blocked") {
				t.Fatalf("warning %+v", w)
			}
			for _, tok := range []string{ac, as.TabToken, bc, bs.TabToken, r.CookieToken, r.TabToken} {
				if tok == "" {
					continue
				}
				if strings.Contains(w.Reason+w.Action+w.SessionID+mapText(w.Detail), tok) {
					t.Fatal("the warning holds a token")
				}
			}
			if len(audit.OfKind(auth_audit.SessionViolation)) != 1 {
				t.Fatalf("audit %+v", audit.Events())
			}
			// The address is blocked: even the right pair from it is refused.
			if _, err := s.Check(ctx, RequestInfo{CookieToken: bc, TabToken: bs.TabToken, ClientAddress: r.ClientAddress, UserAgent: "bob-browser"}); !errors.Is(err, ErrBlocked) {
				t.Fatalf("right pair from the blocked address: %v", err)
			}
			// The account is blocked: its right pair from another address is refused, and so is a new login.
			blockedCookie, blockedTab := ac, as.TabToken
			if c.blocksBob {
				blockedCookie, blockedTab = bc, bs.TabToken
			}
			if _, err := s.Check(ctx, RequestInfo{CookieToken: blockedCookie, TabToken: blockedTab, ClientAddress: "192.0.2.50"}); !errors.Is(err, ErrBlocked) {
				t.Fatalf("blocked account from another address: %v", err)
			}
			if _, _, err := s.Create(ctx, LoginInfo{UserUUID: wantUser, AuthMethod: "password", ClientAddress: "192.0.2.51"}); !errors.Is(err, ErrBlocked) {
				t.Fatalf("login of the blocked account: %v", err)
			}
			if _, _, err := s.Create(ctx, LoginInfo{UserUUID: uuid.NewString(), AuthMethod: "password", ClientAddress: r.ClientAddress}); !errors.Is(err, ErrBlocked) {
				t.Fatalf("login from the blocked address: %v", err)
			}
			// The other account, from another address, is untouched.
			otherCookie, otherTab := bc, bs.TabToken
			if c.blocksBob {
				otherCookie, otherTab = ac, as.TabToken
			}
			if _, err := s.Check(ctx, RequestInfo{CookieToken: otherCookie, TabToken: otherTab, ClientAddress: "192.0.2.52"}); err != nil {
				t.Fatalf("the other account: %v", err)
			}
		})
	}
}

func mapText(m map[string]string) string {
	var b strings.Builder
	for k, v := range m {
		b.WriteString(k + "=" + v + ";")
	}
	return b.String()
}

func TestValkeyBlockExpiresAndUnblock(t *testing.T) {
	e := newValkeyEnv(t)
	cfg := tabConfig()
	cfg.BlockDuration = 2 * time.Second // the ErrBlocked check and the PTTL read must fall inside it despite a stall
	s := e.store(t, cfg, &auth_audit.Memory{}, nil)
	ctx := context.Background()
	user := uuid.NewString()
	cookie, sess := loginFrom(t, s, user, "198.51.100.7", "test-browser/1")
	if _, err := s.Check(ctx, req(cookie, "")); !errors.Is(err, ErrTabTokenMismatch) {
		t.Fatal(err)
	}
	if _, err := s.Check(ctx, req(cookie, sess.TabToken)); !errors.Is(err, ErrBlocked) {
		t.Fatalf("during the block: %v", err)
	}
	if ttl, _ := e.admin.PTTL(ctx, e.prefix+"bu:"+user).Result(); ttl <= 0 || ttl > 2*time.Second {
		t.Fatalf("user block TTL %v", ttl)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := s.Check(ctx, req(cookie, sess.TabToken)); err != nil {
		t.Fatalf("after the block ran out: %v", err)
	}

	// The default lasts 15 minutes; Unblock lifts it at once.
	long := e.store(t, tabConfig(), &auth_audit.Memory{}, nil)
	if _, err := long.Check(ctx, req(cookie, "")); !errors.Is(err, ErrTabTokenMismatch) {
		t.Fatal(err)
	}
	if ttl, _ := e.admin.PTTL(ctx, e.prefix+"bu:"+user).Result(); ttl < 14*time.Minute || ttl > 15*time.Minute {
		t.Fatalf("default block TTL %v, want 15 minutes", ttl)
	}
	if err := long.Unblock(ctx, "198.51.100.7", user); err != nil {
		t.Fatal(err)
	}
	if _, err := long.Check(ctx, req(cookie, sess.TabToken)); err != nil {
		t.Fatalf("after Unblock: %v", err)
	}
}

// With TabTokenHeader set and nothing else, a mismatch blocks the account and not the address;
// DisableUserAccountBlock turns the account block off, BlockClientAddress turns the address block on.
func TestValkeyBlockDefaultsAndSwitches(t *testing.T) {
	for _, c := range []struct {
		name                string
		setAddr, disableAcc bool
		addr, user          bool
	}{
		{"default: account only", false, false, false, true},
		{"account block disabled: none", false, true, false, false},
		{"address on, account disabled: address only", true, true, true, false},
		{"address on: both", true, false, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newValkeyEnv(t)
			alarm := &auth_audit.MemoryAlarm{}
			s := e.store(t, Config{TabTokenHeader: tabHeader, BlockClientAddress: c.setAddr, DisableUserAccountBlock: c.disableAcc, Alarm: alarm}, &auth_audit.Memory{}, nil)
			ctx := context.Background()
			user := uuid.NewString()
			cookie, sess := loginFrom(t, s, user, "198.51.100.7", "test-browser/1")
			if _, err := s.Check(ctx, req(cookie, "")); !errors.Is(err, ErrTabTokenMismatch) {
				t.Fatal(err)
			}
			if len(alarm.Warnings()) != 1 {
				t.Fatalf("warnings %+v", alarm.Warnings())
			}
			_, sameAddr := s.Check(ctx, req(cookie, sess.TabToken))
			_, otherAddr := s.Check(ctx, RequestInfo{CookieToken: cookie, TabToken: sess.TabToken, ClientAddress: "192.0.2.9", UserAgent: "test-browser/1"})
			if errors.Is(sameAddr, ErrBlocked) != (c.addr || c.user) {
				t.Fatalf("same address: %v", sameAddr)
			}
			if errors.Is(otherAddr, ErrBlocked) != c.user {
				t.Fatalf("other address: %v", otherAddr)
			}
			// Another account from the same address is blocked only by the address block.
			cookie2, sess2 := loginFrom(t, s, uuid.NewString(), "192.0.2.10", "test-browser/1")
			_, otherUser := s.Check(ctx, RequestInfo{CookieToken: cookie2, TabToken: sess2.TabToken, ClientAddress: "198.51.100.7", UserAgent: "test-browser/1"})
			if errors.Is(otherUser, ErrBlocked) != c.addr {
				t.Fatalf("another account from the same address: %v", otherUser)
			}
		})
	}
}

func TestValkeyStaleTabIsRefusedWithoutBlocking(t *testing.T) {
	e := newValkeyEnv(t)
	alarm := &auth_audit.MemoryAlarm{}
	cfg := tabConfig()
	cfg.Alarm = alarm
	s := e.store(t, cfg, &auth_audit.Memory{}, nil)
	ctx := context.Background()
	user := uuid.NewString()
	cookie, sess := loginFrom(t, s, user, "198.51.100.7", "test-browser/1")
	// Logged out in one tab, logged in again in another: the first tab still holds the old session's token.
	if err := s.Logout(ctx, cookie); err != nil {
		t.Fatal(err)
	}
	cookie2, sess2 := loginFrom(t, s, user, "198.51.100.7", "test-browser/1")
	if _, err := s.Check(ctx, req(cookie2, sess.TabToken)); !errors.Is(err, ErrStaleTab) {
		t.Fatalf("old tab after a new login: %v", err)
	}
	// The old tab token alone (its cookie ended) is no session, not a mismatch.
	if _, err := s.Check(ctx, req("", sess.TabToken)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old tab token alone: %v", err)
	}
	if len(alarm.Warnings()) != 0 {
		t.Fatalf("a stale tab raised warnings: %+v", alarm.Warnings())
	}
	if _, err := s.Check(ctx, req(cookie2, sess2.TabToken)); err != nil {
		t.Fatalf("nothing was blocked, but: %v", err)
	}

	// A session that started before tab tokens were turned on resumes instead of being blocked.
	before := e.store(t, Config{}, &auth_audit.Memory{}, nil)
	old, _ := loginFrom(t, before, uuid.NewString(), "198.51.100.7", "test-browser/1")
	if _, err := s.Check(ctx, req(old, "")); !errors.Is(err, ErrStaleTab) {
		t.Fatalf("pre-tab session without a token: %v", err)
	}
	resumed, err := s.Resume(ctx, req(old, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Check(ctx, req(old, resumed.TabToken)); err != nil {
		t.Fatalf("pre-tab session after Resume: %v", err)
	}
	if len(alarm.Warnings()) != 0 {
		t.Fatalf("warnings %+v", alarm.Warnings())
	}
}

func TestValkeyIdleExpiredTabIsNotAMismatch(t *testing.T) {
	e := newValkeyEnv(t)
	alarm := &auth_audit.MemoryAlarm{}
	cfg := tabConfig()
	cfg.Alarm, cfg.IdleTTL, cfg.AbsoluteTTL = alarm, time.Second, 30*time.Second
	s := e.store(t, cfg, &auth_audit.Memory{}, nil)
	ctx := context.Background()
	cookie, sess := loginFrom(t, s, uuid.NewString(), "198.51.100.7", "test-browser/1")
	time.Sleep(1500 * time.Millisecond)
	if _, err := s.Check(ctx, req(cookie, sess.TabToken)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after idle expiry: %v", err)
	}
	if len(alarm.Warnings()) != 0 {
		t.Fatalf("idle expiry raised warnings: %+v", alarm.Warnings())
	}
}

func TestValkeyLeastRecentlyUsedTabIsRetired(t *testing.T) {
	e := newValkeyEnv(t)
	cfg := tabConfig()
	cfg.MaxTabsPerSession = 2
	s := e.store(t, cfg, &auth_audit.Memory{}, nil)
	ctx := context.Background()
	cookie, t1 := loginFrom(t, s, uuid.NewString(), "198.51.100.7", "test-browser/1")
	time.Sleep(5 * time.Millisecond)
	t2, err := s.Resume(ctx, req(cookie, ""))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := s.Check(ctx, req(cookie, t1.TabToken)); err != nil { // t1 used after t2 was issued
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	t3, err := s.Resume(ctx, req(cookie, "")) // a third tab: t2, least recently used, is retired
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Check(ctx, req(cookie, t2.TabToken)); !errors.Is(err, ErrStaleTab) {
		t.Fatalf("retired tab: %v", err)
	}
	for _, tab := range []string{t1.TabToken, t3.TabToken} {
		if _, err := s.Check(ctx, req(cookie, tab)); err != nil {
			t.Fatalf("kept tab: %v", err)
		}
	}
}

func TestValkeyRotationKeepsEveryTab(t *testing.T) {
	e := newValkeyEnv(t)
	s := e.store(t, tabConfig(), &auth_audit.Memory{}, nil)
	ctx := context.Background()
	cookie, t1 := loginFrom(t, s, uuid.NewString(), "198.51.100.7", "test-browser/1")
	t2, err := s.Resume(ctx, req(cookie, ""))
	if err != nil {
		t.Fatal(err)
	}
	newCookie, _, err := s.Rotate(ctx, cookie, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tab := range []string{t1.TabToken, t2.TabToken} {
		if _, err := s.Check(ctx, req(newCookie, tab)); err != nil {
			t.Fatalf("tab after rotation: %v", err)
		}
	}
	// A request that left another tab with the old cookie just before the rotation is stale, not a mismatch.
	if _, err := s.Check(ctx, req(cookie, t1.TabToken)); !errors.Is(err, ErrStaleTab) {
		t.Fatalf("old cookie just after rotation: %v", err)
	}
	if _, err := s.Check(ctx, req(newCookie, t1.TabToken)); err != nil {
		t.Fatalf("nothing was blocked, but: %v", err)
	}
}

func TestValkeySignInIssuesFreshTokens(t *testing.T) {
	e := newValkeyEnv(t)
	s := e.store(t, tabConfig(), &auth_audit.Memory{}, nil)
	ctx := context.Background()
	user := uuid.NewString()
	c1, s1 := loginFrom(t, s, user, "198.51.100.7", "test-browser/1")
	c2, s2 := loginFrom(t, s, user, "198.51.100.7", "test-browser/1")
	if c1 == c2 || s1.ID == s2.ID || s1.TabToken == s2.TabToken || s1.CSRFToken == s2.CSRFToken {
		t.Fatal("a sign-in reused a token")
	}
	// The second login left the first session open: its tab, sent with the new cookie, resumes rather than
	// being taken for another session's token (both are the same user's).
	if _, err := s.Check(ctx, req(c2, s1.TabToken)); !errors.Is(err, ErrStaleTab) {
		t.Fatalf("first login's tab with the second login's cookie: %v", err)
	}
	if _, err := s.Check(ctx, req(c2, s2.TabToken)); err != nil {
		t.Fatalf("nothing was blocked, but: %v", err)
	}
	// A cookie planted before sign-in (fixation) is a cookie of no session; sign-in never adopts it.
	planted, _ := NewToken()
	if _, err := s.Check(ctx, req(planted, s2.TabToken)); !errors.Is(err, ErrTabTokenMismatch) {
		t.Fatalf("planted cookie with a live tab token: %v", err)
	}
}

func TestValkeyAddressOrUserAgentChangeEndsTheSession(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  Config
		r    func(cookie, tab string) RequestInfo
		kind string
	}{
		{"address", Config{EndOnClientAddressChange: true}, func(c, tb string) RequestInfo {
			return RequestInfo{CookieToken: c, TabToken: tb, ClientAddress: "192.0.2.99", UserAgent: "test-browser/1"}
		}, WarnClientAddressChanged},
		{"user agent", Config{EndOnUserAgentChange: true}, func(c, tb string) RequestInfo {
			return RequestInfo{CookieToken: c, TabToken: tb, ClientAddress: "198.51.100.7", UserAgent: "other-browser/9"}
		}, WarnUserAgentChanged},
		{"address with tab tokens", Config{TabTokenHeader: tabHeader, EndOnClientAddressChange: true}, func(c, tb string) RequestInfo {
			return RequestInfo{CookieToken: c, TabToken: tb, ClientAddress: "192.0.2.99", UserAgent: "test-browser/1"}
		}, WarnClientAddressChanged},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newValkeyEnv(t)
			audit, alarm := &auth_audit.Memory{}, &auth_audit.MemoryAlarm{}
			cfg := c.cfg
			cfg.Alarm = alarm
			s := e.store(t, cfg, audit, nil)
			ctx := context.Background()
			cookie, sess := loginFrom(t, s, uuid.NewString(), "198.51.100.7", "test-browser/1")
			if _, err := s.Check(ctx, req(cookie, sess.TabToken)); err != nil {
				t.Fatalf("same address and agent: %v", err)
			}
			if _, err := s.Check(ctx, c.r(cookie, sess.TabToken)); !errors.Is(err, ErrSessionEnded) {
				t.Fatalf("changed: %v", err)
			}
			if _, err := s.Get(ctx, cookie); !errors.Is(err, ErrNotFound) {
				t.Fatalf("the session outlived the change: %v", err)
			}
			if len(alarm.OfKind(c.kind)) != 1 || len(audit.OfKind(auth_audit.SessionEnded)) != 1 {
				t.Fatalf("warnings %+v audit %+v", alarm.Warnings(), audit.Events())
			}
		})
	}
	// Off (the default), a change only reaches the audit record of the login: the session goes on.
	e := newValkeyEnv(t)
	s := e.store(t, Config{}, &auth_audit.Memory{}, nil)
	cookie, _ := loginFrom(t, s, uuid.NewString(), "198.51.100.7", "test-browser/1")
	if _, err := s.Check(context.Background(), RequestInfo{CookieToken: cookie, ClientAddress: "192.0.2.99", UserAgent: "other/1"}); err != nil {
		t.Fatalf("binding off: %v", err)
	}
}

func TestValkeyTabTokensOffChecksTheCookieAlone(t *testing.T) {
	e := newValkeyEnv(t)
	s := e.store(t, Config{}, &auth_audit.Memory{}, nil)
	ctx := context.Background()
	cookie, sess := loginFrom(t, s, uuid.NewString(), "198.51.100.7", "test-browser/1")
	if sess.TabToken != "" {
		t.Fatal("a tab token was issued with tab tokens off")
	}
	forged, _ := NewToken()
	for _, tab := range []string{"", forged} {
		if _, err := s.Check(ctx, req(cookie, tab)); err != nil {
			t.Fatalf("Check with tab tokens off: %v", err)
		}
	}
	if _, err := s.Check(ctx, req("", forged)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no cookie: %v", err)
	}
	// Get keeps working as before when tab tokens are on, for cookie-only routes (an <img> the page cannot add a
	// header to).
	on := e.store(t, tabConfig(), &auth_audit.Memory{}, nil)
	if _, err := on.Get(ctx, cookie); err != nil {
		t.Fatalf("Get with tab tokens on: %v", err)
	}
}

func TestRequestFromReadsCookieHeaderAndAgent(t *testing.T) {
	cfg := Config{TabTokenHeader: tabHeader}
	r := httptest.NewRequest("GET", "/x", nil)
	r.AddCookie(cfg.Cookie("cookie-value", time.Now().Add(time.Hour)))
	r.Header.Set(tabHeader, "tab-value")
	r.Header.Set("User-Agent", "agent/1")
	r.RemoteAddr = "10.9.9.9:1234"
	got := cfg.RequestFrom(r, "203.0.113.5")
	if got.CookieToken != "cookie-value" || got.TabToken != "tab-value" || got.UserAgent != "agent/1" || got.ClientAddress != "203.0.113.5" {
		t.Fatalf("RequestFrom: %+v", got)
	}
	if off := (Config{}).RequestFrom(r, "203.0.113.5"); off.TabToken != "" {
		t.Fatal("RequestFrom read the header with tab tokens off")
	}
}

func TestConfigTabFieldsAreChecked(t *testing.T) {
	base := Config{KeyPrefix: "app:session:"}
	c, err := base.withDefaults()
	if err != nil || c.TabTokenHeader != "" || c.MaxTabsPerSession != DefaultMaxTabs || c.BlockDuration != DefaultBlockDuration ||
		c.BlockClientAddress || c.DisableUserAccountBlock || c.blockUserAccount() || c.EndOnClientAddressChange || c.EndOnUserAgentChange {
		t.Fatalf("defaults %+v, %v", c, err)
	}
	if c, err := (Config{KeyPrefix: "a:", TabTokenHeader: tabHeader}).withDefaults(); err != nil || !c.blockUserAccount() || c.BlockClientAddress {
		t.Fatalf("with tab tokens on, the account block must be on and the address block off by default: %+v, %v", c, err)
	}
	thirty := base
	thirty.IdleTTL, thirty.AbsoluteTTL = 30*time.Minute, 12*time.Hour
	if c, err := thirty.withDefaults(); err != nil || c.IdleTTL != 30*time.Minute || c.AbsoluteTTL != 12*time.Hour {
		t.Fatalf("30 min idle / 12 h absolute: %+v, %v", c, err)
	}
	for _, bad := range []Config{
		{KeyPrefix: "a:", TabTokenHeader: "X Session"},
		{KeyPrefix: "a:", TabTokenHeader: "Cookie"},
		{KeyPrefix: "a:", TabTokenHeader: "x-token\r\nSet-Cookie"},
		{KeyPrefix: "a:", BlockClientAddress: true},
		{KeyPrefix: "a:", TabTokenHeader: tabHeader, MaxTabsPerSession: -1},
		{KeyPrefix: "a:", TabTokenHeader: tabHeader, BlockDuration: -time.Second},
	} {
		if _, err := bad.withDefaults(); err == nil {
			t.Errorf("config %+v accepted", bad)
		}
	}
}
