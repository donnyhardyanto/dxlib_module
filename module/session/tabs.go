package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
)

// The per-tab header token, the mismatch block and the client binding.
//
// With Config.TabTokenHeader set, a session has two tokens: the cookie, shared by every tab of the browser, and a
// tab token per tab, which the page keeps in memory and sends in that header. Create issues the first tab token at
// login; Resume issues one more from the cookie alone, for a page that was loaded or reloaded. Check accepts a
// request only when both tokens belong to the same live session.

// Warning kinds the session store raises (auth_audit.Warning.Kind).
const (
	// WarnTabTokenMissing: a live session's cookie came without a tab token.
	WarnTabTokenMissing = "tab_token_missing"
	// WarnTabTokenUnknown: a live session's cookie came with a tab token this store never issued.
	WarnTabTokenUnknown = "tab_token_unknown"
	// WarnTabTokenOtherSession: a live session's cookie came with the tab token of another live session.
	WarnTabTokenOtherSession = "tab_token_other_session"
	// WarnSessionCookieMissing: a live session's tab token came without its cookie (missing, unknown or another
	// session's that has ended).
	WarnSessionCookieMissing = "session_cookie_missing"
	// WarnClientAddressChanged and WarnUserAgentChanged: a session was used from another client address, or with
	// another User-Agent, than its login, and was ended (Config.EndOnClientAddressChange, EndOnUserAgentChange).
	WarnClientAddressChanged = "client_address_changed"
	WarnUserAgentChanged     = "user_agent_changed"
)

var (
	// ErrTabTokenMismatch: the cookie and the tab token do not belong to the same live session. The request was
	// refused, reported, and (when configured) the address and account blocked. Answer it as 401, with no detail.
	ErrTabTokenMismatch = errors.New("session: the session cookie and the tab token do not belong to the same session")
	// ErrStaleTab: the tab token belonged to a session that has ended, or was retired, or the session started
	// before tab tokens were turned on. Nothing is blocked; the page should call Resume (reload). Answer it as 401
	// with a reload hint.
	ErrStaleTab = errors.New("session: the tab token is no longer valid; the page must resume its session (reload)")
	// ErrBlocked: the client address or the user account is blocked after a tab token mismatch, until the block
	// runs out (Config.BlockDuration). Answer it as 429 or 403.
	ErrBlocked = errors.New("session: refused, the client address or the user account is blocked after a session token mismatch")
	// ErrSessionEnded: the session was ended because a request came from another client address or with another
	// User-Agent than its login. Answer it as 401.
	ErrSessionEnded = errors.New("session: the session was ended because the client address or User-Agent changed")
	// ErrTabTokensOff: Resume was called while Config.TabTokenHeader is empty.
	ErrTabTokensOff = errors.New("session: tab tokens are off (Config.TabTokenHeader is empty), so there is nothing to resume")
)

// RequestInfo is what Check and Resume need from a request. Build it with Config.RequestFrom.
type RequestInfo struct {
	// CookieToken is the session cookie's value; empty when the request has none.
	CookieToken string
	// TabToken is the value of the Config.TabTokenHeader header; empty when the request has none.
	TabToken string
	// ClientAddress is the caller's address as the service sees it (behind a proxy, the address the proxy reports,
	// never a header the client sets). It is compared with the login's and is what an address block names.
	ClientAddress string
	UserAgent     string
}

// RequestFrom reads the session cookie, the tab token header and the User-Agent of a request. clientAddress is the
// caller's address as the service determines it (this package never reads r.RemoteAddr or a forwarding header).
func (c Config) RequestFrom(r *http.Request, clientAddress string) RequestInfo {
	ri := RequestInfo{ClientAddress: clientAddress, UserAgent: r.UserAgent()}
	ri.CookieToken, _ = c.TokenFromRequest(r)
	if c.TabTokenHeader != "" {
		ri.TabToken = r.Header.Get(c.TabTokenHeader)
	}
	return ri
}

// TabStore is a Store with the per-tab header token, the mismatch block and the client binding. ValkeyStore
// implements it.
type TabStore interface {
	Store
	// Check returns the session of a request when its cookie and tab token belong to the same live session, the
	// address and account are not blocked, and (when configured) the client address and User-Agent are those of
	// the login. It slides the idle TTL. Refusals: ErrNotFound, ErrInvalidToken, ErrTabTokenMismatch, ErrStaleTab,
	// ErrBlocked, ErrSessionEnded.
	Check(ctx context.Context, r RequestInfo) (*Session, error)
	// Resume issues a new tab token (Session.TabToken) for the session of the request's cookie, for a page that
	// was loaded or reloaded. The tab token header is ignored. Refusals as Check, without the tab token ones.
	Resume(ctx context.Context, r RequestInfo) (*Session, error)
	// Unblock lifts the block of a client address and of a user account; an empty one is skipped.
	Unblock(ctx context.Context, clientAddress, userUUID string) error
}

var _ TabStore = (*ValkeyStore)(nil)

func hashText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// hashOptional returns the hash of a non-empty text and "" for an empty one.
func hashOptional(s string) string {
	if s == "" {
		return ""
	}
	return hashText(s)
}

// tabKey is a tab token's index key, named by the token's SHA-256, never the token.
func (s *ValkeyStore) tabKey(tabHash string) string { return s.cfg.KeyPrefix + "h:" + tabHash }

// blockAddressKey is named by the address's SHA-256, so no client text reaches a key name.
func (s *ValkeyStore) blockAddressKey(addr string) string {
	return s.cfg.KeyPrefix + "ba:" + hashText(addr)
}
func (s *ValkeyStore) blockUserKey(u string) string { return s.cfg.KeyPrefix + "bu:" + u }

// noKey names a key that is never written, for a script slot that has nothing to read.
func (s *ValkeyStore) noKey() string { return s.cfg.KeyPrefix + "none" }

// KEYS: session (of the cookie, or noKey), tab index key (of the header token in check mode, of the new token in
// resume mode, or noKey), address block (or noKey).
// ARGV: 1 prefix, 2 session id, 3 idle ms, 4 mode ('c' check, 'r' resume), 5 token hash (check: the header's, ” for
// none; resume: the new token's),
// 6 tab tokens on ('1'), 7 client address hash, 8 User-Agent hash, 9 end on address change ('1'), 10 end on
// User-Agent change ('1'), 11 user block on ('1'), 12 max tabs.
// Returns {status, user, other session id, method, csrf, created, absolute, profile, version}; status 'ok' accepts.
const scriptCheck = luaNow + luaTabs + `
local P = ARGV[1]
local function reply(st, u, other, v)
  if not v then return {st, u or '', other or ''} end
  return {st, u or '', other or '', v[2] or '', v[3] or '', v[4] or '', v[5] or '', v[6] or '', v[7] or ''}
end
if redis.call('EXISTS', KEYS[3]) == 1 then return reply('blocked_address') end
local v = redis.call('HMGET', KEYS[1], 'u', 'm', 'c', 't0', 'ta', 'p', 'pv', 'ah', 'uh', 'tt')
local live = false
if v[1] then
  local ta = tonumber(v[5])
  if ta and ta > now then
    live = true
  else
    retireTabs(P, v[10])
    redis.call('DEL', KEYS[1])
    redis.call('SREM', P .. 'u:' .. v[1], ARGV[2])
  end
end
local tstate, tsess, tuser = 'none', '', ''
if ARGV[4] == 'c' and ARGV[5] ~= '' then
  local h = redis.call('HMGET', KEYS[2], 's', 'u', 'x')
  if not h[1] then
    tstate = 'unknown'
  else
    tsess, tuser = h[1], h[2] or ''
    if h[3] == '1' then
      tstate = 'stale'
    elseif live and h[1] == ARGV[2] then
      tstate = 'mine'
    else
      local o = redis.call('HMGET', P .. 's:' .. h[1], 'u', 'ta')
      if o[1] and tonumber(o[2]) and tonumber(o[2]) > now then tstate = 'other' else tstate = 'stale' end
    end
  end
end
if not live then
  if ARGV[6] == '1' and tstate == 'other' then
    -- A request sent with the cookie of a session rotated a moment ago (another tab rotated it while this one was
    -- on its way) is stale, not a mismatch: follow the rotation markers from the cookie's session.
    local id = ARGV[2]
    for _ = 1, 4 do
      if id == '' then break end
      id = redis.call('HGET', P .. 'r:' .. id, 's') or ''
      if id == tsess then return reply('stale', tuser, tsess) end
    end
    return reply('cookie_missing', tuser, tsess)
  end
  return reply('none')
end
local u = v[1]
if ARGV[11] == '1' and redis.call('EXISTS', P .. 'bu:' .. u) == 1 then return reply('blocked_user', u) end
local changed = ''
if ARGV[9] == '1' and v[8] and ARGV[7] ~= '' and v[8] ~= ARGV[7] then
  changed = 'client_address_changed'
elseif ARGV[10] == '1' and v[9] and ARGV[8] ~= '' and v[9] ~= ARGV[8] then
  changed = 'user_agent_changed'
end
if changed ~= '' then
  retireTabs(P, v[10])
  redis.call('DEL', KEYS[1])
  redis.call('SREM', P .. 'u:' .. u, ARGV[2])
  return reply(changed, u)
end
local ta = tonumber(v[5])
if ARGV[6] == '1' then
  local tt = tabsOf(v[10])
  if ARGV[4] == 'c' then
    if tstate == 'none' then
      if #tt == 0 then return reply('stale', u) end
      return reply('tab_token_missing', u)
    elseif tstate == 'unknown' then
      return reply('tab_token_unknown', u)
    elseif tstate == 'other' and tuser == u then
      -- Another live session of the same user (a second login in this browser left the first one open): the tab
      -- belongs to the older session, so it resumes; mixing one user's own sessions gains nothing.
      return reply('stale', u, tsess)
    elseif tstate == 'other' then
      return reply('tab_token_other_session', u, tsess)
    elseif tstate == 'stale' then
      return reply('stale', u, tsess)
    end
    local found = false
    for _, e in ipairs(tt) do
      if type(e) == 'table' and e[1] == ARGV[5] then e[2] = n(now); found = true end
    end
    if not found then return reply('stale', u) end
    redis.call('HSET', KEYS[1], 'tt', cjson.encode(tt))
  else
    if redis.call('EXISTS', KEYS[2]) == 1 then return redis.error_reply('SESSION_TAB_TOKEN_COLLISION') end
    local keep = {}
    for _, e in ipairs(tt) do if type(e) == 'table' and e[1] then table.insert(keep, e) end end
    table.insert(keep, {ARGV[5], n(now)})
    local max = tonumber(ARGV[12])
    while #keep > max do
      local oi, ot = 1, tonumber(keep[1][2]) or 0
      for i, e in ipairs(keep) do
        local t = tonumber(e[2]) or 0
        if t < ot then oi, ot = i, t end
      end
      redis.call('HSET', P .. 'h:' .. keep[oi][1], 'x', '1')
      table.remove(keep, oi)
    end
    redis.call('HSET', KEYS[1], 'tt', cjson.encode(keep))
    redis.call('HSET', KEYS[2], 's', ARGV[2], 'u', u)
    redis.call('PEXPIRE', KEYS[2], n(ta - now))
  end
end
redis.call('PEXPIRE', KEYS[1], n(math.min(tonumber(ARGV[3]), ta - now)))
return reply('ok', u, '', v)
`

// KEYS: the block keys to set. ARGV: duration ms, warning kind.
const scriptBlock = luaNow + `
for _, k in ipairs(KEYS) do
  redis.call('HSET', k, 'k', ARGV[2], 't', n(now))
  redis.call('PEXPIRE', k, ARGV[1])
end
return #KEYS
`

// KEYS: address block, user block (either may be noKey). Returns {address blocked, user blocked} as 1 or 0.
const scriptBlocked = `
return {redis.call('EXISTS', KEYS[1]), redis.call('EXISTS', KEYS[2])}
`

// KEYS: the block keys to delete.
const scriptUnblock = `
local n = 0
for _, k in ipairs(KEYS) do n = n + redis.call('DEL', k) end
return n
`

// Check returns the session of a request; see TabStore.
func (s *ValkeyStore) Check(ctx context.Context, r RequestInfo) (*Session, error) {
	return s.checkOrResume(ctx, r, false)
}

// Resume issues a new tab token for the session of the request's cookie; see TabStore.
func (s *ValkeyStore) Resume(ctx context.Context, r RequestInfo) (*Session, error) {
	if s.cfg.TabTokenHeader == "" {
		return nil, ErrTabTokensOff
	}
	return s.checkOrResume(ctx, r, true)
}

func (s *ValkeyStore) checkOrResume(ctx context.Context, r RequestInfo, resume bool) (*Session, error) {
	tabsOn := s.cfg.TabTokenHeader != ""
	id := ""
	if r.CookieToken != "" {
		var err error
		if id, err = SessionID(r.CookieToken); err != nil {
			id = "" // a malformed cookie is no session; a live tab token beside it is still a mismatch
		}
	}
	sessKey := s.noKey()
	if id != "" {
		sessKey = s.sessionKey(id)
	}
	tabKey, tabHash, newTab := s.noKey(), "", ""
	if resume {
		if id == "" {
			if r.CookieToken != "" {
				return nil, ErrInvalidToken
			}
			return nil, ErrNotFound
		}
		var err error
		if newTab, err = NewToken(); err != nil {
			return nil, err
		}
		tabHash = hashText(newTab)
		tabKey = s.tabKey(tabHash)
	} else if tabsOn && r.TabToken != "" {
		tabHash = hashText(r.TabToken)
		tabKey = s.tabKey(tabHash)
	}
	if id == "" && tabHash == "" {
		if r.CookieToken != "" {
			return nil, ErrInvalidToken
		}
		return nil, ErrNotFound
	}
	addrKey := s.noKey()
	if s.cfg.BlockClientAddress && r.ClientAddress != "" {
		addrKey = s.blockAddressKey(r.ClientAddress)
	}
	mode := "c"
	if resume {
		mode = "r"
	}
	op := "session check"
	if resume {
		op = "session resume"
	}
	res, err := s.run(ctx, op, scriptCheck, []string{sessKey, tabKey, addrKey},
		s.cfg.KeyPrefix, id, ms(s.cfg.IdleTTL), mode, tabHash, flag(tabsOn),
		hashOptional(r.ClientAddress), hashOptional(r.UserAgent), flag(s.cfg.EndOnClientAddressChange), flag(s.cfg.EndOnUserAgentChange),
		flag(s.cfg.blockUserAccount()), strconv.Itoa(s.cfg.MaxTabsPerSession))
	if err != nil {
		return nil, fmt.Errorf("session: %s failed: %w", op, err)
	}
	v, _ := res.([]interface{})
	if len(v) < 3 {
		return nil, fmt.Errorf("%s: unexpected reply from Valkey (%T, %d items)", op, res, len(v))
	}
	status, _ := asString(v[0])
	user, _ := asString(v[1])
	other, _ := asString(v[2])
	switch status {
	case "ok":
	case "none":
		if id == "" && r.CookieToken != "" {
			return nil, ErrInvalidToken
		}
		return nil, ErrNotFound
	case "blocked_address", "blocked_user":
		what := "client address"
		if status == "blocked_user" {
			what = "user account " + user
		}
		return nil, fmt.Errorf("%w (%s, %s)", ErrBlocked, what, op)
	case "stale":
		return nil, ErrStaleTab
	case "client_address_changed", "user_agent_changed":
		return nil, s.bindingEnded(ctx, r, status, user, id)
	case WarnTabTokenMissing, WarnTabTokenUnknown, WarnTabTokenOtherSession, "cookie_missing":
		kind := status
		if status == "cookie_missing" {
			kind = WarnSessionCookieMissing
		}
		return nil, s.mismatch(ctx, r, kind, user, id, other)
	default:
		return nil, fmt.Errorf("%s: unexpected status %q from Valkey", op, truncate(status, 40))
	}
	if len(v) != 9 {
		return nil, fmt.Errorf("%s: unexpected reply from Valkey (%d items)", op, len(v))
	}
	sess := &Session{ID: id, UserUUID: user, CreatedAt: msTime(v[5]), AbsoluteExpiry: msTime(v[6]), TabToken: newTab}
	sess.AuthMethod, _ = asString(v[3])
	sess.CSRFToken, _ = asString(v[4])
	p, ok := decodeProfile(v[7], v[8])
	if !ok {
		if p, err = s.rebuildProfile(ctx, sess); err != nil {
			return nil, err
		}
	}
	sess.Profile = p
	return sess, nil
}

func flag(b bool) string {
	if b {
		return "1"
	}
	return ""
}

var mismatchReasons = map[string]string{
	WarnTabTokenMissing:      "the session cookie came without a tab token",
	WarnTabTokenUnknown:      "the session cookie came with a tab token this store never issued",
	WarnTabTokenOtherSession: "the session cookie came with the tab token of another live session",
	WarnSessionCookieMissing: "a live session's tab token came without that session's cookie",
}

// mismatch blocks (when configured), audits and reports a tab token mismatch, and returns the refusal. The
// refusal stands whatever the block, the audit or the alarm do.
func (s *ValkeyStore) mismatch(ctx context.Context, r RequestInfo, kind, user, cookieSessionID, otherSessionID string) error {
	reason := mismatchReasons[kind]
	var keys []string
	var blocked []string
	if s.cfg.BlockClientAddress && r.ClientAddress != "" {
		keys = append(keys, s.blockAddressKey(r.ClientAddress))
		blocked = append(blocked, "client address")
	}
	if s.cfg.blockUserAccount() && user != "" {
		keys = append(keys, s.blockUserKey(user))
		blocked = append(blocked, "user account")
	}
	action := "refused"
	var errs []error
	if len(keys) > 0 {
		if _, err := s.run(context.WithoutCancel(ctx), "session block", scriptBlock, keys, ms(s.cfg.BlockDuration), kind); err != nil {
			errs = append(errs, fmt.Errorf("session: blocking the %v after a %s failed: %w", blocked, kind, err))
			action = "refused; the block could not be stored"
		} else {
			action = fmt.Sprintf("refused and blocked (%s) for %s", joinWords(blocked), s.cfg.BlockDuration)
		}
	}
	detail := map[string]string{"tab_token_header": s.cfg.TabTokenHeader, "cookie_present": strconv.FormatBool(r.CookieToken != ""),
		"tab_token_present": strconv.FormatBool(r.TabToken != ""), "action": action}
	if otherSessionID != "" {
		detail["other_session_id"] = otherSessionID
	}
	sid := cookieSessionID
	if kind == WarnSessionCookieMissing {
		sid = otherSessionID
	}
	errs = append(errs, s.report(ctx, auth_audit.SessionViolation, kind, user, sid, r, reason, action, detail))
	return errors.Join(append([]error{fmt.Errorf("%w: %s; %s", ErrTabTokenMismatch, reason, action)}, errs...)...)
}

// bindingEnded audits and reports a session the check script ended for a changed client address or User-Agent.
func (s *ValkeyStore) bindingEnded(ctx context.Context, r RequestInfo, kind, user, sessionID string) error {
	what := "client address"
	if kind == WarnUserAgentChanged {
		what = "User-Agent"
	}
	reason := fmt.Sprintf("the session was used with another %s than its login", what)
	err := s.report(ctx, auth_audit.SessionEnded, kind, user, sessionID, r, reason, "session ended", map[string]string{"changed": what})
	return errors.Join(fmt.Errorf("%w: %s", ErrSessionEnded, reason), err)
}

// report writes the audit record and raises the warning. It returns the audit error only; the alarm cannot fail
// the request.
func (s *ValkeyStore) report(ctx context.Context, audit auth_audit.Kind, kind, user, sessionID string, r RequestInfo, reason, action string, detail map[string]string) error {
	d := map[string]string{"rule": kind, "client_address": r.ClientAddress, "user_agent": truncate(r.UserAgent, 256)}
	for k, v := range detail {
		d[k] = v
	}
	actx := context.WithoutCancel(ctx)
	aerr := s.writeAudit(actx, auth_audit.Event{Kind: audit, UserUUID: user, SessionID: sessionID, Outcome: auth_audit.OutcomeFailed, Reason: reason, Detail: d})
	if s.cfg.Alarm != nil {
		w := auth_audit.Warning{Time: time.Now().UTC(), Kind: kind, UserUUID: user, SessionID: sessionID, ClientAddress: r.ClientAddress,
			UserAgent: truncate(r.UserAgent, 256), Reason: reason, Action: action, Detail: detail}
		func() {
			defer func() {
				if p := recover(); p != nil {
					s.Log.Errorf(fmt.Errorf("%v", p), "session: the Alarm panicked on a %s warning", kind)
				}
			}()
			s.cfg.Alarm.Warn(actx, w)
		}()
	}
	return aerr
}

func joinWords(w []string) string {
	switch len(w) {
	case 0:
		return ""
	case 1:
		return w[0]
	}
	out := w[0]
	for _, x := range w[1 : len(w)-1] {
		out += ", " + x
	}
	return out + " and " + w[len(w)-1]
}

// refuseBlockedLogin refuses a login from a blocked client address or for a blocked account.
func (s *ValkeyStore) refuseBlockedLogin(ctx context.Context, userUUID, clientAddress string) error {
	if !s.cfg.BlockClientAddress && !s.cfg.blockUserAccount() {
		return nil
	}
	keys := []string{s.noKey(), s.noKey()}
	if s.cfg.BlockClientAddress && clientAddress != "" {
		keys[0] = s.blockAddressKey(clientAddress)
	}
	if s.cfg.blockUserAccount() {
		keys[1] = s.blockUserKey(userUUID)
	}
	res, err := s.run(ctx, "session block check", scriptBlocked, keys)
	if err != nil {
		return fmt.Errorf("session: login refused, checking the blocks failed: %w", err)
	}
	v, _ := res.([]interface{})
	if len(v) != 2 {
		return fmt.Errorf("session block check: unexpected reply from Valkey (%T, %d items)", res, len(v))
	}
	switch {
	case v[0] == int64(1):
		return fmt.Errorf("%w (client address, login)", ErrBlocked)
	case v[1] == int64(1):
		return fmt.Errorf("%w (user account %s, login)", ErrBlocked, userUUID)
	}
	return nil
}

// Unblock lifts the blocks of a client address and a user account; see TabStore.
func (s *ValkeyStore) Unblock(ctx context.Context, clientAddress, userUUID string) error {
	var keys []string
	if clientAddress != "" {
		keys = append(keys, s.blockAddressKey(clientAddress))
	}
	if userUUID != "" {
		u, err := canonicalUUID(userUUID)
		if err != nil {
			return err
		}
		keys = append(keys, s.blockUserKey(u))
	}
	if len(keys) == 0 {
		return nil
	}
	if _, err := s.run(ctx, "session unblock", scriptUnblock, keys); err != nil {
		return fmt.Errorf("session: lifting the block of %q / %q failed: %w", truncate(clientAddress, 64), userUUID, err)
	}
	return nil
}
