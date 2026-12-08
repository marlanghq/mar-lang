package jsserve

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"mar/internal/admin"
	"mar/internal/auth"
	"mar/internal/project"
	"mar/internal/ratelimit"
	"mar/internal/runtime"
)

// Auth runtime config: populated by the CLI before ServeLive runs.
// Holds the bits that come from mar.json (session secret + SMTP creds);
// the user-supplied registration (entity, signup hook, etc.) lives in
// runtime.CurrentAuth().
var (
	authMu      sync.RWMutex
	authSecret  string
	authSMTPCfg auth.SMTPConfig
	authCodeTTL = 10 * time.Minute
	authSessTTL = 30 * 24 * time.Hour // overridden by Auth.config sessionDuration
	ipLimiter   = newNetworkLimiter() // per client network (clientNetwork)
	cookieName  = "mar_session"

	// sweeperOnce ensures the background expired-sessions/codes sweeper
	// is started at most once per process, even if mountAuthHandlers
	// is called repeatedly (in practice it isn't, but the guard is
	// cheap and prevents a leaked goroutine if the contract changes).
	sweeperOnce sync.Once
)

// signInKeys caps how many keys each sign-in limiter remembers, so their
// memory has a ceiling however many networks a flood brings: at 150 to 300
// bytes a key, key included, about 3 MB each (ratelimit.Window). Past the cap
// the key used least recently is forgotten and starts over.
const signInKeys = 10_000

// newNetworkLimiter is the per-client sign-in limit: 20 code requests per
// hour from one client network (clientNetwork). User sign-in and admin
// sign-in each have one. It brakes traffic; it does not protect an account.
// What bounds the guesses at one address's codes is that address's budget,
// kept in the database (auth.ChargeCode).
func newNetworkLimiter() *ratelimit.Window {
	return ratelimit.NewWindow(20, time.Hour, signInKeys)
}

// sweepInterval is the cadence at which expired auth codes and sessions
// are deleted. Var (not const) so tests can shrink it.
var sweepInterval = 24 * time.Hour

// SetAuthRuntime is called by the CLI once at startup to plumb in
// secrets and SMTP credentials from mar.json. Safe to call before any
// dispatch.
func SetAuthRuntime(secret string, smtp auth.SMTPConfig) {
	authMu.Lock()
	authSecret = secret
	authSMTPCfg = smtp
	authMu.Unlock()
}

// AuthSecret returns the configured session secret. The empty string
// means auth isn't operational: `Auth.config` was used in mar code but
// the CLI didn't plumb a secret. Handlers refuse to function in that
// state.
func AuthSecret() string {
	authMu.RLock()
	defer authMu.RUnlock()
	return authSecret
}

// SMTP returns the configured mail credentials.
func SMTP() auth.SMTPConfig {
	authMu.RLock()
	defer authMu.RUnlock()
	return authSMTPCfg
}

// guardMailSink refuses to boot when a surface that emails one-time
// codes is about to mount, SMTP is not usable, and the stdout sink is
// not permitted (that is: production).
//
// Without this, such a deploy boots happily and every sign-in prints a
// valid code to stdout, which on Fly / journald means the code lands in
// the production log stream. Security audit 2026-07-15, finding #6.
//
// The surfaces that can send are the ones codeSenders reports. An app
// with neither has no code to deliver, so it boots without SMTP: the
// admin panel of an app with no admins still mounts, and answers every
// sign-in without sending anything.
//
// Failing at boot (rather than per request) follows the house rule the
// repo already applies to a short sessionSecret and to a bad SMTP
// credential: a misconfiguration that would silently degrade security
// stops the deploy instead of shipping.
func guardMailSink() error {
	cfg := SMTP()
	if cfg.Complete() || cfg.AllowStdoutSink {
		return nil
	}
	userAuth, adminPanel := codeSenders()
	if !userAuth && !adminPanel {
		return nil
	}
	// The verb rides along with the subject so it agrees in number:
	// one surface "sends", two "send".
	surface := "the admin panel sends"
	if userAuth {
		surface = "sign-in sends"
		if adminPanel {
			surface = "sign-in and the admin panel send"
		}
	}
	return fmt.Errorf(
		"refusing to start: %s one-time codes by email, but no SMTP is "+
			"configured.\n"+
			"Without it the code would be printed to stdout, which in production "+
			"is the log stream — anyone who can read the logs could sign in.\n"+
			"Set mail.smtpHost and mail.smtpPassword in mar.json (mail.from too), "+
			"or run this project with `mar dev`, where printing the code locally "+
			"is the intended behavior.",
		surface)
}

// codeSenders reports which surfaces can email a one-time code:
//
//   - user auth: mounted when the program called Auth.config and a
//     session secret is plumbed;
//   - admin panel: mounted on any project with a session secret and a
//     database, with no Auth.config required. It emails a code only to
//     an address in _mar_admins, which boot syncs from mar.json's
//     `admins`, so it can send exactly when that table has a row.
//
// When the table cannot be read the panel counts as a sender, so a
// check built on this refuses rather than lets through.
func codeSenders() (userAuth, adminPanel bool) {
	userAuth = runtime.CurrentAuth() != nil && AuthSecret() != ""
	if AuthSecret() == "" || runtime.CurrentDBPath() == "" {
		return userAuth, false
	}
	db, err := adminDB()
	if err != nil {
		return userAuth, true
	}
	admins, err := admin.ListAdmins(db)
	return userAuth, err != nil || len(admins) > 0
}

// checkMailAtBoot runs both boot-time mail checks for every surface that
// can send a code: guardMailSink refuses a sender with no SMTP behind it,
// and maybeVerifySMTP refuses one whose SMTP does not answer. An app with
// no sender passes both, whatever mar.json's `mail` block holds.
func checkMailAtBoot() error {
	if err := guardMailSink(); err != nil {
		return err
	}
	if userAuth, adminPanel := codeSenders(); !userAuth && !adminPanel {
		return nil
	}
	return maybeVerifySMTP()
}

// maybeVerifySMTP runs the boot-time SMTP connectivity check. Returns
// nil only when there's no SMTP to verify (dev's stdout-sink path: an
// empty Host means auth.Send falls back to printing the email locally
// instead of talking to a real server).
//
// When SMTP IS configured, the check is unconditional: connection
// failure, auth failure, or any other SMTP-level error fails the boot
// before the HTTP listener opens. Caller (ServeLive) surfaces the
// error to the operator and exits the process: fly / systemd /
// whatever supervises sees an unhealthy machine and refuses to mark
// the deploy as live.
//
// The opt-out is structural rather than a hidden env var: an app
// that wants to boot without SMTP just omits the `mail.from` field
// (and SMTP secret refs) from mar.json. Once configured, the check
// runs; you don't get to half-configure SMTP and silently skip
// verification.
func maybeVerifySMTP() error {
	cfg := SMTP()
	if cfg.Host == "" {
		return nil
	}
	return auth.VerifySMTPConfig(cfg)
}

// mountAuthHandlers registers the /_auth/* endpoints on mux and starts
// the background sweeper that deletes expired codes/sessions. Called
// by ServeLive when there's a registered Auth.config AND a session
// secret is available. The path prefix is reserved (manifest check
// forbids user routes under /_auth).
func mountAuthHandlers(mux *http.ServeMux) {
	// All /_auth/* endpoints sit behind the gateway rate limiter
	// (per client network, configured via mar.json["rateLimit"]).
	// request-code also has tighter limits inside the handler (ipLimiter,
	// and the address's budget in the database): the gateway one is the
	// cheap, broad first cut; the inner ones are the strict, auth-specific
	// second cut. All of them apply. Every one also refuses a POST that does
	// not say it is JSON (jsonWrites): no other site can submit one.
	mux.HandleFunc("/_auth/request-code", rateLimit(jsonWrites(handleRequestCode)))
	mux.HandleFunc("/_auth/verify-code", rateLimit(jsonWrites(handleVerifyCode)))
	mux.HandleFunc("/_auth/logout", rateLimit(jsonWrites(handleLogout)))
	mux.HandleFunc("/_auth/whoami", rateLimit(jsonWrites(handleWhoami)))
	startAuthSweeper()
}

// startAuthSweeper kicks off the background goroutine that calls
// auth.SweepExpired on every `sweepInterval`. Idempotent (sync.Once);
// no-op if the DB isn't reachable, since auth wouldn't work either
// in that state: failing loudly here would just duplicate the error
// the first request would surface.
//
// Returned stop function from auth.StartSweeper is intentionally
// discarded: the sweeper runs for the process lifetime. Test code
// that needs to stop the sweeper should call auth.StartSweeper
// directly with its own DB handle.
func startAuthSweeper() {
	sweeperOnce.Do(func() {
		db, err := dbHandle()
		if err != nil {
			fmt.Fprintf(os.Stderr, "[mar auth] sweeper not started: %v\n", err)
			return
		}
		_ = auth.StartSweeper(context.Background(), db, sweepInterval)
	})
}

// dbHandle returns the project's SQLite handle, ensuring auth tables
// are migrated on first use. Errors out cleanly when the project has
// no database configured (Auth requires a DB).
//
// The migration runs once per handle, not once per call. Every statement in
// auth.Migrate is `CREATE ... IF NOT EXISTS`, so repeating it changes nothing,
// but this function sits on the path of every request that carries a session,
// and those six statements went through the app's single connection, which
// every request shares. Keyed on the handle itself: runtime.SetDBPath closes
// the handle and opens another when the path changes, and a new handle is a
// database this process has not migrated yet.
func dbHandle() (*sql.DB, error) {
	db, err := runtime.AuthDB()
	if err != nil {
		return nil, err
	}
	authMigratedMu.Lock()
	defer authMigratedMu.Unlock()
	if authMigratedDB == db {
		return db, nil
	}
	if err := auth.Migrate(db); err != nil {
		return nil, err
	}
	authMigratedDB = db
	return db, nil
}

var (
	authMigratedMu sync.Mutex
	authMigratedDB *sql.DB // the handle auth.Migrate last succeeded on
)

// readJSON reads + decodes the request body into a map.
func readJSON(r *http.Request) (map[string]any, error) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<14)) // 16KB cap
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// writeJSON answers with v as JSON, followed by a newline. The body is
// encoded before the status goes out, so a value that does not encode is a
// 500 rather than a status with an empty body.
//
// A json.RawMessage is bytes the Mar wire encoder already wrote (the signed-in
// user, runtime.LoadUserJSON): they go out as they are, spelled like every
// other value on the wire. json.Marshal would re-encode them with its own
// escaping.
func writeJSON(w http.ResponseWriter, status int, v any) {
	var body []byte
	if raw, ok := v.(json.RawMessage); ok && len(raw) > 0 {
		body = raw
	} else {
		b, err := json.Marshal(v)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[mar] cannot encode a %d JSON answer: %v\n", status, err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		body = b
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

func writeAuthError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

// clientNetwork is the key every per-client limit counts under: the client's
// address (clientIP) grouped into the network one client controls, an IPv6
// /64 or a single IPv4 address (ratelimit.Network). Keyed by the bare
// address, an IPv6 client would get a fresh budget from each of the 2^64
// addresses of its /64.
func clientNetwork(r *http.Request) string {
	return ratelimit.Network(clientIP(r))
}

// clientIP returns the client's address. The X-Forwarded-For header is
// honored only when the connecting peer is a trusted proxy
// (isTrustedProxy); otherwise a caller could spoof the header and rotate
// their own key, defeating every per-client limiter.
//
// When honored, the list is walked right to left, the order the proxies
// wrote it in, from the peer back toward the client. Each trusted hop vouches
// for the entry to its left, so the first hop that is not a trusted proxy is
// the client, even if something upstream prepended forged entries. A hop that
// is not an address ends the walk: nothing that can be trusted wrote it, so
// the answer is the last address that was vouched for (the peer, or the
// trusted hop to its right). The answer is therefore always the peer or an
// address a trusted proxy wrote, never text a client chose.
//
// A limiter counts under clientNetwork, not under this address.
func clientIP(r *http.Request) string {
	peer := hostOnly(r.RemoteAddr)
	if !isTrustedProxy(net.ParseIP(peer)) {
		return peer
	}
	// A proxy appends to the header it received or adds a line of its own;
	// either way the lines are one list, in order (RFC 9110 section 5.3).
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	vouched := peer
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		if hop == "" {
			continue // an empty list element (RFC 9110 section 5.6.1)
		}
		addr, ok := forwardedHop(hop)
		if !ok {
			return vouched
		}
		if !isTrustedProxy(net.IP(addr.AsSlice())) {
			return addr.String()
		}
		vouched = addr.String()
	}
	return vouched
}

// forwardedHop reads one X-Forwarded-For entry: a bare address, or one a
// proxy wrote with its port ("192.0.2.1:443", "[2001:db8::1]:443") or in
// brackets ("[2001:db8::1]"). The port and any zone are dropped: they name a
// connection, not a client.
func forwardedHop(hop string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(hop)
	if err != nil {
		if ap, err := netip.ParseAddrPort(hop); err == nil {
			addr = ap.Addr()
		} else if n := len(hop); n > 2 && hop[0] == '[' && hop[n-1] == ']' {
			if addr, err = netip.ParseAddr(hop[1 : n-1]); err != nil {
				return netip.Addr{}, false
			}
		} else {
			return netip.Addr{}, false
		}
	}
	return addr.WithZone("").Unmap(), true
}

// isHTTPS reports whether the original client connected over TLS.
// Looks at both r.TLS (direct HTTPS to this process) and the
// X-Forwarded-Proto header (TLS terminated by a proxy: the
// standard prod topology on Fly.io, Cloudflare, nginx, …). Without
// the header check, `Secure` cookie flag would always be false in
// production because the proxy→app hop is plain HTTP.
//
// Used to set the `Secure` flag on auth + admin cookies. Returning
// false errs on the unsafe side (cookie still sent over HTTP), but
// the bigger picture is that any prod deploy MUST front the app
// with HTTPS: this helper just makes the flag reflect that.
func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	// X-Forwarded-Proto is honored only from a trusted proxy (same
	// gating as clientIP); otherwise a direct plaintext caller could
	// claim HTTPS and earn the Secure cookie flag. Fly and most reverse
	// proxies set this header and sit in a private/loopback network, so
	// the default trust policy covers them.
	if isTrustedProxy(net.ParseIP(hostOnly(r.RemoteAddr))) &&
		strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	return false
}

// handleRequestCode: POST /_auth/request-code  { email }
//
// Always returns 200 (after a small minimum delay) regardless of
// whether the email exists, to avoid enumeration. Errors are reserved
// for transport / rate-limiting issues.
func handleRequestCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cfg := runtime.CurrentAuth()
	secret := AuthSecret()
	if cfg == nil || secret == "" {
		writeAuthError(w, http.StatusServiceUnavailable, "auth_not_configured")
		return
	}
	body, err := readJSON(r)
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	email, _ := body["email"].(string)
	email = runtime.FoldEmail(email)
	if email == "" {
		writeAuthError(w, http.StatusBadRequest, "missing_email")
		return
	}
	// Validate email shape before any DB / SMTP work. Without this,
	// garbage like "not-an-email" would still trigger EnsureUser →
	// create a users row → fail at SMTP send. With the gateway rate
	// limit in place the DoS surface is bounded, but the row stays
	// behind. Block it upfront. Shape-only (RFC 5322 we don't try);
	// SMTP is what actually proves deliverability.
	if !project.IsValidEmail(email) {
		writeAuthError(w, http.StatusBadRequest, "invalid_email")
		return
	}
	// Rate limit before any user / email work. The client's network pays
	// for every request that gets this far, refused or not: it is the one
	// asking. The address pays only for a code that is actually sent to it,
	// so the network limit comes first, and the address's place is given
	// back on every refusal below. Charged the other way round, a client
	// over its own limit would still spend the victim's codes while no mail
	// went out, and keep that person from signing in.
	if ok, retry := ipLimiter.Allow(clientNetwork(r)); !ok {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "rate_limited", "retryAfterSeconds": int(retry.Seconds()),
		})
		return
	}
	db, err := dbHandle()
	if err != nil {
		writeAuthError(w, http.StatusServiceUnavailable, "no_database")
		return
	}
	charge, ok, retry, err := auth.ChargeCode(db, auth.UserDoor, email, time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "[mar auth] code budget failed for %s: %v\n", email, err)
		writeAuthError(w, http.StatusInternalServerError, "store_failed")
		return
	}
	if !ok {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "rate_limited", "retryAfterSeconds": int(retry.Seconds()),
		})
		return
	}
	sent := false
	defer func() {
		if !sent {
			_ = charge.Refund()
		}
	}()
	// Ensure user exists, if not, run the signup hook to create one.
	// Log the underlying error server-side so operators can diagnose
	// it; the client only ever sees the stable code. Without this
	// split, a Go-level error string (DB driver message, etc.) would
	// leak into the user's UI via the Result.Err channel.
	if _, err := runtime.EnsureUser(*cfg, email); err != nil {
		fmt.Fprintf(os.Stderr, "[mar auth] signup failed for %s: %v\n", email, err)
		writeAuthError(w, http.StatusInternalServerError, "signup_failed")
		return
	}
	// Generate the code and email it; its hash is stored only once the mail
	// has gone out (auth.StoreCode).
	code, err := auth.Code(6)
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "code_generation_failed")
		return
	}
	ttlMin := int(authCodeTTL.Minutes())
	emailBody := auth.DefaultBody(code, ttlMin)
	// User-supplied `email.body : String -> Int -> String` overrides
	// the default. Errors during user-fn evaluation surface in the
	// server log but don't block sending: fall back to the default
	// so a malformed template doesn't lock users out.
	if cfg.EmailBody != nil {
		if custom, err := runtime.ApplyEmailBody(cfg.EmailBody, code, ttlMin); err != nil {
			fmt.Fprintf(os.Stderr, "[mar auth] email.body fn failed (%v); using default body\n", err)
		} else {
			emailBody = custom
		}
	}
	// From address: mar.json's `mail.from` is the single source of
	// truth: the address registered with the SMTP provider
	// (Resend, SendGrid, SES, …). mailFrom() returns the manifest
	// value at boot. An empty string in dev (no mail block) is
	// fine because the stdout sink doesn't actually transmit
	// anywhere; the fallback below keeps the From: header
	// syntactically valid.
	fromAddr := mailFrom()
	if fromAddr == "" {
		fromAddr = "noreply@localhost"
	}
	if err := auth.Send(SMTP(), auth.Email{
		From:    fromAddr,
		To:      email,
		Subject: cfg.EmailSubject,
		Body:    emailBody,
	}); err != nil {
		// Same pattern as the signup hook above: log full SMTP /
		// provider error for ops, surface only a stable code so the
		// user's UI doesn't end up showing "EOF" or "535 auth
		// failed" or whatever the upstream returned.
		fmt.Fprintf(os.Stderr, "[mar auth] send failed for %s: %v\n", email, err)
		writeAuthError(w, http.StatusInternalServerError, "send_failed")
		return
	}
	// The mail is out: the address keeps the charge even if storing the
	// code fails below.
	sent = true
	if err := auth.StoreCode(db, auth.UserCodes, secret, email, code, signInKey(r), time.Now(), authCodeTTL); err != nil {
		fmt.Fprintf(os.Stderr, "[mar auth] storing the code failed for %s: %v\n", email, err)
		writeAuthError(w, http.StatusInternalServerError, "store_failed")
		return
	}
	// Constant-ish minimum delay to mask whether the email existed.
	time.Sleep(150 * time.Millisecond)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleVerifyCode: POST /_auth/verify-code  { email, code }
//
// On success: deletes the code, mints a session, sets a cookie, returns
// the user record as JSON. On failure: generic error to avoid info leak.
func handleVerifyCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cfg := runtime.CurrentAuth()
	secret := AuthSecret()
	if cfg == nil || secret == "" {
		writeAuthError(w, http.StatusServiceUnavailable, "auth_not_configured")
		return
	}
	body, err := readJSON(r)
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	email, _ := body["email"].(string)
	codeStr, _ := body["code"].(string)
	email = runtime.FoldEmail(email)
	codeStr = strings.TrimSpace(codeStr)
	if email == "" || codeStr == "" {
		writeAuthError(w, http.StatusBadRequest, "missing_fields")
		return
	}
	db, err := dbHandle()
	if err != nil {
		writeAuthError(w, http.StatusServiceUnavailable, "no_database")
		return
	}
	// One guess at the address's newest live code, taken before it is
	// compared (auth.CheckCode). A right guess uses the code up, so one code
	// never mints two sessions.
	check, err := auth.CheckCode(db, auth.UserCodes, secret, email, codeStr, signInKey(r), time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "[mar auth] code check failed for %s: %v\n", email, err)
		writeAuthError(w, http.StatusInternalServerError, "code_consume")
		return
	}
	switch check {
	case auth.CodeSpent:
		writeAuthError(w, http.StatusUnauthorized, "too_many_attempts")
		return
	case auth.CodeWrong:
		writeAuthError(w, http.StatusUnauthorized, "invalid_code")
		return
	}
	now := time.Now().Unix()
	// Resolve user.
	userID, err := runtime.LookupUserID(*cfg, email)
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "user_lookup")
		return
	}
	// Mint session.
	tok, err := auth.Token()
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "token_failed")
		return
	}
	sessTTL := authSessTTL
	if cfg.SessionDuration > 0 {
		sessTTL = time.Duration(cfg.SessionDuration) * time.Second
	}
	exp := time.Now().Add(sessTTL).Unix()
	// The session names the table and the address it was minted for, as
	// well as the row: sessionUserID honors it only while that row still
	// holds that address in that table.
	if _, err := db.Exec(
		`INSERT INTO _mar_auth_sessions (token_hash, user_id, expires_at, created_at, last_used_at, auth_table, identity) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		auth.Hash(secret, tok), userID, exp, now, now, cfg.Entity.Table, runtime.FoldEmail(email),
	); err != nil {
		writeAuthError(w, http.StatusInternalServerError, "session_failed")
		return
	}
	// Set cookie, for browsers. SameSite=Lax, HttpOnly, Secure when
	// over HTTPS. `isHTTPS` checks both direct TLS and
	// X-Forwarded-Proto so the flag stays correct behind Fly's proxy
	// (where r.TLS is always nil because TLS terminates upstream).
	//
	// Both Expires AND Max-Age are set. By RFC 6265, Max-Age alone
	// marks a cookie as persistent, and when both are present Max-Age
	// wins; Expires is for a client that reads only the older
	// attribute. Native clients do not use this cookie: they take the
	// token from the header below, and their HTTP session neither
	// stores nor sends cookies (MarHTTP.session in the iOS runtime).
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    tok,
		Path:     "/",
		Expires:  time.Now().Add(sessTTL),
		MaxAge:   int(sessTTL.Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	// Native clients (iOS/Android/etc.) read the token from this
	// header and stash it in platform secure storage to attach as
	// `Authorization: Bearer <tok>` on subsequent requests. Web
	// clients ignore the header: they got the same value as an
	// HttpOnly cookie above, which their browser handles automatically.
	w.Header().Set(bearerTokenHeader, tok)
	// Return the user record.
	userJSON, err := runtime.LoadUserJSON(*cfg, userID)
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "load_user")
		return
	}
	writeJSON(w, http.StatusOK, userJSON)
}

// handleLogout: POST /_auth/logout
//
// Server-side: deletes the session row by hash. Client-side: cookie is
// overwritten with Max-Age=0. Idempotent.
func handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if tok := extractSessionToken(r); tok != "" {
		secret := AuthSecret()
		if db, err := dbHandle(); err == nil && secret != "" {
			_, _ = db.Exec(`DELETE FROM _mar_auth_sessions WHERE token_hash = ?`,
				auth.Hash(secret, tok))
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleWhoami: GET /_auth/whoami
//
// Returns the current user as JSON, or null if there's no valid session.
// Mirrors the unix `whoami` command's shape: the frontend session-probe
// endpoint the client hits to learn who (if anyone) is logged in.
func handleWhoami(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cfg := runtime.CurrentAuth()
	secret := AuthSecret()
	if cfg == nil || secret == "" {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	tok := extractSessionToken(r)
	if tok == "" {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	db, err := dbHandle()
	if err != nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	userID, ok := requestSessionUserID(r, db, secret, tok, *cfg)
	if !ok {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	userJSON, err := runtime.LoadUserJSON(*cfg, userID)
	if err != nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	writeJSON(w, http.StatusOK, userJSON)
}

// extractSessionToken returns the raw session token from a request,
// trying both transports, `Authorization: Bearer <token>` first, then
// the session cookie, and returns "" if neither is present.
//
// Two transports because Mar has two kinds of clients:
//
//   - Web (browser): HttpOnly cookie. JS code can't read or attach it,
//     which is the whole point: XSS can't exfiltrate a session.
//   - Native runtimes (iOS/macOS/Android/Windows): Authorization header.
//     The native app stores the token in the platform's secure storage
//     (Keychain on Apple, EncryptedSharedPreferences on Android, etc.)
//     and attaches it explicitly per request. Cookie persistence across
//     app launches is unreliable on most non-Apple platforms; an
//     explicit header sidesteps the whole stack of per-platform cookie
//     jar bugs.
//
// Bearer wins over cookie if both are present. In practice the same
// client never sends both (web has no token to bear; the iOS runtime's
// URLSession neither stores nor sends cookies, and removes a
// mar_session cookie left in the shared jar at launch and on sign-out),
// but if a misbehaving proxy were to inject a stale cookie alongside a
// fresh Authorization header, the header is the source of truth.
func extractSessionToken(r *http.Request) string {
	if tok := bearerToken(r); tok != "" {
		return tok
	}
	if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}

// bearerToken returns the token of an `Authorization: Bearer <token>`
// header, or "" when the request has none. The scheme is case-insensitive
// (RFC 7235).
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}

// bearerTokenHeader is the response header carrying the session token to
// native clients on successful /_auth/verify-code. Web clients ignore
// it (they use the Set-Cookie that comes alongside); the iOS/Android/etc
// runtimes read it and stash the value in platform secure storage.
//
// Header (rather than wrapping the response body in `{user, token}`)
// because it keeps the wire shape of the user record stable: Mar code
// receives `Result String User` regardless of platform, and the
// runtime layer hides the credential ferrying.
const bearerTokenHeader = "X-Mar-Auth-Token"

// SignInKeyHeader carries the key of the client asking for a sign-in code,
// a random string the client keeps: the browser in localStorage, the iOS app
// in the Keychain. On request-code the code is kept for that key, and on
// verify-code a guess reaches only the codes kept for it (auth.CheckCode), at
// both sign-in doors. A request without it is from a client that keeps no
// key. Exported for the iOS runtime's test, which checks the phone sends it.
const SignInKeyHeader = "X-Mar-Sign-In-Key"

// signInKey is the key a sign-in request carries, "" for none.
func signInKey(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get(SignInKeyHeader))
}

// sessionUserID returns the user_id for a live session token, or false if
// the token doesn't match one. It records the second the session was used in
// last_used_at, and skips the write when that second is already recorded.
//
// A session holds the row it was minted for by id, and ids are not a user's
// for good: a table renamed by the migrator counts from 1, and a deleted
// row's id can be given to the next row. So a session is also bound to the
// Auth table and to the address the user signed in with, and is live only
// while that table is the Auth table and the row with that id still holds
// that address (runtime.UserHoldsIdentity). A session that fails either is
// deleted: no later state of the database makes it right. A user whose
// address is changed signs in with the new one.
func sessionUserID(db *sql.DB, secret, rawToken string, cfg runtime.VAuth) (int64, bool) {
	now := time.Now().Unix()
	tokenHash := auth.Hash(secret, rawToken)
	var userID, lastUsed int64
	var table, identity sql.NullString
	row := db.QueryRow(
		`SELECT user_id, last_used_at, auth_table, identity FROM _mar_auth_sessions WHERE token_hash = ? AND expires_at >= ?`,
		tokenHash, now,
	)
	if err := row.Scan(&userID, &lastUsed, &table, &identity); err != nil {
		return 0, false
	}
	drop := func() (int64, bool) {
		_, _ = db.Exec(`DELETE FROM _mar_auth_sessions WHERE token_hash = ?`, tokenHash)
		return 0, false
	}
	if !table.Valid || !identity.Valid || table.String != cfg.Entity.Table {
		return drop()
	}
	holds, err := runtime.UserHoldsIdentity(cfg, userID, identity.String)
	if err != nil {
		return 0, false
	}
	if !holds {
		return drop()
	}
	if lastUsed != now {
		_, _ = db.Exec(`UPDATE _mar_auth_sessions SET last_used_at = ? WHERE token_hash = ?`,
			now, tokenHash)
	}
	return userID, true
}

// sessionMemo remembers, for the life of ONE request, which user its session
// token resolved to.
//
// A request to a protected service asks this question twice: once to hand the
// handler its user, and once more after the handler returns, so the request
// log can name who made it. Each ask reads the session and the user's row on
// the app's single connection. The answer is a fact about the request, so it
// is looked up once and carried on the request's context.
//
// Only a successful lookup is remembered; a miss is looked up each time. On sign-out,
// handleLogout deletes the session without looking it up first, so the memo
// is still empty when the request log asks, and that entry names nobody.
type sessionMemo struct {
	token  string
	userID int64
	ok     bool
}

type sessionMemoKey struct{}

// withSessionMemo gives a request somewhere to remember its session.
func withSessionMemo(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), sessionMemoKey{}, &sessionMemo{}))
}

// requestSessionUserID is sessionUserID, asked at most once per request for a
// token that resolves. A request with no memo (a handler reached without the
// instrumenting middleware, as tests do) asks every time.
func requestSessionUserID(r *http.Request, db *sql.DB, secret, rawToken string, cfg runtime.VAuth) (int64, bool) {
	memo, _ := r.Context().Value(sessionMemoKey{}).(*sessionMemo)
	if memo != nil && memo.ok && memo.token == rawToken {
		return memo.userID, true
	}
	uid, ok := sessionUserID(db, secret, rawToken, cfg)
	if memo != nil && ok {
		*memo = sessionMemo{token: rawToken, userID: uid, ok: true}
	}
	return uid, ok
}
