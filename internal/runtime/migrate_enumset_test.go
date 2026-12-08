package runtime

import (
	"errors"
	"strings"
	"testing"
)

// An Entity.enum column's constructor set was frozen at CREATE TABLE time
// forever: the migrator compares the STORAGE type, and a TEXT column with any
// set is just TEXT. Changing the type in Mar source emitted nothing, and the
// CHECK went on enforcing a set the program no longer declares.
//
// This needs no schema catalog. The old set is recorded, exactly, in the CHECK
// text the migrator itself wrote — `PRAGMA table_info` simply does not return
// it, and sqlite_master does.

func enumEntity(tags ...string) VEntity {
	return VEntity{Table: "tasks", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", Serial: true},
		{Name: "title", SQLType: "TEXT", NotNull: true},
		{Name: "status", SQLType: "TEXT", NotNull: true, AcceptedCtors: tags},
	}}
}

func TestEnumTagAddedWidensTheConstraint(t *testing.T) {
	db := openTempDB(t)
	if _, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done")}).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('a', 'Todo')`); err != nil {
		t.Fatal(err)
	}
	// Today's bug: the declaration lists Blocked and the database refuses it.
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('b', 'Blocked')`); err == nil {
		t.Fatal("the old CHECK is supposed to refuse this: that is the bug")
	}

	if _, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done", "Blocked")}).Run(); err != nil {
		t.Fatalf("widening a set accepts everything already stored: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('b', 'Blocked')`); err != nil {
		t.Fatalf("a declared constructor has to be writable: %v", err)
	}
	// And the row that was already there survived the rewrite.
	assertRow(t, db, `SELECT title || '/' || status FROM tasks WHERE id = 1`, "a/Todo")
}

func TestEnumTagRemovedWithNoRowsNarrows(t *testing.T) {
	db := openTempDB(t)
	if _, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done", "WontFix")}).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('a', 'Todo')`); err != nil {
		t.Fatal(err)
	}
	if _, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done")}).Run(); err != nil {
		t.Fatalf("nothing holds the departing tag, so narrowing is safe: %v", err)
	}
	// The constraint really did narrow.
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('b', 'WontFix')`); err == nil {
		t.Fatal("a constructor the type no longer declares must be refused by the database")
	}
	assertRow(t, db, `SELECT title FROM tasks WHERE id = 1`, "a")
}

func TestEnumTagRemovedWithRowsBlocksAtBoot(t *testing.T) {
	db := openTempDB(t)
	if _, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done", "WontFix")}).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('a', 'WontFix')`); err != nil {
		t.Fatal(err)
	}
	_, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done")}).Run()
	var be *BlockedMigrationError
	if !errors.As(err, &be) {
		t.Fatalf("a row holding a departed constructor cannot be read, so the boot must stop: got %T (%v)", err, err)
	}
	for _, want := range []string{"tasks", "status", "WontFix", "1 row"} {
		if !strings.Contains(be.Error(), want) {
			t.Errorf("the message must mention %q, got:\n%s", want, be.Error())
		}
	}
	script := indentedBlock(be.Hint)
	if script == "" {
		t.Fatalf("hint carries no script:\n%s", be.Hint)
	}
	if strings.Contains(strings.ToUpper(script), "DROP TABLE") {
		t.Errorf("a hint must never drop a table:\n%s", script)
	}
	script = strings.ReplaceAll(script, "<value>", "Done")
	if _, err := db.Exec(script); err != nil {
		t.Fatalf("hint SQL does not run: %v\n\n%s", err, script)
	}
	if _, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done")}).Run(); err != nil {
		t.Fatalf("still blocked after following the hint: %v", err)
	}
	assertRow(t, db, `SELECT status FROM tasks WHERE id = 1`, "Done")
}

func TestEnumRenameWidensBeforeItBlocks(t *testing.T) {
	// A rename arrives as one addition and one removal. The widening has to
	// go out FIRST, or the operator's own UPDATE is rejected by a constraint
	// quoting a set their source no longer contains.
	db := openTempDB(t)
	if _, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Doing")}).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('a', 'Doing')`); err != nil {
		t.Fatal(err)
	}
	_, err := NewMigrator(db, []VEntity{enumEntity("Todo", "InProgress")}).Run()
	var be *BlockedMigrationError
	if !errors.As(err, &be) {
		t.Fatalf("expected a block, got %T (%v)", err, err)
	}
	// The widening applied on the way to the block, so the transitional
	// CHECK accepts both spellings and the one-line rename runs.
	if _, err := db.Exec(`UPDATE tasks SET status = 'InProgress' WHERE status = 'Doing'`); err != nil {
		t.Fatalf("the rename has to be possible after the widening: %v", err)
	}
	if _, err := NewMigrator(db, []VEntity{enumEntity("Todo", "InProgress")}).Run(); err != nil {
		t.Fatalf("the next boot narrows to the declared set: %v", err)
	}
	assertRow(t, db, `SELECT status FROM tasks WHERE id = 1`, "InProgress")
}

func TestEnumUnchangedEmitsNothing(t *testing.T) {
	// The floor: a set that did not change must not rewrite the table on
	// every boot.
	db := openTempDB(t)
	ent := enumEntity("Todo", "Done")
	if _, err := NewMigrator(db, []VEntity{ent}).Run(); err != nil {
		t.Fatal(err)
	}
	summary, err := NewMigrator(db, []VEntity{ent}).Run()
	if err != nil {
		t.Fatal(err)
	}
	if summary.HasChanges() {
		t.Fatalf("an unchanged entity must be a no-op, got: %+v", summary.Applied)
	}
}

// Changing a constructor set changes the CHECK and nothing else about the
// table: the rows, their ids, the AUTOINCREMENT high-water mark, columns no
// field declares, indexes, triggers and the rows of tables that point at it
// are all still there afterwards.

func TestEnumChangeKeepsTheAutoincrementHighWaterMark(t *testing.T) {
	// A deleted row's id must never be handed out again: a session token
	// still naming user 3 would otherwise sign in as whoever gets id 3 next.
	_, db := migrateProbe(t, enumEntity("Todo", "Done"))
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('a', 'Todo'), ('b', 'Todo'), ('c', 'Done')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM tasks WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	if err := rerun(t, db, enumEntity("Todo", "Done", "Blocked")); err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('d', 'Blocked')`)
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := res.LastInsertId(); id != 4 {
		t.Fatalf("id 3 was handed out once already; the next row has to get 4, got %d", id)
	}
}

func TestEnumChangeKeepsColumnsNoFieldDeclares(t *testing.T) {
	_, db := migrateProbe(t, enumEntity("Todo", "Done"))
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('a', 'Todo')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE tasks ADD COLUMN nickname TEXT NOT NULL DEFAULT 'none'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE tasks SET nickname = 'kept' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	summary, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done", "Blocked")}).Run()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(summary.Notes, "\n"), "keeping the data") {
		t.Fatalf("the run reports the column as kept, got notes: %v", summary.Notes)
	}
	assertRow(t, db, `SELECT nickname FROM tasks WHERE id = 1`, "kept")
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('b', 'Blocked')`); err != nil {
		t.Fatalf("the column keeps its default: %v", err)
	}
	assertRow(t, db, `SELECT nickname FROM tasks WHERE id = 2`, "none")
}

func TestEnumChangeKeepsIndexesTriggersAndRowsThatPointAtTheTable(t *testing.T) {
	// migrateProbe opens the database the way the app does, with foreign
	// keys enforced.
	_, db := migrateProbe(t, enumEntity("Todo", "Done"))
	for _, stmt := range []string{
		`INSERT INTO tasks (title, status) VALUES ('a', 'Todo')`,
		`CREATE INDEX tasks_by_title ON tasks (title)`,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, task_id INTEGER NOT NULL REFERENCES tasks (id) ON DELETE CASCADE)`,
		`INSERT INTO notes (task_id) VALUES (1)`,
		`CREATE TABLE log (what TEXT)`,
		`CREATE TRIGGER tasks_log AFTER INSERT ON tasks BEGIN INSERT INTO log VALUES (new.title); END`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := rerun(t, db, enumEntity("Todo", "Done", "Blocked")); err != nil {
		t.Fatal(err)
	}
	assertRow(t, db, `SELECT count(*) FROM notes WHERE task_id = 1`, "1")
	assertRow(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'tasks_by_title'`, "1")
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('b', 'Blocked')`); err != nil {
		t.Fatal(err)
	}
	assertRow(t, db, `SELECT what FROM log`, "b")
}

func TestEnumNarrowingRefusesARowWrittenAfterThePlan(t *testing.T) {
	// The plan checks that no row holds a departing constructor, and another
	// writer can add one before the step applies. The step checks again
	// inside its own transaction, and leaves the table as it was.
	_, db := migrateProbe(t, enumEntity("Todo", "Done", "WontFix"))
	m := NewMigrator(db, []VEntity{enumEntity("Todo", "Done")})
	plan, err := m.Plan()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('late', 'WontFix')`); err != nil {
		t.Fatal(err)
	}
	var failed error
	for _, step := range plan {
		if step.Kind == StepChangeEnumSet {
			failed = m.applyStep(step)
		}
	}
	if failed == nil || !strings.Contains(failed.Error(), "WontFix") {
		t.Fatalf("the narrowing has to fail on the row holding WontFix, got %v", failed)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('again', 'WontFix')`); err != nil {
		t.Fatalf("the failed step must leave the old constraint in place: %v", err)
	}
	assertRow(t, db, `SELECT count(*) FROM tasks WHERE status = 'WontFix'`, "2")
	// writable_schema is a setting of the connection, which a rollback does
	// not reset; the app's only connection must not keep it on.
	assertRow(t, db, `PRAGMA writable_schema`, "0")
}

func TestEnumChangeInTheSameEditAsANewColumnKeepsTheColumn(t *testing.T) {
	// The new column is added by an earlier step of the same run, so the
	// CHECK is rewritten in the definition as it is after that step, not as
	// the plan read it.
	_, db := migrateProbe(t, enumEntity("Todo", "Done"))
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('a', 'Todo')`); err != nil {
		t.Fatal(err)
	}
	next := enumEntity("Todo", "Done", "Blocked")
	next.Fields = append(next.Fields, EntityField{Name: "note", SQLType: "TEXT"})
	if err := rerun(t, db, next); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status, note) VALUES ('b', 'Blocked', 'new')`); err != nil {
		t.Fatalf("the new column and the new constructor are both writable: %v", err)
	}
	assertRow(t, db, `SELECT title || '/' || status || '/' || coalesce(note, '-') FROM tasks WHERE id = 1`, "a/Todo/-")
	assertRow(t, db, `PRAGMA integrity_check`, "ok")
	summary, err := NewMigrator(db, []VEntity{next}).Run()
	if err != nil || summary.HasChanges() {
		t.Fatalf("the next boot has nothing left to do, got %+v, %v", summary.Applied, err)
	}
}

func TestEnumColumnNamedLikeASQLKeyword(t *testing.T) {
	// `order` is an ordinary Mar field name and a reserved word in SQL, so
	// the CHECK has to quote it like every other place the column is named.
	ordered := func(tags ...string) VEntity {
		return VEntity{Table: "steps", Fields: []EntityField{
			{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
			{Name: "order", SQLType: "TEXT", NotNull: true, AcceptedCtors: tags},
		}}
	}
	_, db := migrateProbe(t, ordered("First", "Last"))
	if _, err := db.Exec(`INSERT INTO steps ("order") VALUES ('First')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO steps ("order") VALUES ('Middle')`); err == nil {
		t.Fatal("the CHECK has to refuse a constructor the type does not declare")
	}
	if err := rerun(t, db, ordered("First", "Middle", "Last")); err != nil {
		t.Fatalf("widening applies: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO steps ("order") VALUES ('Middle')`); err != nil {
		t.Fatalf("a declared constructor has to be writable: %v", err)
	}
	if err := rerun(t, db, ordered("First", "Middle", "Last")); err != nil {
		t.Fatal(err)
	}
	summary, err := NewMigrator(db, []VEntity{ordered("First", "Middle", "Last")}).Run()
	if err != nil || summary.HasChanges() {
		t.Fatalf("an unchanged set has nothing to do, got %+v, %v", summary.Applied, err)
	}
}

func TestEnumCheckWithABareColumnNameIsReadAndChanged(t *testing.T) {
	// SQLite reads `CHECK(status IN ...)` and `CHECK("status" IN ...)` the
	// same, and a table's definition can hold either spelling.
	db := openTempDB(t)
	if _, err := db.Exec(`CREATE TABLE "tasks" ("id" INTEGER PRIMARY KEY AUTOINCREMENT, "title" TEXT NOT NULL, "status" TEXT NOT NULL CHECK(status IN ('Todo', 'Done')))`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('a', 'Todo')`); err != nil {
		t.Fatal(err)
	}
	summary, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done")}).Run()
	if err != nil || summary.HasChanges() {
		t.Fatalf("the set is the declared one, got %+v, %v", summary.Applied, err)
	}
	if _, err := NewMigrator(db, []VEntity{enumEntity("Todo", "Done", "Blocked")}).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('b', 'Blocked')`); err != nil {
		t.Fatalf("the widened CHECK accepts the new constructor: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (title, status) VALUES ('c', 'Gone')`); err == nil {
		t.Fatal("the widened CHECK still refuses what the type does not declare")
	}
}
