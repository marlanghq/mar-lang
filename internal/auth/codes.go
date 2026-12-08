package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Sign-in by an emailed code has two doors: the app's own (/_auth/*) and the
// admin panel's (/_mar/admin/auth/*). Each door keeps its codes in its own
// table. What an address may be sent, when a code starts to count, and how a
// guess is taken are the same at both doors, and are written once, here.
//
// Two numbers bound how many guesses anyone gets at the codes of one address:
// how many codes the address may be sent (CodesPerHour, CodesPerDay) and how
// many guesses one code takes (MaxCodeAttempts). Both are kept in the
// database. A limit held in memory cannot bound them: memory forgets (a
// restart, a full table dropping its least recently used key), and a client
// with many networks is many clients to a limit counted per network.

// A code answers only to the client that asked for it. A client keeps a key
// of its own, a random string, and sends it when it asks for a code and with
// every guess; the code keeps the key's hash, and a guess counts only against
// the codes asked for with the same key. Otherwise anyone who knows an
// address could spend each code it is sent with wrong guesses, and keep its
// owner from signing in for as long as they kept at it. A client that sends
// no key asks for codes that no keyed guess reaches, and guesses only at
// those: an app built before clients had keys signs in as it did.

// Door is one of the two sign-in doors. An address that signs in at both has
// a separate budget at each.
type Door string

const (
	UserDoor  Door = "user"
	AdminDoor Door = "admin"
)

const (
	// CodesPerHour and CodesPerDay are how many codes one address may be
	// sent at one door in any span of an hour, and of a day.
	CodesPerHour = 3
	CodesPerDay  = 10
	// MaxCodeAttempts is how many guesses one code takes.
	MaxCodeAttempts = 5
)

const (
	hourSeconds = int64(time.Hour / time.Second)
	daySeconds  = 24 * hourSeconds
)

// MigrateCodeSends creates _mar_code_sends: one row for each code an address
// was sent, or is being sent, at a door, at sent_at (unix seconds). Both
// doors call it; it is idempotent.
func MigrateCodeSends(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS _mar_code_sends (
            id       INTEGER PRIMARY KEY,
            door     TEXT    NOT NULL,
            email    TEXT    NOT NULL,
            sent_at  INTEGER NOT NULL
        )`,
		`CREATE INDEX IF NOT EXISTS _mar_code_sends_key_idx
            ON _mar_code_sends(door, email, sent_at)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return fmt.Errorf("auth.MigrateCodeSends: %w", err)
		}
	}
	return nil
}

// CodeCharge is the place one code took in its address's budget.
type CodeCharge struct {
	db *sql.DB
	id int64
}

// ChargeCode takes a place in email's budget at door for a code about to be
// sent, or refuses when the address was already sent CodesPerHour codes in
// the last hour or CodesPerDay in the last day. Checking and taking are one
// statement, so concurrent requests cannot both take the last place. On a
// refusal, retryAfter is how long until a place frees up.
func ChargeCode(db *sql.DB, door Door, email string, now time.Time) (charge *CodeCharge, ok bool, retryAfter time.Duration, err error) {
	at := now.Unix()
	// Sends older than a day count for nothing any more: drop this
	// address's, so the rows an address keeps stay within its daily budget.
	if _, err := db.Exec(
		`DELETE FROM _mar_code_sends WHERE door = ? AND email = ? AND sent_at <= ?`,
		door, email, at-daySeconds,
	); err != nil {
		return nil, false, 0, fmt.Errorf("auth.ChargeCode: %w", err)
	}
	res, err := db.Exec(`
		INSERT INTO _mar_code_sends (door, email, sent_at)
		SELECT ?, ?, ?
		WHERE (SELECT COUNT(*) FROM _mar_code_sends
		       WHERE door = ? AND email = ? AND sent_at > ?) < ?
		  AND (SELECT COUNT(*) FROM _mar_code_sends
		       WHERE door = ? AND email = ? AND sent_at > ?) < ?`,
		door, email, at,
		door, email, at-hourSeconds, CodesPerHour,
		door, email, at-daySeconds, CodesPerDay,
	)
	if err != nil {
		return nil, false, 0, fmt.Errorf("auth.ChargeCode: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		id, err := res.LastInsertId()
		if err != nil {
			return nil, false, 0, fmt.Errorf("auth.ChargeCode: %w", err)
		}
		return &CodeCharge{db: db, id: id}, true, 0, nil
	}
	retryAfter, err = codeRetryAfter(db, door, email, at)
	if err != nil {
		return nil, false, 0, fmt.Errorf("auth.ChargeCode: %w", err)
	}
	return nil, false, retryAfter, nil
}

// codeRetryAfter is how long until email has a place at door again: until
// every full window has had its oldest counted send leave it.
func codeRetryAfter(db *sql.DB, door Door, email string, at int64) (time.Duration, error) {
	wait := int64(1)
	for _, w := range []struct{ span, max int64 }{
		{hourSeconds, CodesPerHour},
		{daySeconds, CodesPerDay},
	} {
		// The max-th newest send in the window: once it has left, the
		// window holds max-1 and has a place.
		var sentAt int64
		err := db.QueryRow(`
			SELECT sent_at FROM _mar_code_sends
			WHERE door = ? AND email = ? AND sent_at > ?
			ORDER BY sent_at DESC LIMIT 1 OFFSET ?`,
			door, email, at-w.span, w.max-1,
		).Scan(&sentAt)
		if errors.Is(err, sql.ErrNoRows) {
			continue // this window has a place
		}
		if err != nil {
			return 0, err
		}
		if d := sentAt + w.span - at; d > wait {
			wait = d
		}
	}
	return time.Duration(wait) * time.Second, nil
}

// Refund gives the place back, for a code that was not sent after all. Safe
// on a nil charge; a second call does nothing.
func (c *CodeCharge) Refund() error {
	if c == nil || c.db == nil {
		return nil
	}
	db := c.db
	c.db = nil
	if _, err := db.Exec(`DELETE FROM _mar_code_sends WHERE id = ?`, c.id); err != nil {
		return fmt.Errorf("auth.CodeCharge.Refund: %w", err)
	}
	return nil
}

// CodeTable says where a door keeps its codes. The two doors' tables name
// their columns differently and keep time in different units, so the queries
// below are written once against this description. The names are spliced
// into SQL: each must be a constant of the program, never input.
type CodeTable struct {
	Table, ID, Email, Hash, Attempts, Expires, Created string
	// Client holds the hash of the key of the client that asked for the
	// code, or NULL when it sent none.
	Client string
	// Unit is the unit of Expires and Created: time.Second or
	// time.Millisecond.
	Unit time.Duration
}

// UserCodes is where the app's sign-in door keeps its codes (see Migrate).
var UserCodes = CodeTable{
	Table:    "_mar_auth_codes",
	ID:       "id",
	Email:    "email",
	Hash:     "code_hash",
	Attempts: "attempts",
	Expires:  "expires_at",
	Created:  "created_at",
	Client:   "client_hash",
	Unit:     time.Second,
}

// MigrateCodeClients gives a door's code table made without it the column
// that holds the asking client's key (CodeTable.Client). The codes already
// there keep NULL: they were asked for without a key, and are guessed at as
// such until they expire.
func MigrateCodeClients(db *sql.DB, t CodeTable) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("auth.MigrateCodeClients: %w", err)
	}
	defer tx.Rollback()
	if _, err := addMissingColumns(tx, t.Table, t.Client); err != nil {
		return fmt.Errorf("auth.MigrateCodeClients: %w", err)
	}
	return tx.Commit()
}

// addMissingColumns adds to table, as nullable TEXT, the columns of cols it
// lacks, and reports whether it added any. The names are spliced into SQL:
// each must be a constant of the program, never input.
func addMissingColumns(tx *sql.Tx, table string, cols ...string) (bool, error) {
	rows, err := tx.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, err
	}
	has := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return false, err
		}
		has[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	added := false
	for _, col := range cols {
		if has[col] {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + col + ` TEXT`); err != nil {
			return false, err
		}
		added = true
	}
	return added, nil
}

// clientHash is what a code keeps of the asking client's key: its hash, or
// NULL for no key.
func clientHash(secret, client string) any {
	if client == "" {
		return nil
	}
	return Hash(secret, client)
}

// stamp is at in the table's unit of time.
func (t CodeTable) stamp(at time.Time) int64 {
	if t.Unit == time.Millisecond {
		return at.UnixMilli()
	}
	return at.Unix()
}

// StoreCode keeps code, which has just been mailed to email, valid for ttl
// from now, for the client whose key is client ("" for a client that sent
// none). It is called only once the mail has gone out, so no code exists
// that nobody was sent: none can be guessed while its mail is on the way, or
// after the mail failed. The address's codes that expired more than a day
// ago are dropped on the way.
func StoreCode(db *sql.DB, t CodeTable, secret, email, code, client string, now time.Time, ttl time.Duration) error {
	if _, err := db.Exec(
		`DELETE FROM `+t.Table+` WHERE `+t.Email+` = ? AND `+t.Expires+` < ?`,
		email, t.stamp(now.Add(-24*time.Hour)),
	); err != nil {
		return fmt.Errorf("auth.StoreCode: %w", err)
	}
	if _, err := db.Exec(
		`INSERT INTO `+t.Table+` (`+t.Email+`, `+t.Hash+`, `+t.Attempts+`, `+t.Expires+`, `+t.Created+`, `+t.Client+`)
		 VALUES (?, ?, 0, ?, ?, ?)`,
		email, Hash(secret, code), t.stamp(now.Add(ttl)), t.stamp(now), clientHash(secret, client),
	); err != nil {
		return fmt.Errorf("auth.StoreCode: %w", err)
	}
	return nil
}

// CodeCheck is what one guess at an address's code came to.
type CodeCheck int

const (
	// CodeWrong: the guess did not match, or the address has no live code
	// with a guess left.
	CodeWrong CodeCheck = iota
	// CodeSpent: the guess did not match, and it was the code's last.
	CodeSpent
	// CodeRight: the guess matched, and the code is used up.
	CodeRight
)

// CheckCode takes one guess from the newest live code of email that has a
// guess left and was asked for with the guessing client's key (client, "" for
// none), and only then compares. The guess is taken in the statement that
// picks the code, so however many guesses arrive at once, no code is compared
// against more than MaxCodeAttempts of them. Once a code has no guess left,
// the next one goes to the next newest such code: every code the address was
// sent is worth MaxCodeAttempts guesses, and ChargeCode bounds how many codes
// that is. A guess with another key, or none, does not reach the code at
// all. A right guess uses the code up; of two right guesses at once, only one
// signs in.
func CheckCode(db *sql.DB, t CodeTable, secret, email, guess, client string, now time.Time) (CodeCheck, error) {
	var (
		id       int64
		stored   string
		attempts int
	)
	err := db.QueryRow(`
		UPDATE `+t.Table+` SET `+t.Attempts+` = `+t.Attempts+` + 1
		WHERE `+t.ID+` = (
			SELECT `+t.ID+` FROM `+t.Table+`
			WHERE `+t.Email+` = ? AND `+t.Client+` IS ? AND `+t.Expires+` >= ? AND `+t.Attempts+` < ?
			ORDER BY `+t.ID+` DESC LIMIT 1)
		RETURNING `+t.ID+`, `+t.Hash+`, `+t.Attempts,
		email, clientHash(secret, client), t.stamp(now), MaxCodeAttempts,
	).Scan(&id, &stored, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return CodeWrong, nil
	}
	if err != nil {
		return CodeWrong, fmt.Errorf("auth.CheckCode: %w", err)
	}
	if !Equal(Hash(secret, guess), stored) {
		if attempts >= MaxCodeAttempts {
			return CodeSpent, nil
		}
		return CodeWrong, nil
	}
	res, err := db.Exec(`DELETE FROM `+t.Table+` WHERE `+t.ID+` = ?`, id)
	if err != nil {
		return CodeWrong, fmt.Errorf("auth.CheckCode: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return CodeWrong, nil
	}
	return CodeRight, nil
}
