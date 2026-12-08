package runtime

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// How the migrator keeps the identity index, and that sign-in uses it.

// The lookup is answered by the identity index, not by reading every row:
// the single database connection is shared by every request, and a scan of a
// large users table on each sign-in stalls all of them.
func TestSignInLookupIsAnIndexSearch(t *testing.T) {
	cfg := signInUsers(t, "dana@corp.com")
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query("EXPLAIN QUERY PLAN "+lookupIdentitySQL("users", "id", "email"), "dana@corp.com")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if len(plan) != 1 || !strings.HasPrefix(plan[0], "SEARCH users USING INDEX users_identity_email") {
		t.Fatalf("want one SEARCH on users_identity_email, got %q", plan)
	}
	if id, err := LookupUserID(cfg, "Dana@Corp.com"); err != nil || id != 1 {
		t.Fatalf("got id %d (%v)", id, err)
	}
}

// Past the first boot the index is in place and a boot neither plans nor
// records anything for it.
func TestABootWithTheIndexInPlaceDoesNothing(t *testing.T) {
	signInUsers(t, "dana@corp.com")
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	cfg := CurrentAuth()
	plan, err := NewMigrator(db, []VEntity{cfg.Entity}).Plan()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range plan {
		if s.Kind == StepCreateIdentityIndex {
			t.Fatalf("the index is in place, got step %q", s.Description)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM _mar_schema_migrations WHERE migration_kind = 'create_identity_index_email'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("the index is recorded once, got %d rows", n)
	}
}

// The rebuild the migrator prints for a change SQLite cannot make in place
// renames the table to `users_old`, and the index goes with it. The name is
// then taken, so CREATE INDEX IF NOT EXISTS would leave the new table with no
// index at all. The next boot moves it.
func TestTheIndexFollowsTheTableAfterTheRebuildTheMigratorPrints(t *testing.T) {
	signInUsers(t, "dana@corp.com", "eve@x.com")
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE users RENAME TO users_old;
		CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL);
		INSERT INTO users (id, email) SELECT id, email FROM users_old;`); err != nil {
		t.Fatal(err)
	}
	if table, _, _ := identityIndexOn(t, db, "users_identity_email"); table != "users_old" {
		t.Fatalf("the rename took the index along: on %q", table)
	}
	ResetMigrationCache()
	cfg := CurrentAuth()
	if _, err := NewMigrator(db, []VEntity{cfg.Entity}).Run(); err != nil {
		t.Fatal(err)
	}
	table, sqlText, _ := identityIndexOn(t, db, "users_identity_email")
	if table != "users" || sqlText != identityIndexSQL("users", "email") {
		t.Fatalf("the index belongs on users, got %q: %s", table, sqlText)
	}
	if _, err := db.Exec(`INSERT INTO users (email) VALUES ('Eve@X.com')`); err == nil {
		t.Fatal("the new table must refuse a second eve")
	}
}

// An app that signs in by another column and drops the field of the old one
// gets the script for a leftover required column. That script has to drop the
// identity index on the old column first, or DROP COLUMN stops on it.
func TestTheFormerIdentityColumnCanBeDroppedAsPrinted(t *testing.T) {
	db := openTempDB(t)
	serial := EntityField{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true}
	login := EntityField{Name: "login", SQLType: "TEXT", NotNull: true}
	before := VEntity{Table: "users", Fields: []EntityField{
		serial, {Name: "email", SQLType: "TEXT", NotNull: true}, login,
	}}
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(VAuth{Entity: before, Identify: projects("email")}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewMigrator(db, []VEntity{before}).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (email, login) VALUES ('dana@corp.com', 'dana'), ('eve@x.com', 'eve')`); err != nil {
		t.Fatal(err)
	}

	after := VEntity{Table: "users", Fields: []EntityField{serial, login}}
	ResetAuth()
	if err := RegisterAuth(VAuth{Entity: after, Identify: projects("login")}); err != nil {
		t.Fatal(err)
	}
	_, err := NewMigrator(db, []VEntity{after}).Run()
	var be *BlockedMigrationError
	if !errors.As(err, &be) {
		t.Fatalf("the leftover email column blocks the boot, got %v", err)
	}
	script := indentedBlock(be.Hint)
	if !strings.Contains(script, `DROP INDEX "users_identity_email";`) {
		t.Errorf("the script has to drop the identity index on email:\n%s", script)
	}
	if _, err := db.Exec(script); err != nil {
		t.Fatalf("the script does not run as printed: %v\n\n%s", err, script)
	}
	if _, err := NewMigrator(db, []VEntity{after}).Run(); err != nil {
		t.Fatalf("still blocked after the script: %v", err)
	}
	assertRow(t, db, `SELECT group_concat(email) FROM users_email_kept`, "dana@corp.com,eve@x.com")
	if table, _, found := identityIndexOn(t, db, "users_identity_login"); !found || table != "users" {
		t.Fatalf("sign-in by login gets its own index, got %q (found %v)", table, found)
	}
}

// The SQL in the clash report runs as printed when the table and the columns
// are named like SQL keywords.
func TestTheClashReportRunsWithNamesThatAreKeywords(t *testing.T) {
	db := openTempDB(t)
	ent := VEntity{Table: "group", Fields: []EntityField{
		{Name: "order", SQLType: "INTEGER", NotNull: true, Serial: true},
		{Name: "from", SQLType: "TEXT", NotNull: true},
	}}
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 11; i++ {
		if _, err := db.Exec(`INSERT INTO "group" ("from") VALUES (?), (?)`,
			fmt.Sprintf("a%d@x.com", i), fmt.Sprintf("A%d@x.com", i)); err != nil {
			t.Fatal(err)
		}
	}
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(VAuth{Entity: ent, Identify: projects("from")}); err != nil {
		t.Fatal(err)
	}
	_, err := NewMigrator(db, []VEntity{ent}).Run()
	var blocked *BlockedMigrationError
	if !errors.As(err, &blocked) {
		t.Fatalf("want a blocked migration, got %v", err)
	}
	var statements []string
	for _, line := range strings.Split(indentedBlock(blocked.Hint), "\n") {
		if strings.HasSuffix(line, ";") {
			line = strings.ReplaceAll(line, "'<address>'", "'b0@x.com'")
			statements = append(statements, strings.ReplaceAll(line, "<order>", "2"))
		}
	}
	if len(statements) != 3 {
		t.Fatalf("want the SELECT, the UPDATE and the DELETE, got %q", statements)
	}
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Errorf("does not run as printed: %v\n%s", err, s)
		}
	}
}
