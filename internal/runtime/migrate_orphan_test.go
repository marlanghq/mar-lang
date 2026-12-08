package runtime

import (
	"errors"
	"strings"
	"testing"
)

// Removing a field from an entity emitted nothing at all: planEntity walked
// the DECLARED fields and never looked at what was left over. That is fine
// when the leftover column can hold a row on its own, and fatal when it
// cannot — Repo.create names only declared columns, so the database has to
// supply a value for an undeclared NOT NULL column with no default, and
// cannot. Every create then failed inside a request with a constraint error
// naming a column the source no longer mentions, on an app that booted clean.
//
// This is the goal's middle tier: the information is entirely in the live
// schema and the declaration, so the answer belongs at boot.

func TestOrphanNullableColumnIsKept(t *testing.T) {
	db := openTempDB(t)
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT NOT NULL, legacy TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO notes (body, legacy) VALUES ('keep me', 'old')`); err != nil {
		t.Fatal(err)
	}
	ent := VEntity{Table: "notes", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", Serial: true},
		{Name: "body", SQLType: "TEXT", NotNull: true},
	}}
	summary, err := NewMigrator(db, []VEntity{ent}).Run()
	if err != nil {
		t.Fatalf("a leftover column that can hold a row is not a problem: %v", err)
	}
	if len(summary.Notes) == 0 || !strings.Contains(strings.Join(summary.Notes, " "), "legacy") {
		t.Fatalf("the note has to name the column, got: %v", summary.Notes)
	}
	// And the data is still there, which is the whole point of a note.
	assertRow(t, db, `SELECT legacy FROM notes WHERE id = 1`, "old")
}

func TestOrphanColumnWithDefaultIsKept(t *testing.T) {
	// NOT NULL is not the deciding fact on its own: a default means the
	// database can still supply the value, so creates keep working.
	db := openTempDB(t)
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT NOT NULL, legacy TEXT NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	ent := VEntity{Table: "notes", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", Serial: true},
		{Name: "body", SQLType: "TEXT", NotNull: true},
	}}
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatalf("a leftover column with a default is not a problem: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO notes (body) VALUES ('x')`); err != nil {
		t.Fatalf("creates have to keep working: %v", err)
	}
}

func TestOrphanRequiredColumnBlocksAtBoot(t *testing.T) {
	db := openTempDB(t)
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT NOT NULL, legacy TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO notes (body, legacy) VALUES ('keep me', 'old')`); err != nil {
		t.Fatal(err)
	}
	ent := VEntity{Table: "notes", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", Serial: true},
		{Name: "body", SQLType: "TEXT", NotNull: true},
	}}

	// Today's behaviour, for the record: the app boots and the WRITE fails.
	if _, err := db.Exec(`INSERT INTO notes (body) VALUES ('x')`); err == nil {
		t.Fatal("this insert is supposed to be impossible: that is the bug")
	}

	_, err := NewMigrator(db, []VEntity{ent}).Run()
	var be *BlockedMigrationError
	if !errors.As(err, &be) {
		t.Fatalf("expected a blocked migration, got %T (%v)", err, err)
	}
	for _, want := range []string{"notes", "legacy"} {
		if !strings.Contains(be.Error(), want) {
			t.Errorf("the message must name %q, got:\n%s", want, be.Error())
		}
	}

	// The hint has to run verbatim, keep the data, and unblock the boot.
	script := indentedBlock(be.Hint)
	if script == "" {
		t.Fatalf("hint carries no script:\n%s", be.Hint)
	}
	if strings.Contains(strings.ToUpper(script), "DROP TABLE") {
		t.Errorf("a hint must never drop a table:\n%s", script)
	}
	if _, err := db.Exec(script); err != nil {
		t.Fatalf("hint SQL does not run: %v\n\n%s", err, script)
	}
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatalf("still blocked after following the hint: %v", err)
	}
	// The column's data survived, in the side table the hint named.
	assertRow(t, db, `SELECT legacy FROM notes_legacy_kept LIMIT 1`, "old")
	// And a create works again, which is what was broken.
	if _, err := db.Exec(`INSERT INTO notes (body) VALUES ('x')`); err != nil {
		t.Fatalf("creates have to work after the fix: %v", err)
	}
}

func TestOrphanRequiredColumnInAnIndexIsDroppable(t *testing.T) {
	// DROP COLUMN refuses while an index still mentions the column, so the
	// hint has to lead with the DROP INDEX or it does not run.
	db := openTempDB(t)
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT NOT NULL, legacy TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX notes_uq_legacy ON notes(legacy)`); err != nil {
		t.Fatal(err)
	}
	ent := VEntity{Table: "notes", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", Serial: true},
		{Name: "body", SQLType: "TEXT", NotNull: true},
	}}
	_, err := NewMigrator(db, []VEntity{ent}).Run()
	var be *BlockedMigrationError
	if !errors.As(err, &be) {
		t.Fatalf("expected a blocked migration, got %T (%v)", err, err)
	}
	script := indentedBlock(be.Hint)
	if !strings.Contains(strings.ToUpper(script), "DROP INDEX") {
		t.Fatalf("the script has to drop the index first:\n%s", script)
	}
	if _, err := db.Exec(script); err != nil {
		t.Fatalf("hint SQL does not run: %v\n\n%s", err, script)
	}
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatalf("still blocked after following the hint: %v", err)
	}
}

// The indexes the script drops are the ones SQLite's DROP COLUMN refuses
// over, which includes an index keyed on an expression of the column (the
// sign-in identity index is one) and a partial index whose WHERE names it.
// PRAGMA index_info names neither, so each statement here is checked against
// SQLite itself: listed exactly when DROP COLUMN fails with the index there.
func TestTheIndexesOnAColumnAreTheOnesDropColumnRefusesOver(t *testing.T) {
	for _, c := range []struct{ column, create string }{
		{"legacy", `CREATE INDEX i ON notes (legacy)`},
		{"legacy", `CREATE INDEX i ON notes (other, legacy DESC)`},
		{"legacy", `CREATE INDEX i ON notes (lower(legacy))`},
		{"legacy", `CREATE INDEX i ON notes (lower("legacy"))`},
		{"legacy", `CREATE INDEX i ON notes (lower([LEGACY]))`},
		{"legacy", "CREATE INDEX i ON notes (lower(`Legacy`))"},
		{"legacy", `CREATE UNIQUE INDEX i ON notes (trim("legacy") COLLATE NOCASE)`},
		{"legacy", `CREATE INDEX i ON notes (substr(legacy, 1, 3), body)`},
		{"legacy", `CREATE INDEX i ON notes (CASE WHEN legacy IS NULL THEN 0 ELSE 1 END)`},
		{"legacy", `CREATE INDEX i ON notes (lower(other), legacy)`},
		{"legacy", `CREATE INDEX i ON notes (body) WHERE legacy IS NOT NULL`},
		{"legacy", `CREATE INDEX i ON notes (lower(body)) WHERE "legacy" <> ''`},
		{"legacy", `CREATE INDEX i ON notes (body) WHERE notes.legacy <> ''`},
		{"legacy", `CREATE INDEX i ON notes (body) WHERE other = 'legacy'`},
		{"legacy", `CREATE INDEX i ON notes (other) WHERE other <> 'it''s legacy'`},
		{"legacy", `CREATE INDEX i ON notes (lower(body), 'legacy' || other)`},
		{"legacy", `CREATE INDEX i ON notes (lower(body) /* legacy */)`},
		{"legacy", "CREATE INDEX i ON notes (lower(body) -- legacy\n)"},
		{"legacy", `CREATE INDEX "legacy" ON notes (lower(body))`},
		{"legacy", `CREATE INDEX "(legacy" ON "notes" (lower(other))`},
		{"legacy", `CREATE INDEX [( legacy] ON notes (lower(body))`},
		{"legacy", `CREATE INDEX i ON notes (lower(body)) WHERE body <> x'6c6567616379'`},
		{"legacy", `CREATE INDEX i ON notes (lower(legacyx), legacy_)`},
		{"trim", `CREATE INDEX i ON notes (trim(body))`},
		{"trim", `CREATE INDEX i ON notes (trim("trim"))`},
		{"nocase", `CREATE INDEX i ON notes (body COLLATE nocase, lower(other))`},
		{"nocase", `CREATE INDEX i ON notes (lower(nocase) COLLATE nocase)`},
		{"notes", `CREATE INDEX i ON notes (body) WHERE notes.other IS NOT NULL`},
		{"notes", `CREATE INDEX i ON notes (body) WHERE notes.notes IS NOT NULL`},
	} {
		t.Run(c.column+": "+c.create, func(t *testing.T) {
			db := openTempDB(t)
			if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT, legacy TEXT, other TEXT,
				legacyx TEXT, legacy_ TEXT, "trim" TEXT, "nocase" TEXT, "notes" TEXT)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(c.create); err != nil {
				t.Fatal(err)
			}
			listed, err := NewMigrator(db, nil).indexesOnColumn("notes", c.column)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			_, dropErr := tx.Exec(`ALTER TABLE notes DROP COLUMN ` + quoteIdent(c.column))
			_ = tx.Rollback()
			if refused := dropErr != nil; refused != (len(listed) == 1) {
				t.Fatalf("DROP COLUMN refused: %v (%v), listed: %q", refused, dropErr, listed)
			}
		})
	}
}

// Where the leftover column is in such an index, the printed script drops it
// first, runs as written and unblocks the boot, and leaves the other indexes.
func TestALeftoverColumnInAnExpressionIndexIsDroppable(t *testing.T) {
	db := openTempDB(t)
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT NOT NULL, legacy TEXT NOT NULL);
		INSERT INTO notes (body, legacy) VALUES ('keep me', 'Old');
		CREATE UNIQUE INDEX notes_legacy_folded ON notes (trim("legacy") COLLATE NOCASE);
		CREATE INDEX notes_body_when_legacy ON notes (body) WHERE legacy <> '';
		CREATE INDEX notes_body_lower ON notes (lower(body));`); err != nil {
		t.Fatal(err)
	}
	ent := VEntity{Table: "notes", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", Serial: true},
		{Name: "body", SQLType: "TEXT", NotNull: true},
	}}
	_, err := NewMigrator(db, []VEntity{ent}).Run()
	var be *BlockedMigrationError
	if !errors.As(err, &be) {
		t.Fatalf("expected a blocked migration, got %T (%v)", err, err)
	}
	script := indentedBlock(be.Hint)
	if _, err := db.Exec(script); err != nil {
		t.Fatalf("hint SQL does not run: %v\n\n%s", err, script)
	}
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatalf("still blocked after following the hint: %v", err)
	}
	assertRow(t, db, `SELECT legacy FROM notes_legacy_kept LIMIT 1`, "Old")
	assertRow(t, db, `SELECT group_concat(name) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'notes'`, "notes_body_lower")
}

// A leftover column that can stay gets a note with the statement that drops
// it, and that statement runs as written too.
func TestTheDropInTheNoteForAKeptColumnRunsAsWritten(t *testing.T) {
	db := openTempDB(t)
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT NOT NULL, legacy TEXT);
		CREATE INDEX notes_legacy ON notes (legacy);
		CREATE INDEX notes_legacy_lower ON notes (lower(legacy));`); err != nil {
		t.Fatal(err)
	}
	ent := VEntity{Table: "notes", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", Serial: true},
		{Name: "body", SQLType: "TEXT", NotNull: true},
	}}
	summary, err := NewMigrator(db, []VEntity{ent}).Run()
	if err != nil {
		t.Fatal(err)
	}
	var drop string
	for _, note := range summary.Notes {
		if _, after, ok := strings.Cut(note, "drop with: "); ok && strings.Contains(note, "legacy") {
			drop = after
		}
	}
	if drop == "" {
		t.Fatalf("no note with a drop for legacy: %q", summary.Notes)
	}
	if _, err := db.Exec(drop); err != nil {
		t.Fatalf("the drop in the note does not run: %v\n%s", err, drop)
	}
}
