package runtime

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// Sign-in folds the address it is given, and the app stores addresses as they
// were written (an invite, an admin form). The lookup folds the stored side by
// the same rule, or an invited `Dana@Corp.com` signs in as a new account.

// signInUsers is the Auth config of a program over `users { id, email }`,
// registered the way `Auth.config` registers it, in a fresh database that has
// been through the migrator and holds the given addresses, in order, so the
// first one is id 1.
func signInUsers(t *testing.T, stored ...string) VAuth {
	t.Helper()
	openTempDB(t)
	cfg := VAuth{
		Entity: VEntity{Table: "users", Fields: []EntityField{
			{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
			{Name: "email", SQLType: "TEXT", NotNull: true},
		}},
		Identify: projects("email"),
	}
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := LookupUserID(cfg, "nobody@example.com"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("an empty table has no such user, got %v", err)
	}
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range stored {
		if _, err := db.Exec(`INSERT INTO users (email) VALUES (?)`, e); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func TestAnAddressStoredWithCapitalsIsFoundByItsFoldedForm(t *testing.T) {
	cfg := signInUsers(t, "Dana@Corp.com")
	for _, typed := range []string{"dana@corp.com", "Dana@Corp.com", " DANA@CORP.COM "} {
		id, err := LookupUserID(cfg, typed)
		if err != nil || id != 1 {
			t.Errorf("%q: got id %d (%v), want the stored row 1", typed, id, err)
		}
	}
	if _, err := LookupUserID(cfg, "dana@corp.org"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("a different address must not match, got %v", err)
	}
}

// Spaces around a stored address are ignored too: an invite form that kept a
// trailing space still reaches its row.
func TestSpacesAroundAStoredAddressAreIgnored(t *testing.T) {
	cfg := signInUsers(t, "  dana@corp.com ")
	if id, err := LookupUserID(cfg, "dana@corp.com"); err != nil || id != 1 {
		t.Fatalf("got id %d (%v), want the stored row 1", id, err)
	}
}

// Only A to Z are folded, on both sides, because that is all SQLite folds in
// the index. A wider fold on one side is how one row reaches another's
// sign-in: see TestFoldEmailIsTheRuleTheIndexApplies.
func TestOnlyTheLettersAToZAreFolded(t *testing.T) {
	cfg := signInUsers(t, "ÉLODIE@Exemple.fr", "kim@x.com")
	if id, err := LookupUserID(cfg, "Élodie@exemple.fr"); err != nil || id != 1 {
		t.Fatalf("the ASCII letters fold: got id %d (%v), want 1", id, err)
	}
	if _, err := LookupUserID(cfg, "élodie@exemple.fr"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("É and é are different letters to the index, got %v", err)
	}
	if _, err := LookupUserID(cfg, "\u212Aim@x.com"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the Kelvin sign is not the letter k, got %v", err)
	}
}

// A second row whose address folds to one the table already holds is refused
// by the database, whoever writes it, exactly as an identical address is.
func TestASecondRowWithTheSameFoldedAddressIsRefused(t *testing.T) {
	signInUsers(t, "dana@corp.com")
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	for _, again := range []string{"dana@corp.com", "Dana@Corp.com", " DANA@CORP.COM"} {
		_, err := db.Exec(`INSERT INTO users (email) VALUES (?)`, again)
		if err == nil || !strings.Contains(err.Error(), "UNIQUE") {
			t.Errorf("%q: want a UNIQUE failure, got %v", again, err)
		}
	}
}

// A table without the index (written before it, or by hand) can hold two rows
// for one address. Sign-in then refuses: neither row is more entitled to the
// address, and picking one hands it to whoever wrote the other.
func TestTwoRowsHoldingOneAddressAreRefusedNotChosenBetween(t *testing.T) {
	openTempDB(t)
	cfg := VAuth{
		Entity: VEntity{Table: "users", Fields: []EntityField{
			{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
			{Name: "email", SQLType: "TEXT", NotNull: true},
		}},
		Identify: projects("email"),
		Signup: VFn{Arity: 1, Native: func(args []Value) (Value, error) {
			return VRecord{Fields: map[string]Value{"email": args[0]}, Order: []string{"email"}}, nil
		}},
	}
	// Not registered: the migrator keeps no identity index for an app
	// without auth, which is the table this test needs.
	ResetAuth()
	t.Cleanup(ResetAuth)
	if _, err := LookupUserID(cfg, "nobody@example.com"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("an empty table has no such user, got %v", err)
	}
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (email) VALUES ('Dana@Corp.com'), ('dana@corp.com')`); err != nil {
		t.Fatal(err)
	}
	refused := func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "more than one row holds this sign-in address")
	}
	for i := 0; i < 2; i++ {
		if id, err := LookupUserID(cfg, "dana@corp.com"); !refused(err) {
			t.Fatalf("got id %d (%v), want a refusal", id, err)
		}
	}
	if _, err := EnsureUser(cfg, "dana@corp.com"); !refused(err) {
		t.Fatalf("EnsureUser must pass the refusal on, got %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("a refused lookup is not a signup: %d rows", n)
	}
}
