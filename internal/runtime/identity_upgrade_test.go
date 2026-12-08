package runtime

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// What the migrator does to a database whose indexes were written for another
// sign-in rule or another sign-in column: the identity index it keeps, and the
// indexes that index makes redundant, which it drops in steps of their own.

// An address an app saved with a tab or a line break around it, pasted into an
// invite form say, is the account the person typing it signs in to. Sign-in
// that missed it would run the signup hook and give that person a second,
// empty account next to the invited one.
func TestAnAddressSavedWithWhitespaceAroundItSignsIn(t *testing.T) {
	cfg := signInUsers(t, "dana@corp.com\n", "\tEve@X.com\r\n")
	for typed, want := range map[string]int64{"dana@corp.com": 1, "Dana@Corp.com": 1, "eve@x.com": 2} {
		if id, err := LookupUserID(cfg, typed); err != nil || id != want {
			t.Errorf("typed %q: got id %d (%v), want %d", typed, id, err, want)
		}
	}
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (email) VALUES ('dana@corp.com')`); err == nil {
		t.Error("a second dana@corp.com went in next to the one saved with a line break")
	}
}

// identityUsers is the Auth entity of these tests, with a second text column
// sign-in can move to.
func identityUsers(uniques ...[]string) VEntity {
	return VEntity{Table: "users", UniqueIndexes: uniques, Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
		{Name: "email", SQLType: "TEXT", NotNull: true},
		{Name: "login", SQLType: "TEXT"},
	}}
}

func signInBy(t *testing.T, ent VEntity, column string) {
	t.Helper()
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(VAuth{Entity: ent, Identify: projects(column)}); err != nil {
		t.Fatal(err)
	}
}

// An index written for a narrower trim, as an earlier Mar wrote it, is not the
// index sign-in needs: the boot drops it and creates it again, in one step
// that carries both statements. Rows that only the wider trim makes one
// address stop the boot, as any shared address does.
func TestAnIdentityIndexThatTrimsSpacesAloneIsRebuilt(t *testing.T) {
	const narrow = `CREATE UNIQUE INDEX "users_identity_email" ON "users" (trim("email") COLLATE NOCASE)`
	setup := func(t *testing.T, emails ...string) *sql.DB {
		db := openTempDB(t)
		const table = `CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL, login TEXT); `
		if _, err := db.Exec(table + narrow); err != nil {
			t.Fatal(err)
		}
		for _, e := range emails {
			if _, err := db.Exec(`INSERT INTO users (email) VALUES (?)`, e); err != nil {
				t.Fatal(err)
			}
		}
		signInBy(t, identityUsers(), "email")
		return db
	}

	t.Run("rebuilt", func(t *testing.T) {
		db := setup(t, "dana@corp.com", "eve@x.com")
		plan, err := NewMigrator(db, []VEntity{identityUsers()}).Plan()
		if err != nil {
			t.Fatal(err)
		}
		var step *MigrationStep
		for i := range plan {
			if plan[i].Kind == StepCreateIdentityIndex {
				step = &plan[i]
			}
		}
		want := []string{`DROP INDEX "users_identity_email"`, identityIndexSQL("users", "email")}
		if step == nil || strings.Join(step.SQLs, "; ") != strings.Join(want, "; ") {
			t.Fatalf("want one step with %q, got %+v", want, plan)
		}
		if _, err := NewMigrator(db, []VEntity{identityUsers()}).Run(); err != nil {
			t.Fatal(err)
		}
		if _, sqlText, _ := identityIndexOn(t, db, "users_identity_email"); sqlText != identityIndexSQL("users", "email") {
			t.Fatalf("the index is still %s", sqlText)
		}
	})

	t.Run("rows the wider trim makes one address", func(t *testing.T) {
		db := setup(t, "dana@corp.com", "dana@corp.com\n")
		_, err := NewMigrator(db, []VEntity{identityUsers()}).Run()
		var blocked *BlockedMigrationError
		if !errors.As(err, &blocked) || !strings.Contains(blocked.Hint, `"dana@corp.com\n"`) {
			t.Fatalf("want the two rows listed in a blocked migration, got %v", err)
		}
		if _, sqlText, _ := identityIndexOn(t, db, "users_identity_email"); sqlText != narrow {
			t.Fatalf("a blocked boot changed the index: %s", sqlText)
		}
	})
}

// appliedKinds runs the migrator and returns the audit key of each step it
// applied, in order.
func appliedKinds(t *testing.T, db *sql.DB, ent VEntity) []string {
	t.Helper()
	summary, err := NewMigrator(db, []VEntity{ent}).Run()
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, s := range summary.Applied {
		kinds = append(kinds, s.migrationKind())
	}
	return kinds
}

// The byte-wise unique index the migrator gave the Auth entity's identity
// column before the identity index existed is dropped once the identity index
// is in place: that index refuses every address the byte-wise one refuses. The
// drop is a step of its own, so the boot reports it and the audit table keeps
// it. An app that declares the same unique index keeps it.
func TestTheByteWiseIndexOnTheIdentityColumnIsDropped(t *testing.T) {
	const byteWise = `CREATE UNIQUE INDEX "users_uq_email" ON "users" ("email")`
	setup := func(t *testing.T) *sql.DB {
		db := openTempDB(t)
		if _, err := db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL, login TEXT); ` +
			byteWise + `; INSERT INTO users (email) VALUES ('dana@corp.com')`); err != nil {
			t.Fatal(err)
		}
		return db
	}

	t.Run("undeclared", func(t *testing.T) {
		db := setup(t)
		ent := identityUsers()
		signInBy(t, ent, "email")
		got := strings.Join(appliedKinds(t, db, ent), ",")
		if got != "create_identity_index_email,drop_index_users_uq_email" {
			t.Fatalf("applied %s, want the identity index and then the drop", got)
		}
		if _, _, found := identityIndexOn(t, db, "users_uq_email"); found {
			t.Fatal("users_uq_email is still there")
		}
		if _, err := db.Exec(`INSERT INTO users (email) VALUES ('Dana@corp.com')`); err == nil {
			t.Fatal("the identity index must still refuse a second dana")
		}
		if again := appliedKinds(t, db, ent); len(again) != 0 {
			t.Fatalf("a second boot applied %q", again)
		}
	})

	t.Run("declared by the app", func(t *testing.T) {
		db := setup(t)
		ent := identityUsers([]string{"email"})
		signInBy(t, ent, "email")
		if got := strings.Join(appliedKinds(t, db, ent), ","); strings.Contains(got, "drop_index") {
			t.Fatalf("applied %s: the app's own unique index was dropped", got)
		}
		if _, _, found := identityIndexOn(t, db, "users_uq_email"); !found {
			t.Fatal("the app declares users_uq_email; it has to stay")
		}
	})
}

// When sign-in moves to another column, or the program stops using Auth, the
// identity index on the column it left would keep refusing a case variant of
// an address in a column sign-in does not read. It is dropped, in a step the
// boot reports.
func TestAnIdentityIndexSignInNoLongerUsesIsDropped(t *testing.T) {
	t.Run("identify moves to another column", func(t *testing.T) {
		db := openTempDB(t)
		ent := identityUsers()
		signInBy(t, ent, "email")
		appliedKinds(t, db, ent)
		if _, err := db.Exec(`INSERT INTO users (email, login) VALUES ('dana@corp.com', 'dana')`); err != nil {
			t.Fatal(err)
		}
		signInBy(t, ent, "login")
		got := strings.Join(appliedKinds(t, db, ent), ",")
		if got != "create_identity_index_login,drop_index_users_identity_email" {
			t.Fatalf("applied %s, want the new index and then the drop", got)
		}
		if _, err := db.Exec(`INSERT INTO users (email, login) VALUES ('Dana@corp.com', 'dana2')`); err != nil {
			t.Fatalf("email is not the sign-in column any more, yet a case variant is refused: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO users (email, login) VALUES ('x@y.com', 'DANA')`); err == nil {
			t.Fatal("login is the sign-in column: a second dana must be refused")
		}
	})

	t.Run("the program stops using Auth", func(t *testing.T) {
		db := openTempDB(t)
		ent := identityUsers()
		signInBy(t, ent, "email")
		appliedKinds(t, db, ent)
		ResetAuth()
		if got := strings.Join(appliedKinds(t, db, ent), ","); got != "drop_index_users_identity_email" {
			t.Fatalf("applied %s", got)
		}
	})

	// A boot that stops because the new sign-in column holds one address
	// twice drops nothing: it only says it stopped, so the index on the old
	// column keeps refusing what it refused. That holds when sign-in moves to
	// another table too, whose entity the plan reaches after the old one.
	t.Run("a blocked boot drops nothing", func(t *testing.T) {
		accounts := VEntity{Table: "accounts", Fields: []EntityField{
			{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
			{Name: "login", SQLType: "TEXT", NotNull: true},
		}}
		for _, c := range []struct {
			name     string
			entities []VEntity
			moveTo   VEntity
			clash    string
		}{
			{"to another column", []VEntity{identityUsers()}, identityUsers(),
				`INSERT INTO users (email, login) VALUES ('b@x.com', 'dana'), ('c@x.com', 'DANA')`},
			{"to another table", []VEntity{identityUsers(), accounts}, accounts,
				`INSERT INTO accounts (login) VALUES ('dana'), ('DANA')`},
		} {
			t.Run(c.name, func(t *testing.T) {
				db := openTempDB(t)
				signInBy(t, identityUsers(), "email")
				if _, err := NewMigrator(db, c.entities).Run(); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`INSERT INTO users (email) VALUES ('a@x.com'); ` + c.clash); err != nil {
					t.Fatal(err)
				}
				signInBy(t, c.moveTo, "login")
				_, err := NewMigrator(db, c.entities).Run()
				var blocked *BlockedMigrationError
				if !errors.As(err, &blocked) {
					t.Fatalf("want the boot blocked on dana and DANA, got %v", err)
				}
				if _, _, found := identityIndexOn(t, db, "users_identity_email"); !found {
					t.Fatal("the blocked boot dropped users_identity_email")
				}
				var drops int
				if err := db.QueryRow(`SELECT count(*) FROM _mar_schema_migrations WHERE migration_kind LIKE 'drop_index_%'`).
					Scan(&drops); err != nil || drops != 0 {
					t.Fatalf("the audit table records %d drops (%v)", drops, err)
				}
				if _, err := db.Exec(`INSERT INTO users (email) VALUES ('A@x.com')`); err == nil {
					t.Fatal("A@x.com went in next to a@x.com while the boot is blocked")
				}
			})
		}
	})

	// An `identify` that does not read a field leaves the column a guess, and
	// the boot refuses the program anyway. Nothing is dropped on a guess.
	t.Run("the column is a guess", func(t *testing.T) {
		db := openTempDB(t)
		ent := identityUsers()
		signInBy(t, ent, "login")
		appliedKinds(t, db, ent)
		ResetAuth()
		notAFieldRead := VFn{Arity: 1, Native: func([]Value) (Value, error) { return VString{V: "?"}, nil }}
		if err := RegisterAuth(VAuth{Entity: ent, Identify: notAFieldRead}); err != nil {
			t.Fatal(err)
		}
		appliedKinds(t, db, ent)
		if _, _, found := identityIndexOn(t, db, "users_identity_login"); !found {
			t.Fatal("the index on login was dropped on a guessed column")
		}
	})

	// The note for a leftover column lists the indexes to drop before DROP
	// COLUMN. The stale identity index on it is already gone by then, so the
	// note does not name it, and it runs as written.
	t.Run("the note for the leftover column", func(t *testing.T) {
		db := openTempDB(t)
		ent := identityUsers()
		ent.Fields[2].NotNull = false
		signInBy(t, ent, "login")
		appliedKinds(t, db, ent)
		withoutLogin := VEntity{Table: "users", Fields: ent.Fields[:2]}
		signInBy(t, withoutLogin, "email")
		summary, err := NewMigrator(db, []VEntity{withoutLogin}).Run()
		if err != nil {
			t.Fatal(err)
		}
		if len(summary.Notes) != 1 {
			t.Fatalf("want one note, got %q", summary.Notes)
		}
		note := summary.Notes[0]
		if strings.Contains(note, "users_identity_login") {
			t.Fatalf("the note names an index the boot dropped: %s", note)
		}
		_, script, _ := strings.Cut(note, "drop with: ")
		if _, err := db.Exec(script); err != nil {
			t.Fatalf("the note does not run as written: %v\n%s", err, script)
		}
	})
}

// An index called by the identity index's name that sits on another table and
// is not an identity index belongs to that table. The boot stops instead of
// dropping it, and the statement its hint prints, run as written, is what
// lets the next boot through. Renaming the other table would not: SQLite
// keeps an index's name through a rename.
func TestAnotherTablesIndexIsNotTakenForTheIdentityIndex(t *testing.T) {
	db := openTempDB(t)
	if _, err := db.Exec(`CREATE TABLE t (x_identity_email TEXT);
		CREATE UNIQUE INDEX "t_uq_x_identity_email" ON "t" ("x_identity_email")`); err != nil {
		t.Fatal(err)
	}
	ent := VEntity{Table: "t_uq_x", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
		{Name: "email", SQLType: "TEXT", NotNull: true},
	}}
	signInBy(t, ent, "email")
	_, err := NewMigrator(db, []VEntity{ent}).Run()
	var blocked *BlockedMigrationError
	if !errors.As(err, &blocked) || !strings.Contains(blocked.Summary, "is taken by an index on `t`") {
		t.Fatalf("want a blocked migration naming table t, got %v", err)
	}
	if table, _, found := identityIndexOn(t, db, "t_uq_x_identity_email"); !found || table != "t" {
		t.Fatalf("the other table's index was dropped (found %v on %q)", found, table)
	}

	if _, err := db.Exec(`ALTER TABLE t RENAME TO t2`); err != nil {
		t.Fatal(err)
	}
	if table, _, found := identityIndexOn(t, db, "t_uq_x_identity_email"); !found || table != "t2" {
		t.Fatalf("want the index to keep its name on t2 after the rename, found %v on %q", found, table)
	}
	var sqlLines []string
	for _, line := range strings.Split(blocked.Hint, "\n") {
		if line = strings.TrimSpace(line); strings.HasSuffix(line, ";") {
			sqlLines = append(sqlLines, line)
		}
	}
	if len(sqlLines) != 1 || !strings.HasPrefix(sqlLines[0], "DROP INDEX ") {
		t.Fatalf("want one DROP INDEX statement in the hint, got %q in:\n%s", sqlLines, blocked.Hint)
	}
	if _, err := db.Exec(sqlLines[0]); err != nil {
		t.Fatalf("the hint's statement does not run as written: %v", err)
	}
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatalf("the boot after the hint's statement: %v", err)
	}
	if table, _, found := identityIndexOn(t, db, "t_uq_x_identity_email"); !found || table != "t_uq_x" {
		t.Fatalf("want the sign-in index on t_uq_x, found %v on %q", found, table)
	}
}
