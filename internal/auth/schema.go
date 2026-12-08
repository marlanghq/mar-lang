package auth

import (
	"database/sql"
	"fmt"
)

// Migrate creates the framework-managed auth tables if they're missing.
// Idempotent: safe to call on every dispatcher boot. The tables use
// the `_mar_` prefix (reserved by the manifest checker) so they don't
// collide with user-defined entities.
//
// locked_at in _mar_auth_codes is not written: a code whose attempts
// reached MaxCodeAttempts takes no more guesses (see CheckCode).
func Migrate(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS _mar_auth_codes (
            id          INTEGER PRIMARY KEY AUTOINCREMENT,
            email       TEXT    NOT NULL,
            code_hash   TEXT    NOT NULL,
            attempts    INTEGER NOT NULL DEFAULT 0,
            expires_at  INTEGER NOT NULL,
            created_at  INTEGER NOT NULL,
            locked_at   INTEGER,
            client_hash TEXT
        )`,
		`CREATE INDEX IF NOT EXISTS _mar_auth_codes_email_idx
            ON _mar_auth_codes(email)`,
		`CREATE INDEX IF NOT EXISTS _mar_auth_codes_expires_idx
            ON _mar_auth_codes(expires_at)`,
		`CREATE TABLE IF NOT EXISTS _mar_auth_sessions (
            id            INTEGER PRIMARY KEY AUTOINCREMENT,
            token_hash    TEXT    NOT NULL UNIQUE,
            user_id       INTEGER NOT NULL,
            expires_at    INTEGER NOT NULL,
            created_at    INTEGER NOT NULL,
            last_used_at  INTEGER NOT NULL,
            auth_table    TEXT,
            identity      TEXT
        )`,
		`CREATE INDEX IF NOT EXISTS _mar_auth_sessions_token_idx
            ON _mar_auth_sessions(token_hash)`,
		`CREATE INDEX IF NOT EXISTS _mar_auth_sessions_user_idx
            ON _mar_auth_sessions(user_id)`,
	}
	for _, sqlText := range stmts {
		if _, err := db.Exec(sqlText); err != nil {
			return fmt.Errorf("auth.Migrate: %w", err)
		}
	}
	if err := migrateSessionBinding(db); err != nil {
		return err
	}
	if err := MigrateCodeClients(db, UserCodes); err != nil {
		return err
	}
	return MigrateCodeSends(db)
}

// migrateSessionBinding gives a sessions table created without them the
// auth_table and identity columns: the Auth table a session was minted for,
// and the folded address of the user it was minted for. A session is honored
// only while that table is the Auth table and the row with its user_id still
// holds that address (sessionUserID in jsserve). A session without them can
// never be honored, so the sessions the table already holds are deleted in the
// same transaction: each of those users signs in once more.
func migrateSessionBinding(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("auth.Migrate: %w", err)
	}
	defer tx.Rollback()
	added, err := addMissingColumns(tx, "_mar_auth_sessions", "auth_table", "identity")
	if err != nil {
		return fmt.Errorf("auth.Migrate: %w", err)
	}
	if !added {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM _mar_auth_sessions`); err != nil {
		return fmt.Errorf("auth.Migrate: %w", err)
	}
	return tx.Commit()
}

// SweepExpired deletes auth codes that expired more than a day ago,
// sessions that expired at all, and code sends older than a day (the
// longest window ChargeCode counts). The 24h code grace lets us inspect
// recent activity if a user reports an issue. Sessions don't get the
// same grace: once expired they can't be honored anyway, so keeping
// them around just bloats the table.
//
// Called by the background sweeper started in StartSweeper. Idempotent
// and concurrency-safe (DELETE is atomic per statement); two calls
// racing each other are fine.
func SweepExpired(db *sql.DB, nowUnix int64) error {
	cutoff := nowUnix - 24*3600
	if _, err := db.Exec(`DELETE FROM _mar_auth_codes WHERE expires_at < ?`, cutoff); err != nil {
		return fmt.Errorf("auth.SweepExpired (codes): %w", err)
	}
	if _, err := db.Exec(`DELETE FROM _mar_auth_sessions WHERE expires_at < ?`, nowUnix); err != nil {
		return fmt.Errorf("auth.SweepExpired (sessions): %w", err)
	}
	if _, err := db.Exec(`DELETE FROM _mar_code_sends WHERE sent_at <= ?`, cutoff); err != nil {
		return fmt.Errorf("auth.SweepExpired (code sends): %w", err)
	}
	return nil
}
