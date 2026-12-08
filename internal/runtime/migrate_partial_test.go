package runtime

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// A run applies its steps one transaction at a time and stops at the first
// one that blocks or fails, so the steps before it stay applied. The catalog
// of declared types has to agree with them: a restate multiplies the stored
// numbers, and if the catalog still names the old type afterwards, the next
// run plans the same multiplication again.

func tagsEntity(withColor bool) VEntity {
	ent := VEntity{Table: "tags", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
		{Name: "name", SQLType: "TEXT", NotNull: true},
	}}
	if withColor {
		ent.Fields = append(ent.Fields, EntityField{Name: "color", SQLType: "TEXT", NotNull: true})
	}
	return ent
}

func catalogRow(t *testing.T, db *sql.DB, table, column string) declaredType {
	t.Helper()
	var d declaredType
	err := db.QueryRow(
		`SELECT declared, scale FROM `+declaredTypeCatalog+` WHERE table_name = ? AND column_name = ?`,
		table, column).Scan(&d.Kind, &d.Scale)
	if err != nil {
		t.Fatalf("catalog row for %s.%s: %v", table, column, err)
	}
	return d
}

func TestARestateIsAppliedOnceWhenALaterStepBlocks(t *testing.T) {
	cases := []struct {
		name     string
		before   VEntity
		after    VEntity
		table    string
		stored   int64
		restated int64
		catalog  declaredType
	}{
		{
			name:     "Decimal scale 2 to 3",
			before:   decimalEntity(2),
			after:    decimalEntity(3),
			table:    "items",
			stored:   1234, // 12.34
			restated: 12340,
			catalog:  declaredType{Kind: "Decimal", Scale: 3},
		},
		{
			name:     "Date to Time",
			before:   dayEntity("DATE", true),
			after:    dayEntity("TIMESTAMP", true),
			table:    "days",
			stored:   20409, // 2025-11-17
			restated: 20409 * msPerDay,
			catalog:  declaredType{Kind: "Time"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			column := c.before.Fields[1].Name
			_, db := migrateProbe(t, c.before, tagsEntity(false))
			if _, err := db.Exec(`INSERT INTO `+c.table+` (`+column+`) VALUES (?)`, c.stored); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO tags (name) VALUES ('a')`); err != nil {
				t.Fatal(err)
			}

			// One edit: the column changes type, and tags gets a required
			// column it cannot be given without a value. The restate comes
			// first in the plan and applies; then the run blocks on tags.
			_, err := NewMigrator(db, []VEntity{c.after, tagsEntity(true)}).Run()
			var be *BlockedMigrationError
			if !errors.As(err, &be) || !strings.Contains(be.Summary, "color") {
				t.Fatalf("the run has to block on tags.color, got %v", err)
			}
			assertStored(t, db, c.table, column, c.restated)
			if got := catalogRow(t, db, c.table, column); got != c.catalog {
				t.Fatalf("the restate is applied, so the catalog has to say %s, got %s", c.catalog, got)
			}

			// The hint's own fix, then the next boot.
			if _, err := db.Exec(`ALTER TABLE tags ADD COLUMN color TEXT NOT NULL DEFAULT 'red'`); err != nil {
				t.Fatal(err)
			}
			summary, err := NewMigrator(db, []VEntity{c.after, tagsEntity(true)}).Run()
			if err != nil {
				t.Fatalf("the hint's ALTER unblocks the run: %v", err)
			}
			for _, step := range summary.Applied {
				if step.Kind == StepRestateColumn {
					t.Errorf("the restate ran a second time: %s", step.Description)
				}
			}
			assertStored(t, db, c.table, column, c.restated)
		})
	}
}

func TestARestateIsAppliedOnceWhenALaterStepFails(t *testing.T) {
	// A unique index that the rows already break fails while it applies,
	// after the restate in the same entity has committed.
	withCode := func(scale int, unique bool) VEntity {
		ent := decimalEntity(scale)
		ent.Fields = append(ent.Fields, EntityField{Name: "code", SQLType: "TEXT", NotNull: true})
		if unique {
			ent.UniqueIndexes = [][]string{{"code"}}
		}
		return ent
	}
	_, db := migrateProbe(t, withCode(2, false))
	if _, err := db.Exec(`INSERT INTO items (amount, code) VALUES (1234, 'x'), (500, 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := rerun(t, db, withCode(3, true)); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("the index cannot be built over two equal codes, got %v", err)
	}
	if got := amounts(t, db); len(got) != 2 || got[0] != 12340 || got[1] != 5000 {
		t.Fatalf("the restate applied before the index failed: %v", got)
	}
	if _, err := db.Exec(`UPDATE items SET code = 'y' WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if err := rerun(t, db, withCode(3, true)); err != nil {
		t.Fatalf("with distinct codes the index builds: %v", err)
	}
	if got := amounts(t, db); len(got) != 2 || got[0] != 12340 || got[1] != 5000 {
		t.Fatalf("the restate ran a second time: %v", got)
	}
}

func TestATableCreatedBeforeABlockRemembersItsDeclaredTypes(t *testing.T) {
	// The table is created, the run then blocks elsewhere, and the scale is
	// edited before the next boot. The rows written at scale 2 in between
	// have to be restated, which needs the catalog to know they are scale 2.
	_, db := migrateProbe(t, tagsEntity(false))
	if _, err := db.Exec(`INSERT INTO tags (name) VALUES ('a')`); err != nil {
		t.Fatal(err)
	}
	_, err := NewMigrator(db, []VEntity{decimalEntity(2), tagsEntity(true)}).Run()
	var be *BlockedMigrationError
	if !errors.As(err, &be) {
		t.Fatalf("the run has to block on tags.color, got %v", err)
	}
	if got := catalogRow(t, db, "items", "amount"); got != (declaredType{Kind: "Decimal", Scale: 2}) {
		t.Fatalf("the table was created at scale 2, got %s", got)
	}
}

func assertStored(t *testing.T, db *sql.DB, table, column string, want int64) {
	t.Helper()
	var got int64
	if err := db.QueryRow(`SELECT ` + column + ` FROM ` + table + ` WHERE id = 1`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s.%s holds %d, want %d", table, column, got, want)
	}
}
