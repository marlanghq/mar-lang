package runtime

import (
	"database/sql"
	"errors"
	"testing"
)

// Sign-in folds the address it is given, and the app stores addresses as they
// were written (an invite, an admin form). The lookup folds the stored side by
// the same rule, or an invited `Dana@Corp.com` signs in as a new account.

// signInUsers is an auth config over `users { id, email }` in a fresh database
// holding the given addresses, in order, so the first one is id 1.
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

// The stored side is folded by FoldEmail itself, not by SQLite's lower(),
// which folds ASCII letters only.
func TestTheStoredSideIsFoldedByTheSameRuleAsTheTypedSide(t *testing.T) {
	cfg := signInUsers(t, "ÉLODIE@Exemple.fr")
	if id, err := LookupUserID(cfg, "élodie@exemple.fr"); err != nil || id != 1 {
		t.Fatalf("got id %d (%v), want the stored row 1", id, err)
	}
}

// Two stored addresses that fold to one (an app that wrote both) resolve to the
// oldest row, every time.
func TestTwoAddressesThatFoldTogetherResolveToTheOldestRow(t *testing.T) {
	cfg := signInUsers(t, "Dana@Corp.com", "dana@corp.com")
	for i := 0; i < 3; i++ {
		if id, err := LookupUserID(cfg, "dana@corp.com"); err != nil || id != 1 {
			t.Fatalf("got id %d (%v), want the oldest row 1", id, err)
		}
	}
}
