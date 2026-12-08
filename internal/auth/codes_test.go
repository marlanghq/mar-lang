package auth

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// openSharedDB opens a database file through several connections, so
// concurrent statements in a test meet in SQLite rather than queue in Go.
func openSharedDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codes.db")
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(wal)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = db.Close() })
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	return db
}

func charge(t *testing.T, db *sql.DB, door Door, email string, at time.Time) (*CodeCharge, bool, time.Duration) {
	t.Helper()
	c, ok, retry, err := ChargeCode(db, door, email, at)
	if err != nil {
		t.Fatal(err)
	}
	return c, ok, retry
}

// An address is sent at most CodesPerHour codes in any hour and
// CodesPerDay in any day, and a refusal says when the next place frees.
func TestChargeCodeCountsAnHourAndADay(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	start := time.Unix(1_000_000, 0)
	at := start
	for i := range CodesPerHour {
		if _, ok, _ := charge(t, db, UserDoor, "a@x.test", at); !ok {
			t.Fatalf("code %d of the first hour refused", i+1)
		}
	}
	_, ok, retry := charge(t, db, UserDoor, "a@x.test", start.Add(10*time.Minute))
	if ok {
		t.Fatal("a fourth code in the hour was allowed")
	}
	if want := 50 * time.Minute; retry != want {
		t.Errorf("retry after %v, want %v (until the first code leaves the hour)", retry, want)
	}

	// Three more each hour until the day holds CodesPerDay.
	sent := CodesPerHour
	for hour := 1; sent < CodesPerDay; hour++ {
		at = start.Add(time.Duration(hour) * time.Hour)
		for i := 0; i < CodesPerHour && sent < CodesPerDay; i++ {
			if _, ok, _ := charge(t, db, UserDoor, "a@x.test", at); !ok {
				t.Fatalf("code %d of the day refused", sent+1)
			}
			sent++
		}
	}
	later := at.Add(2 * time.Hour) // the last hour is empty again
	_, ok, retry = charge(t, db, UserDoor, "a@x.test", later)
	if ok {
		t.Fatalf("code %d in a day was allowed", CodesPerDay+1)
	}
	if want := start.Add(24 * time.Hour).Sub(later); retry != want {
		t.Errorf("retry after %v, want %v (until the day's first code leaves it)", retry, want)
	}
	if _, ok, _ := charge(t, db, UserDoor, "a@x.test", start.Add(24*time.Hour)); !ok {
		t.Error("a code once the day's first one has left the day was refused")
	}
}

// The budget lives in the database, so no number of other addresses
// makes it forget one, as a limit held in a table of bounded size does.
func TestChargeCodeOutlivesAFloodOfOtherAddresses(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_000_000, 0)
	for range CodesPerHour {
		if _, ok, _ := charge(t, db, AdminDoor, "victim@x.test", now); !ok {
			t.Fatal("the victim's own codes were refused")
		}
	}
	for i := range 10_001 {
		charge(t, db, AdminDoor, fmt.Sprintf("other%d@x.test", i), now)
	}
	if _, ok, _ := charge(t, db, AdminDoor, "victim@x.test", now); ok {
		t.Error("a flood of 10,001 other addresses gave the victim a fresh budget")
	}
}

// The two doors keep separate budgets, and a refund gives a place back.
func TestChargeCodeDoorsAndRefunds(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_000_000, 0)
	var last *CodeCharge
	for range CodesPerHour {
		c, ok, _ := charge(t, db, UserDoor, "both@x.test", now)
		if !ok {
			t.Fatal("refused within the budget")
		}
		last = c
	}
	if _, ok, _ := charge(t, db, AdminDoor, "both@x.test", now); !ok {
		t.Error("the user door's codes spent the admin door's budget")
	}
	if err := last.Refund(); err != nil {
		t.Fatal(err)
	}
	if err := last.Refund(); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := charge(t, db, UserDoor, "both@x.test", now); !ok {
		t.Error("a refunded place was not given back")
	}
	if _, ok, _ := charge(t, db, UserDoor, "both@x.test", now); ok {
		t.Error("a second refund of one charge gave back two places")
	}
}

// Requests at the same moment cannot share the last place.
func TestChargeCodeUnderConcurrency(t *testing.T) {
	db := openSharedDB(t)
	now := time.Unix(1_000_000, 0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for range 50 {
		wg.Go(func() {
			_, ok, _, err := ChargeCode(db, UserDoor, "a@x.test", now)
			if err != nil {
				t.Error(err)
				return
			}
			if ok {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if allowed != CodesPerHour {
		t.Errorf("%d of 50 concurrent requests got a code, want %d", allowed, CodesPerHour)
	}
}

const codesSecret = "secret"

func check(t *testing.T, db *sql.DB, email, guess string, at time.Time) CodeCheck {
	t.Helper()
	c, err := CheckCode(db, UserCodes, codesSecret, email, guess, "", at)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Guesses sent at once are taken one by one before any is compared: one
// code is compared against MaxCodeAttempts of them, however many arrive.
func TestCheckCodeTakesEachGuessBeforeComparing(t *testing.T) {
	db := openSharedDB(t)
	now := time.Unix(1_000_000, 0)
	if err := StoreCode(db, UserCodes, codesSecret, "a@x.test", "123456", "", now, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[CodeCheck]int{}
	for i := range 50 {
		wg.Go(func() {
			c, err := CheckCode(db, UserCodes, codesSecret, "a@x.test", fmt.Sprintf("9%05d", i), "", now)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			got[c]++
			mu.Unlock()
		})
	}
	wg.Wait()
	var attempts int
	if err := db.QueryRow(`SELECT attempts FROM _mar_auth_codes`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != MaxCodeAttempts {
		t.Errorf("50 concurrent guesses were compared %d times, want %d", attempts, MaxCodeAttempts)
	}
	if got[CodeSpent] != 1 || got[CodeRight] != 0 {
		t.Errorf("outcomes %v: want one CodeSpent and the rest CodeWrong", got)
	}
	if c := check(t, db, "a@x.test", "123456", now); c != CodeWrong {
		t.Errorf("the right code after its last guess: %v, want CodeWrong", c)
	}
}

// A right guess uses the code up: of two at once, one signs in.
func TestCheckCodeRightGuessSignsInOnce(t *testing.T) {
	db := openSharedDB(t)
	now := time.Unix(1_000_000, 0)
	if err := StoreCode(db, UserCodes, codesSecret, "a@x.test", "123456", "", now, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	right := 0
	for range 10 {
		wg.Go(func() {
			c, err := CheckCode(db, UserCodes, codesSecret, "a@x.test", "123456", "", now)
			if err != nil {
				t.Error(err)
				return
			}
			if c == CodeRight {
				mu.Lock()
				right++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if right != 1 {
		t.Errorf("one code signed in %d times", right)
	}
}

// Once the newest code has no guess left, guesses go to the next newest
// live one; an expired code takes none.
func TestCheckCodeOrder(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_000_000, 0)
	ttl := 10 * time.Minute
	for _, code := range []string{"111111", "222222"} {
		if err := StoreCode(db, UserCodes, codesSecret, "a@x.test", code, "", now, ttl); err != nil {
			t.Fatal(err)
		}
	}
	if c := check(t, db, "a@x.test", "111111", now); c != CodeWrong {
		t.Fatalf("the older code while the newer has guesses left: %v, want CodeWrong", c)
	}
	for range MaxCodeAttempts - 1 {
		check(t, db, "a@x.test", "000000", now)
	}
	if c := check(t, db, "a@x.test", "111111", now); c != CodeRight {
		t.Errorf("the older code once the newer is spent: %v, want CodeRight", c)
	}
	if err := StoreCode(db, UserCodes, codesSecret, "b@x.test", "333333", "", now, ttl); err != nil {
		t.Fatal(err)
	}
	if c := check(t, db, "b@x.test", "333333", now.Add(ttl+time.Second)); c != CodeWrong {
		t.Errorf("an expired code: %v, want CodeWrong", c)
	}
}

// Storing a code drops the address's codes that expired more than a day
// ago, and no one else's.
func TestStoreCodeDropsTheAddressesOldCodes(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	then := time.Unix(1_000_000, 0)
	ttl := 10 * time.Minute
	for _, email := range []string{"a@x.test", "b@x.test"} {
		if err := StoreCode(db, UserCodes, codesSecret, email, "111111", "", then, ttl); err != nil {
			t.Fatal(err)
		}
	}
	if err := StoreCode(db, UserCodes, codesSecret, "a@x.test", "222222", "", then.Add(25*time.Hour), ttl); err != nil {
		t.Fatal(err)
	}
	rows := func(email string) int {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM _mar_auth_codes WHERE email = ?`, email).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := rows("a@x.test"); n != 1 {
		t.Errorf("a@ keeps %d codes, want 1", n)
	}
	if n := rows("b@x.test"); n != 1 {
		t.Errorf("b@ keeps %d codes, want 1", n)
	}
}

// The sweep drops code sends older than a day.
func TestSweepDropsOldCodeSends(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_000_000, 0)
	charge(t, db, UserDoor, "old@x.test", now.Add(-25*time.Hour))
	charge(t, db, UserDoor, "new@x.test", now.Add(-time.Hour))
	if err := SweepExpired(db, now.Unix()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM _mar_code_sends`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("%d code sends left, want 1", n)
	}
}

// A code answers only to the key it was asked for with. Anyone else's
// guesses, with another key or none, do not reach it, so they cannot spend
// it: its owner still has every guess. A code asked for without a key is
// reached only by guesses without one.
func TestAGuessReachesOnlyTheCodesItsClientAskedFor(t *testing.T) {
	db := openSharedDB(t)
	now := time.Unix(1_000_000, 0)
	if err := StoreCode(db, UserCodes, codesSecret, "a@x.test", "123456", "owner-key", now, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	for i := range 3 * MaxCodeAttempts {
		for _, client := range []string{"", "other-key"} {
			c, err := CheckCode(db, UserCodes, codesSecret, "a@x.test", fmt.Sprintf("9%05d", i), client, now)
			if err != nil {
				t.Fatal(err)
			}
			if c != CodeWrong {
				t.Fatalf("a guess with key %q: %v, want CodeWrong", client, c)
			}
		}
	}
	var attempts int
	if err := db.QueryRow(`SELECT attempts FROM _mar_auth_codes`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Errorf("other clients' guesses took %d of the code's guesses", attempts)
	}
	for range MaxCodeAttempts - 1 {
		if c, _ := CheckCode(db, UserCodes, codesSecret, "a@x.test", "000000", "owner-key", now); c != CodeWrong {
			t.Fatalf("the owner's wrong guess: %v", c)
		}
	}
	if c, _ := CheckCode(db, UserCodes, codesSecret, "a@x.test", "123456", "owner-key", now); c != CodeRight {
		t.Errorf("the owner's right guess, on the last try: %v, want CodeRight", c)
	}

	if err := StoreCode(db, UserCodes, codesSecret, "b@x.test", "654321", "", now, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if c, _ := CheckCode(db, UserCodes, codesSecret, "b@x.test", "654321", "some-key", now); c != CodeWrong {
		t.Errorf("a keyed guess at a code asked for without a key: %v, want CodeWrong", c)
	}
	if c, _ := CheckCode(db, UserCodes, codesSecret, "b@x.test", "654321", "", now); c != CodeRight {
		t.Errorf("a guess without a key at a code asked for without one: %v, want CodeRight", c)
	}
}

// A code table made without the client column gets it; the codes already
// there are codes asked for without a key.
func TestMigrateGivesACodeTableItsClientColumn(t *testing.T) {
	db := openTestDB(t)
	mustExec(t, db, `CREATE TABLE _mar_auth_codes (
            id          INTEGER PRIMARY KEY AUTOINCREMENT,
            email       TEXT    NOT NULL,
            code_hash   TEXT    NOT NULL,
            attempts    INTEGER NOT NULL DEFAULT 0,
            expires_at  INTEGER NOT NULL,
            created_at  INTEGER NOT NULL,
            locked_at   INTEGER
        )`)
	now := time.Now()
	mustExec(t, db,
		`INSERT INTO _mar_auth_codes(email, code_hash, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		"a@x.test", Hash(codesSecret, "123456"), now.Add(time.Minute).Unix(), now.Unix())
	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if c, _ := CheckCode(db, UserCodes, codesSecret, "a@x.test", "123456", "", now); c != CodeRight {
		t.Errorf("a code stored before the column, guessed without a key: %v, want CodeRight", c)
	}
}
