// Admin auth: primitives for the passwordless email-code flow,
// kept separate from package auth to avoid leaking framework session
// details into the user-auth surface. Reuses auth.Hash / auth.Code /
// auth.Token / auth.Equal so the cryptographic shape matches, and
// shares with user-auth how codes are budgeted, stored and checked
// (auth.ChargeCode, auth.StoreCode, auth.CheckCode).
//
// Tables (created by EnsureSchema in admin.go):
//
//   _mar_admin_codes      ephemeral 6-digit codes (hashed), TTL minutes
//   _mar_admin_sessions   session token (hashed) + email + expiresAt
//
// Both code and token storage use TEXT (base64): same convention as
// _mar_auth_codes / _mar_auth_sessions on the user-auth side.

package admin

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"mar/internal/auth"
)

// CodeTTL is how long a generated 6-digit code stays valid before
// it's no longer accepted by VerifyCode. Mirrors the user-auth
// default; intentionally short so a leaked email transcript can't
// be replayed days later.
const CodeTTL = 10 * time.Minute

// SessionTTL is the lifetime of an admin session cookie. Shorter
// than user-auth's 30 days because admin = sensitive (see §3.3).
const SessionTTL = 12 * time.Hour

// IsAdmin returns true when `email` (already canonicalized) is in
// _mar_admins. Used by RequestCode to decide whether to send.
//
// Returns false for any unexpected error too: RequestCode treats
// "is this an admin" probes as opaque (no enumeration leak).
func IsAdmin(db *sql.DB, email string) bool {
	if db == nil || email == "" {
		return false
	}
	var n int
	err := db.QueryRow(`SELECT 1 FROM _mar_admins WHERE email = ? LIMIT 1`, email).Scan(&n)
	return err == nil
}

// codeTable is where the admin door keeps its codes, for the code
// functions shared with the app's own sign-in (package auth). The table
// has no integer key of its own, so its rowid stands in.
var codeTable = auth.CodeTable{
	Table:    "_mar_admin_codes",
	ID:       "rowid",
	Email:    "email",
	Hash:     "codeHash",
	Attempts: "attempts",
	Expires:  "expiresAt",
	Created:  "createdAt",
	Client:   "clientHash",
	Unit:     time.Millisecond,
}

// StoreCode keeps code, which has just been mailed to the admin at
// email, valid for CodeTTL, for the client whose key is client ("" for a
// client that sent none; see auth.CheckCode). The caller generates the code (auth.Code),
// takes a place in the address's budget (auth.ChargeCode with
// auth.AdminDoor) and sends the mail first: a code is stored only once
// it went out, so none can be guessed that nobody received.
//
// StoreCode does NOT check admin membership: that's IsAdmin's job.
//
// `now` is injected so tests can pin time. Production passes
// time.Now().
func StoreCode(db *sql.DB, secret, email, code, client string, now time.Time) error {
	if db == nil {
		return errors.New("admin.StoreCode: nil db")
	}
	if secret == "" {
		return errors.New("admin.StoreCode: empty session secret")
	}
	if err := auth.StoreCode(db, codeTable, secret, email, code, client, now, CodeTTL); err != nil {
		return fmt.Errorf("admin.StoreCode: %w", err)
	}
	return nil
}

// VerifyCodeResult is the outcome of VerifyCode. Each variant maps
// to a specific HTTP status the handler returns.
type VerifyCodeResult int

const (
	// VerifyOK: code matched, row deleted, caller should mint a session.
	VerifyOK VerifyCodeResult = iota
	// VerifyInvalid: the code didn't match, it was the code's last guess, or
	// there is no live code with a guess left for this email. Caller returns
	// 401 with a generic "invalid_code" message.
	//
	// A guess that uses up a code answers the same as any other wrong one,
	// unlike at the app's door: only an admin's address has codes, so
	// "too many attempts" after five guesses would tell an admin's address
	// from everyone else's.
	VerifyInvalid
)

// VerifyCode spends one guess on the admin's newest live code asked for
// with the guessing client's key, and compares (auth.CheckCode): the guess
// is counted before the comparison, so concurrent guesses get no more than
// auth.MaxCodeAttempts tries at any one code.
//
// Returns VerifyOK on a successful match (caller mints session).
func VerifyCode(db *sql.DB, secret, email, candidate, client string, now time.Time) (VerifyCodeResult, error) {
	if db == nil {
		return VerifyInvalid, errors.New("admin.VerifyCode: nil db")
	}
	if secret == "" {
		return VerifyInvalid, errors.New("admin.VerifyCode: empty session secret")
	}
	check, err := auth.CheckCode(db, codeTable, secret, email, candidate, client, now)
	if err != nil {
		return VerifyInvalid, fmt.Errorf("admin.VerifyCode: %w", err)
	}
	if check == auth.CodeRight {
		return VerifyOK, nil
	}
	return VerifyInvalid, nil
}

// CreateSession mints a session token, persists its hash, returns
// the plaintext token (which becomes the cookie value).
func CreateSession(db *sql.DB, secret, email string, now time.Time) (token string, err error) {
	token, err = auth.Token()
	if err != nil {
		return "", fmt.Errorf("admin.CreateSession: %w", err)
	}
	hash := auth.Hash(secret, token)
	expires := now.Add(SessionTTL).UnixMilli()
	_, err = db.Exec(`
		INSERT INTO _mar_admin_sessions (tokenHash, email, expiresAt, createdAt)
		VALUES (?, ?, ?, ?)
	`, hash, email, expires, now.UnixMilli())
	if err != nil {
		return "", fmt.Errorf("admin.CreateSession insert: %w", err)
	}
	// Update last login on the admin row so `mar fly admin list` can
	// surface "who actually used this".
	_, _ = db.Exec(`UPDATE _mar_admins SET lastLoginAt = ? WHERE email = ?`,
		now.UnixMilli(), email)
	return token, nil
}

// LookupSession resolves a cookie value to an admin email by hash
// lookup. Returns "" + ErrNoSession when the token is unknown,
// expired, or revoked. This is the per-request validation step the
// middleware calls: the source of truth is the DB row, not the
// cookie itself.
//
// Cleanup of expired rows happens lazily here: when a session is
// looked up and found expired, we DELETE it. Older expired rows
// stick around until something prunes them (a periodic sweeper, or
// a future EnsureSchema migration adding a TTL trigger).
func LookupSession(db *sql.DB, secret, token string, now time.Time) (string, error) {
	if db == nil || secret == "" || token == "" {
		return "", ErrNoSession
	}
	hash := auth.Hash(secret, token)
	var email string
	var expires int64
	err := db.QueryRow(`
		SELECT email, expiresAt
		FROM _mar_admin_sessions
		WHERE tokenHash = ?
		LIMIT 1
	`, hash).Scan(&email, &expires)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNoSession
		}
		return "", fmt.Errorf("admin.LookupSession: %w", err)
	}
	if expires < now.UnixMilli() {
		_, _ = db.Exec(`DELETE FROM _mar_admin_sessions WHERE tokenHash = ?`, hash)
		return "", ErrNoSession
	}
	return email, nil
}

// DeleteSession revokes a session by token. Used by the logout
// handler. Idempotent: unknown tokens are a no-op.
func DeleteSession(db *sql.DB, secret, token string) error {
	if db == nil || secret == "" || token == "" {
		return nil
	}
	hash := auth.Hash(secret, token)
	_, err := db.Exec(`DELETE FROM _mar_admin_sessions WHERE tokenHash = ?`, hash)
	if err != nil {
		return fmt.Errorf("admin.DeleteSession: %w", err)
	}
	return nil
}

// ErrNoSession is returned by LookupSession when the cookie doesn't
// resolve to a live session row. Distinguished from a real DB error
// so the middleware can return 401 (not 500) without losing the
// cause for logging.
var ErrNoSession = errors.New("admin: no session")
