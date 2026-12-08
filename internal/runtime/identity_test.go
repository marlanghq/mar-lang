package runtime

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The sign-in identity has one rule, written twice: FoldEmail for the address
// typed at sign-in, and identityKeySQL for the unique index and the lookup.
// Where the two disagree, one row can reach another row's sign-in while the
// index keeps them apart. These pin them together, through the database.

// trickyAddresses is every kind of value the two folds could treat
// differently: case outside ASCII, letters whose Unicode lowercase is ASCII
// (the Kelvin sign), letters whose case mapping changes length, whitespace
// other than the space, invalid UTF-8, and the bytes next to A..Z and a..z.
var trickyAddresses = []string{
	"kim@x.com", "KIM@X.COM", "Kim@x.com", "\u212Aim@x.com", "\u212AIM@X.COM",
	" kim@x.com", "kim@x.com  ", "\tkim@x.com", "kim@x.com\n", "kim@x.com\r",
	"\vkim@x.com", "kim@x.com\f", " \t\r\nKIM@x.com\n", "kim@x.com\x1c", "\x1fkim@x.com",
	"\u00a0kim@x.com", "kim@x.com\u3000", "\u0085kim@x.com", "\u2003kim@x.com",
	"\uff2b\uff29\uff2d@x.com", "\uff4b\uff49\uff4d@x.com",
	"ÉLODIE@x.fr", "Élodie@x.fr", "élodie@x.fr", "elodie@x.fr",
	"\u0130stanbul@x.tr", "istanbul@x.tr", "\u0131stanbul@x.tr", "ISTANBUL@x.tr",
	"stra\u00dfe@x.de", "STRASSE@x.de", "strasse@x.de", "\u1e9e@x.de",
	"\ufb00@x.com", "FF@x.com", "ff@x.com",
	"\u03a3@x.gr", "\u03c3@x.gr", "\u03c2@x.gr",
	"\xffKIM@x.com", "\xffkim@x.com", "\xc3(@x.com",
	"@", "[", "`", "{", "@[`{", "A", "a", "Z", "z",
	"", " ", "   ", "a b@x.com", "A B@x.com",
}

// FoldEmail must say two addresses are one exactly when the database does,
// for every pair of values: the unique index refuses a second row exactly when
// FoldEmail folds the two addresses together, and the sign-in lookup finds a
// stored row exactly when FoldEmail folds the typed address to the same one.
func TestFoldEmailIsTheRuleTheIndexApplies(t *testing.T) {
	cfg := signInUsers(t)
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) error {
		_, err := db.Exec(query, args...)
		return err
	}
	check := func(stored string, pairwise bool) {
		t.Helper()
		if err := exec(`INSERT INTO users (id, email) VALUES (1, ?)`, stored); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := exec(`DELETE FROM users`); err != nil {
				t.Fatal(err)
			}
		}()
		for _, b := range trickyAddresses {
			goSays := FoldEmail(stored) == FoldEmail(b)
			if pairwise {
				err := exec(`INSERT INTO users (id, email) VALUES (2, ?)`, b)
				if err != nil && !strings.Contains(err.Error(), "UNIQUE") {
					t.Fatal(err)
				}
				if indexSays := err != nil; indexSays != goSays {
					t.Errorf("stored %+q, then %+q: FoldEmail says same=%v, the index refused=%v", stored, b, goSays, indexSays)
				}
				if err := exec(`DELETE FROM users WHERE id = 2`); err != nil {
					t.Fatal(err)
				}
			}
			id, err := LookupUserID(cfg, b)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			if lookupSays := err == nil && id == 1; lookupSays != goSays {
				t.Errorf("stored %+q, typed %+q: FoldEmail says same=%v, sign-in found it=%v", stored, b, goSays, lookupSays)
			}
		}
	}
	for _, a := range trickyAddresses {
		check(a, true)
		// Only a stored value can hold a NUL (a typed address cannot, see
		// identityKeySQL), and the lookup has to agree on it all the same.
		check(a+"\x00", false)
		check("\x00"+a, false)
	}
}

func TestFoldEmailFoldsOnlyASCIIWhitespaceAndAToZ(t *testing.T) {
	for in, want := range map[string]string{
		" Dana@Corp.COM  ":     "dana@corp.com",
		"\u212Aim@x.com":       "\u212Aim@x.com",
		"ÉLODIE@x.fr":          "Élodie@x.fr",
		"\tkim@x.com":          "kim@x.com",
		"\r\n\v\fKim@x.com \n": "kim@x.com",
		"\u00a0kim@x.com":      "\u00a0kim@x.com",
		"k im@x.com":           "k im@x.com",
		"kim@x.com":            "kim@x.com",
		"  ":                   "",
	} {
		if got := FoldEmail(in); got != want {
			t.Errorf("FoldEmail(%+q) = %+q, want %+q", in, got, want)
		}
	}
}

// The capture: an older member changes their own address, through an
// ordinary profile service, to a case variant of a newer member's. With the
// index the write fails as an identical address does, and the newer member
// keeps signing in to their own row. The Kelvin sign is a variant only Go's
// Unicode fold calls the same: the write is a different address, accepted, and
// it reaches nobody else's sign-in.
func TestAnOlderAccountCannotTakeANewerAccountsSignIn(t *testing.T) {
	cfg := signInUsers(t, "eve@x.com", "victim@x.com", "kim@x.com")
	update := func(id int64, email string) error {
		t.Helper()
		eff, err := repoUpdate([]Value{cfg.Entity, VInt{V: id}, VRecord{
			Fields: map[string]Value{"email": VString{V: email}},
			Order:  []string{"email"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = eff.(VEffect).Run()
		return err
	}

	exact := update(1, "victim@x.com")
	if exact == nil || !strings.Contains(exact.Error(), "UNIQUE constraint failed") {
		t.Fatalf("the identical address must be refused, got %v", exact)
	}
	for _, variant := range []string{"Victim@x.com", "VICTIM@X.COM", " victim@x.com"} {
		err := update(1, variant)
		if err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed") {
			t.Errorf("%q: want the same refusal as the identical address, got %v", variant, err)
		}
	}
	if err := update(1, "\u212Aim@x.com"); err != nil {
		t.Fatalf("the Kelvin sign makes a different address: %v", err)
	}

	for typed, want := range map[string]int64{"victim@x.com": 2, "Victim@X.com": 2, "kim@x.com": 3} {
		if id, err := LookupUserID(cfg, typed); err != nil || id != want {
			t.Errorf("%q signed in to row %d (%v), want its own row %d", typed, id, err, want)
		}
	}
}

func identityIndexOn(t *testing.T, db *sql.DB, name string) (table, sqlText string, found bool) {
	t.Helper()
	err := db.QueryRow(`SELECT tbl_name, sql FROM sqlite_master WHERE type = 'index' AND name = ?`, name).
		Scan(&table, &sqlText)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return table, sqlText, true
}

// A database whose rows already share an address cannot get the index. The
// boot stops, names the rows, and says what to run; which row keeps the
// address is the operator's call.
func TestRowsThatAlreadyShareAnAddressStopTheBoot(t *testing.T) {
	db := openTempDB(t)
	ent := VEntity{Table: "users", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
		{Name: "email", SQLType: "TEXT", NotNull: true},
	}}
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (email) VALUES
		('Bob@x.com'), ('ann@y.org'), ('bob@x.com'), (' BOB@X.COM'), ('Ann@y.org'), ('zed@z.com')`); err != nil {
		t.Fatal(err)
	}
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(VAuth{Entity: ent, Identify: projects("email")}); err != nil {
		t.Fatal(err)
	}

	_, err := NewMigrator(db, []VEntity{ent}).Run()
	var blocked *BlockedMigrationError
	if !errors.As(err, &blocked) {
		t.Fatalf("want a blocked migration, got %v", err)
	}
	want := "    id 2: \"ann@y.org\"\n" +
		"    id 5: \"Ann@y.org\"\n" +
		"\n" +
		"    id 1: \"Bob@x.com\"\n" +
		"    id 3: \"bob@x.com\"\n" +
		"    id 4: \" BOB@X.COM\"\n"
	if !strings.Contains(blocked.Hint, want) {
		t.Errorf("the hint must list the rows grouped by address:\n%s", blocked.Hint)
	}
	for _, s := range []string{"zed", `UPDATE "users" SET "email" = '<address>' WHERE "id" = <id>;`, `DELETE FROM "users" WHERE "id" = <id>;`} {
		if (s == "zed") == strings.Contains(blocked.Hint, s) {
			t.Errorf("hint and %q:\n%s", s, blocked.Hint)
		}
	}
	if !strings.Contains(blocked.Summary, "`users`") || !strings.Contains(blocked.Summary, "`email`") {
		t.Errorf("summary: %s", blocked.Summary)
	}
	if strings.Contains(err.Error(), "\u2014") {
		t.Error("no em-dashes in messages")
	}
	if _, _, found := identityIndexOn(t, db, "users_identity_email"); found {
		t.Fatal("a blocked boot creates nothing")
	}

	// Following the hint unblocks it.
	if _, err := db.Exec(`UPDATE users SET email = 'bob2@x.com' WHERE id = 3;
		DELETE FROM users WHERE id IN (4, 5)`); err != nil {
		t.Fatal(err)
	}
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatalf("after the fix: %v", err)
	}
	if _, _, found := identityIndexOn(t, db, "users_identity_email"); !found {
		t.Fatal("the index must exist after the fix")
	}
}

// A long list is cut, and the hint carries a query that lists every row
// sharing an address, and only those.
func TestALongListOfSharedAddressesIsCutWithAQueryForAllOfThem(t *testing.T) {
	db := openTempDB(t)
	ent := VEntity{Table: "users", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
		{Name: "email", SQLType: "TEXT", NotNull: true},
	}}
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 15; i++ {
		if _, err := db.Exec(`INSERT INTO users (email) VALUES (?), (?), (?)`,
			fmt.Sprintf("u%d@x.com", i), fmt.Sprintf("U%d@X.com", i), fmt.Sprintf("only%d@x.com", i)); err != nil {
			t.Fatal(err)
		}
	}
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(VAuth{Entity: ent, Identify: projects("email")}); err != nil {
		t.Fatal(err)
	}
	_, err := NewMigrator(db, []VEntity{ent}).Run()
	var blocked *BlockedMigrationError
	if !errors.As(err, &blocked) {
		t.Fatalf("want a blocked migration, got %v", err)
	}
	if got := strings.Count(blocked.Hint, "    id "); got != 20 {
		t.Errorf("want 20 rows listed, got %d:\n%s", got, blocked.Hint)
	}
	if !strings.Contains(blocked.Hint, "    and 10 more rows") {
		t.Errorf("the hint must say how many are left out:\n%s", blocked.Hint)
	}
	var query string
	for _, line := range strings.Split(blocked.Hint, "\n") {
		if strings.HasPrefix(line, "    SELECT ") {
			query = strings.TrimSpace(line)
		}
	}
	rows, err := db.Query(query)
	if err != nil {
		t.Fatalf("the query in the hint must run as written: %v\n%s", err, query)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id int
		var email string
		if err := rows.Scan(&id, &email); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(email, "only") {
			t.Errorf("row %d (%s) shares its address with no one", id, email)
		}
		n++
	}
	if n != 30 {
		t.Errorf("the query lists %d rows, want the 30 that share an address", n)
	}
}

// A table recreated because it is empty loses its indexes with it, and gets
// the identity index back in the same boot.
func TestTheIndexSurvivesTheRecreateOfAnEmptyTable(t *testing.T) {
	signInUsers(t)
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	cfg := CurrentAuth()
	nullable := cfg.Entity
	nullable.Fields = []EntityField{
		{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
		{Name: "email", SQLType: "TEXT"},
	}
	summary, err := NewMigrator(db, []VEntity{nullable}).Run()
	if err != nil {
		t.Fatal(err)
	}
	recreated := false
	for _, s := range summary.Applied {
		recreated = recreated || s.Kind == StepRecreateEmpty
	}
	if !recreated {
		t.Fatalf("the nullability change recreates the empty table, applied %v", summary.Applied)
	}
	if table, _, found := identityIndexOn(t, db, "users_identity_email"); !found || table != "users" {
		t.Fatalf("the identity index must be back on users, got %q (found %v)", table, found)
	}
}
