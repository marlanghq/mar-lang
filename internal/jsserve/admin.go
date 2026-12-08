// Admin HTTP handlers: the parallel of auth.go's /_auth/* endpoints,
// for the framework's built-in admin panel served at /_mar/admin.
//
// Routes mounted by mountAdminHandlers (full list documented inline
// at that function: auth, static assets, services, page shell).
//
// All endpoints are rate-limited per client network (separate buckets
// from /_auth/* so an attacker pounding user-auth doesn't block admin
// login). Cookies are HMAC-signed using the same auth.sessionSecret
// the user-auth uses (see docs/admin-panel.md §3.2a).

package jsserve

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"mar/internal/admin"
	"mar/internal/auth"
	"mar/internal/project"
	"mar/internal/runtime"
)

const (
	// adminCookieName is intentionally distinct from `mar_session` so
	// the two flows can coexist on the same domain without colliding.
	adminCookieName = "mar_admin_session"

	// adminAuthDelayMs floors the response time of request-code so an
	// attacker can't time-probe admin membership. 150ms matches the
	// user-auth value.
	adminAuthDelayMs = 150
)

// adminIPLimiter is a separate rate bucket from ipLimiter (which
// covers /_auth/*), with the same shape: 20 code requests per hour per
// client network, so a flood of app sign-ins does not lock admins out. Like
// ipLimiter it brakes traffic and protects no account: one client may hold
// many networks. What bounds the guesses at an admin's codes is the
// address's budget in the database (auth.ChargeCode).
var adminIPLimiter = newNetworkLimiter()

// mountAdminHandlers registers all /_mar/admin/* routes on mux.
// Called from ServeLive once the admin schema is ready. Routes:
//
//	/_mar/admin/auth/{request-code, verify-code, logout}
//	  : passwordless email-code flow (the Mar panel's login posts here)
//
//	/_mar/admin/api/mar/{server-info, db-stats, recent-requests,
//	                     entities, entity-rows, backups}
//	  : introspection in the frontend Mar wire format, consumed by the
//	     panel's Mar.Admin.* effects.
//
//	/_mar/admin/api/database-backup/<id>   - backup download (raw bytes)
//
//	/_mar/admin/program.json   - the compiled Mar panel program
//	/_mar/admin[/...]          - the panel's HTML shell; client routes
//	     (/login, /table/*) load on direct nav / reload.
func mountAdminHandlers(mux *http.ServeMux) {
	// All /_mar/admin/auth/* and /_mar/admin/api/* endpoints sit
	// behind the gateway rate limiter (per client network,
	// mar.json["rateLimit"]). /_mar/admin/auth/request-code additionally
	// has adminIPLimiter (20/h) and the address's code budget running
	// inside the handler: see handleAdminRequestCode. The sign-in endpoints refuse a POST that does not say
	// it is JSON (jsonWrites), as /_auth/* does; the /api/* ones answer
	// GET only.
	mux.HandleFunc("/_mar/admin/auth/request-code", rateLimit(jsonWrites(handleAdminRequestCode)))
	mux.HandleFunc("/_mar/admin/auth/verify-code", rateLimit(jsonWrites(handleAdminVerifyCode)))
	mux.HandleFunc("/_mar/admin/auth/logout", rateLimit(jsonWrites(handleAdminLogout)))

	// /_mar/admin/api/mar/*: introspection serialized in the frontend Mar
	// wire format (runtime.EncodeValueJSON ↔ jsToMar, so a typed Dict
	// survives the round-trip), consumed by the panel's Mar.Admin.* effects.
	// Gated by the admin session cookie, same as every /api/ route.
	mux.HandleFunc("/_mar/admin/api/mar/server-info", rateLimit(handleAdminMarServerInfo))
	mux.HandleFunc("/_mar/admin/api/mar/db-stats", rateLimit(handleAdminMarDBStats))
	mux.HandleFunc("/_mar/admin/api/mar/recent-requests", rateLimit(handleAdminMarRecentRequests))
	mux.HandleFunc("/_mar/admin/api/mar/entities", rateLimit(handleAdminMarEntities))
	mux.HandleFunc("/_mar/admin/api/mar/entity-rows", rateLimit(handleAdminMarEntityRows))
	mux.HandleFunc("/_mar/admin/api/mar/backups", rateLimit(handleAdminMarBackups))

	// The Mar-native admin panel: the default at /_mar/admin (login +
	// dashboard + per-table browser, all in one Mar program compiled at boot).
	// Subtree so its client routes (/login, /table/*) load on direct nav /
	// reload; the exact program.json route wins over the subtree.
	mux.HandleFunc("/_mar/admin/program.json", handleAdminMarProgram)
	mux.HandleFunc("/_mar/admin", handleAdminMarShell)
	mux.HandleFunc("/_mar/admin/", handleAdminMarShell)

	mountAdminBackupHandlers(mux)
}

// requireAdminSession is the per-request auth check used by every
// /_mar/admin/api/* handler that needs to know who's logged in.
//
// Reads the mar_admin_session cookie, looks up the row in
// _mar_admin_sessions (DB-per-request: no in-memory cache), returns
// the admin's email on hit.
//
// Errors are distinguished by the caller:
//   - admin.ErrNoSession → missing/invalid/expired cookie or
//     non-admin email. Caller renders 401 ("you're not signed in").
//   - any other error → DB / infrastructure failure. Caller should
//     render 503 ("session check unavailable") rather than 401, so
//     a transient contention doesn't masquerade as a logged-out user
//     and trigger the SPA to render "unavailable" panels.
//
// Belt-and-suspenders: even when the cookie resolves to a session,
// re-check that the email is still in _mar_admins. Closes the gap
// between an admin removal triggering session DELETE and a still-
// in-flight request that loaded the session row before the DELETE
// landed.
func requireAdminSession(r *http.Request) (string, error) {
	c, err := r.Cookie(adminCookieName)
	if err != nil || c.Value == "" {
		return "", admin.ErrNoSession
	}
	secret := AuthSecret()
	if secret == "" {
		return "", admin.ErrNoSession
	}
	db, err := adminDB()
	if err != nil {
		// Real DB error: caller should 503, not 401.
		return "", fmt.Errorf("admin session: %w", err)
	}
	email, err := admin.LookupSession(db, secret, c.Value, time.Now())
	if err != nil {
		// LookupSession already returns ErrNoSession for missing /
		// expired rows; any other error is a real DB error. Pass
		// both up unchanged: caller decides 401 vs 503 by checking
		// errors.Is(err, admin.ErrNoSession).
		return "", err
	}
	if !admin.IsAdmin(db, email) {
		return "", admin.ErrNoSession
	}
	return email, nil
}

// gateAdminSession is the typical handler-level entry point. Returns
// the admin email when authenticated, or writes the right HTTP error
// (401 for no-session, 503 for DB failure) and returns ("", false).
// Centralizes the response shape so each /api/* handler stays a
// one-liner.
func gateAdminSession(w http.ResponseWriter, r *http.Request) (email string, ok bool) {
	email, err := requireAdminSession(r)
	if err == nil {
		return email, true
	}
	if errors.Is(err, admin.ErrNoSession) {
		writeAuthError(w, http.StatusUnauthorized, "no_session")
		return "", false
	}
	writeAuthError(w, http.StatusServiceUnavailable, "session_check_failed")
	return "", false
}

// handleAdminRequestCode: POST /_mar/admin/auth/request-code  { email }
//
// Always returns 200 (after a small minimum delay) regardless of
// whether the email is in _mar_admins, to avoid enumeration. Errors
// are reserved for transport issues and the per-network limit. An
// admin's address past its code budget (auth.CodesPerHour,
// auth.CodesPerDay) gets the answer a stranger gets: 200 and no mail.
// A 429 there would tell anyone who asks four times which addresses
// are admins.
//
// In dev (no SMTP configured), the code prints to the terminal so
// `mar dev` works zero-config. In prod, the code is sent via the
// shared SMTP from mar.json["mail"].
func handleAdminRequestCode(w http.ResponseWriter, r *http.Request) {
	startedAt := time.Now()
	defer minDelay(startedAt, adminAuthDelayMs)

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	secret := AuthSecret()
	if secret == "" {
		writeAuthError(w, http.StatusServiceUnavailable, "admin not configured")
		return
	}
	if ok, retry := adminIPLimiter.Allow(clientNetwork(r)); !ok {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "rate_limited", "retryAfterSeconds": int(retry.Seconds()),
		})
		return
	}
	body, err := readJSON(r)
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	email, _ := body["email"].(string)
	email = strings.TrimSpace(strings.ToLower(email))
	if email == "" {
		writeAuthError(w, http.StatusBadRequest, "missing_email")
		return
	}
	// Validate email shape: same reasoning as /_auth/request-code.
	// Even though IsAdmin gates the actual send/issue downstream,
	// rejecting garbage upfront keeps the codepath clean.
	if !project.IsValidEmail(email) {
		writeAuthError(w, http.StatusBadRequest, "invalid_email")
		return
	}

	db, err := adminDB()
	if err != nil {
		writeAuthError(w, http.StatusServiceUnavailable, "no_database")
		return
	}

	// Always return ok:true downstream. Whether we actually issue +
	// send is gated on IsAdmin without exposing the result.
	if !admin.IsAdmin(db, email) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	charge, ok, _, err := auth.ChargeCode(db, auth.AdminDoor, email, time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "[mar admin] code budget failed: %v\n", err)
		writeAuthError(w, http.StatusInternalServerError, "issue_code")
		return
	}
	if !ok {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	sent := false
	defer func() {
		if !sent {
			_ = charge.Refund()
		}
	}()
	// Generate the code and email it; it is stored only once the mail has
	// gone out (admin.StoreCode).
	code, err := auth.Code(6)
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "issue_code")
		return
	}

	// Send. auth.Send routes through MailSink.Stdout when the SMTP
	// host is empty, so dev-mode (no SMTP configured) just prints
	// the code to the terminal: same path the user-auth dev flow
	// already uses. In prod, it goes via the SMTP from mar.json.
	smtpCfg := SMTP()
	from := smtpCfg.Username // sane fallback if mail.from isn't plumbed
	if maybe := mailFrom(); maybe != "" {
		from = maybe
	}
	if err := auth.Send(smtpCfg, auth.Email{
		From:    from,
		To:      email,
		Subject: "Admin sign-in code",
		Body: fmt.Sprintf(
			"Your admin sign-in code is %s.\n\nIt expires in %d minutes.\n",
			code, int(admin.CodeTTL.Minutes()),
		),
	}); err != nil {
		writeAuthError(w, http.StatusInternalServerError, "send")
		return
	}
	// The mail is out: the address keeps the charge even if storing the
	// code fails below.
	sent = true
	if err := admin.StoreCode(db, secret, email, code, signInKey(r), time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "[mar admin] storing the code failed: %v\n", err)
		writeAuthError(w, http.StatusInternalServerError, "issue_code")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleAdminVerifyCode: POST /_mar/admin/auth/verify-code  { email, code }
//
// On success: mints a session, sets the admin cookie, returns
// {email}. On failure: generic 401 with no enumeration leak.
func handleAdminVerifyCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	secret := AuthSecret()
	if secret == "" {
		writeAuthError(w, http.StatusServiceUnavailable, "admin not configured")
		return
	}
	body, err := readJSON(r)
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	email, _ := body["email"].(string)
	codeStr, _ := body["code"].(string)
	email = strings.TrimSpace(strings.ToLower(email))
	codeStr = strings.TrimSpace(codeStr)
	if email == "" || codeStr == "" {
		writeAuthError(w, http.StatusBadRequest, "missing_fields")
		return
	}

	db, err := adminDB()
	if err != nil {
		writeAuthError(w, http.StatusServiceUnavailable, "no_database")
		return
	}

	now := time.Now()
	res, err := admin.VerifyCode(db, secret, email, codeStr, signInKey(r), now)
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "verify")
		return
	}
	switch res {
	case admin.VerifyTooManyAttempts:
		writeAuthError(w, http.StatusUnauthorized, "too_many_attempts")
		return
	case admin.VerifyInvalid:
		writeAuthError(w, http.StatusUnauthorized, "invalid_code")
		return
	case admin.VerifyOK:
		// fall through
	}

	// Defense in depth: even though the code matched, only mint a
	// session if the email is still in _mar_admins. Catches the
	// edge case where an admin was removed between request-code and
	// verify-code in the same window.
	if !admin.IsAdmin(db, email) {
		writeAuthError(w, http.StatusUnauthorized, "invalid_code")
		return
	}

	tok, err := admin.CreateSession(db, secret, email, now)
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "session")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     adminCookieName,
		Value:    tok,
		Path:     "/_mar/admin",
		MaxAge:   int(admin.SessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]string{"email": email})
}

// handleAdminLogout: POST /_mar/admin/auth/logout
//
// Server-side: deletes the session row by hash. Client-side: cookie
// is overwritten with Max-Age=0. Idempotent.
func handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c, err := r.Cookie(adminCookieName); err == nil && c.Value != "" {
		secret := AuthSecret()
		if db, dbErr := adminDB(); dbErr == nil && secret != "" {
			_ = admin.DeleteSession(db, secret, c.Value)
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookieName,
		Value:    "",
		Path:     "/_mar/admin",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// adminDB opens the project's SQLite handle for admin endpoints.
// Same DB the user-auth uses (one mar.db per project), but bypasses
// auth.Migrate: admin schema was already created at boot, and we
// don't want a user-auth schema problem to lock out the admin panel.
func adminDB() (*sql.DB, error) {
	return runtime.OpenDB()
}

// minDelay sleeps until at least `floorMs` milliseconds have
// elapsed since `started`. Used by request-code to mask whether
// the email matched an admin row.
func minDelay(started time.Time, floorMs int) {
	elapsed := time.Since(started)
	floor := time.Duration(floorMs) * time.Millisecond
	if elapsed < floor {
		time.Sleep(floor - elapsed)
	}
}

// mailFrom returns the configured `mail.from` address (used as the
// envelope From for admin sign-in emails). Falls back to "" if no
// mail block is configured. Reads from the same SMTP config the
// user-auth uses; if both are configured, they share the From.
//
// The actual lookup is a thin pass-through to the manifest because
// jsserve doesn't keep a separate "mail.from" cache, but to avoid
// re-reading mar.json per request, we plumb it via SetAdminMailFrom
// at boot.
func mailFrom() string {
	authMu.RLock()
	defer authMu.RUnlock()
	return adminMailFrom
}

var adminMailFrom string

// SetAdminMailFrom is called by the CLI (mar dev / mar-runtime)
// at boot to wire the manifest's `mail.from` for admin emails. Same
// lifecycle as SetAuthRuntime.
func SetAdminMailFrom(from string) {
	authMu.Lock()
	adminMailFrom = from
	authMu.Unlock()
}
