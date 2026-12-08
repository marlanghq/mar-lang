package runtime

import (
	"path/filepath"
	"testing"
)

// Repo reads go through prepared statements kept across calls (stmtCache).
// A kept statement has to keep answering as a fresh query would across
// everything that changes the schema under it, and must not stand in the way
// of any of those changes.
func TestCachedReadsFollowSchemaChanges(t *testing.T) {
	notes := VEntity{Table: "notes", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
		{Name: "ownerId", SQLType: "INTEGER", NotNull: true},
		{Name: "title", SQLType: "TEXT", NotNull: true},
	}}
	SetDBPath(filepath.Join(t.TempDir(), "notes.db"))
	t.Cleanup(func() { SetDBPath("") })
	db, err := ensureMigrated(notes)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	count := func(ent VEntity) int {
		t.Helper()
		v, err := runSelectMany(db, ent, `WHERE "ownerId" = ?`, []any{int64(1)})
		if err != nil {
			t.Fatal(err)
		}
		return len(v.(VList).Elements)
	}
	exec(`INSERT INTO notes ("ownerId", title) VALUES (1, 'a')`)
	if n := count(notes); n != 1 {
		t.Fatalf("got %d rows", n)
	}

	// A column the migrator adds.
	withBody := notes
	withBody.Fields = append(append([]EntityField(nil), notes.Fields...), EntityField{Name: "body", SQLType: "TEXT"})
	if _, err := NewMigrator(db, []VEntity{withBody}).Run(); err != nil {
		t.Fatal(err)
	}
	if count(notes) != 1 || count(withBody) != 1 {
		t.Fatal("reads after the migration")
	}

	// A rebuild: the table is dropped and another takes its name.
	exec(`CREATE TABLE notes_new ("id" INTEGER PRIMARY KEY AUTOINCREMENT, "ownerId" INTEGER NOT NULL, "title" TEXT NOT NULL, "body" TEXT)`)
	exec(`INSERT INTO notes_new SELECT * FROM notes`)
	exec(`DROP TABLE notes`)
	exec(`ALTER TABLE notes_new RENAME TO notes`)
	exec(`INSERT INTO notes ("ownerId", title) VALUES (1, 'b')`)
	if n := count(notes); n != 2 {
		t.Fatalf("after the rebuild: %d rows", n)
	}

	// VACUUM and VACUUM INTO run with the statements kept.
	exec(`VACUUM`)
	if _, err := db.Exec(`VACUUM INTO ?`, filepath.Join(t.TempDir(), "copy.db")); err != nil {
		t.Fatal(err)
	}

	// With the table gone, the read fails as a fresh query does.
	exec(`DROP TABLE notes`)
	_, cached := runSelectMany(db, notes, "", nil)
	_, fresh := db.Query(buildSelectSQL(notes, ""))
	if cached == nil || fresh == nil || cached.Error() != "query failed: "+fresh.Error() {
		t.Fatalf("got %v, want the error of a fresh query (%v)", cached, fresh)
	}

	// Another database: a new handle, and the cache is for it alone.
	SetDBPath(filepath.Join(t.TempDir(), "other.db"))
	other, err := ensureMigrated(notes)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := runSelectMany(other, notes, "", nil); err != nil || len(v.(VList).Elements) != 0 {
		t.Fatalf("the new database: %v, %v", v, err)
	}
	if stmtCache.db != other {
		t.Fatal("the cache still holds statements of the closed handle")
	}
}
