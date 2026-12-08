package runtime

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
)

// An `Entity.enum` column's constructor set is frozen at CREATE TABLE time and
// never revisited, because the migrator compares the SQLite STORAGE type and a
// TEXT column with any constructor set is just TEXT. So changing the type in
// Mar source emitted no migration step at all, and the CHECK constraint went on
// enforcing a set the program no longer declares. Both directions bite:
//
//   - a constructor ADDED is refused by the database on write, quoting a set
//     the source does not contain
//   - a constructor REMOVED leaves rows holding a tag the type no longer has,
//     and the read path refuses them, so the table becomes unreadable
//
// This does not need the schema catalog the other declared-type changes need.
// The old set is recorded, exactly, in the CHECK text the migrator itself
// wrote: `PRAGMA table_info` merely does not return it. sqlite_master does.

// checkInPattern matches the CHECK that holds an enum column's constructor
// set: `CHECK("<column>" IN ('A', 'B'))`, which is what columnDefSQL writes.
// SQLite reads a bare column name the same as a quoted one, and a table's
// definition can hold either, so both are matched: group 1 is a quoted name,
// group 2 a bare one, group 3 the list. Anchored on the column name so a
// table with several enum columns yields the right one.
var checkInPattern = regexp.MustCompile(`(?i)CHECK\s*\(\s*(?:"((?:[^"]|"")+)"\s*|([A-Za-z_][A-Za-z0-9_]*)\s+)IN\s*\(([^)]*)\)\s*\)`)

// enumCheckSQL is the CHECK that holds a column's constructor set. The column
// is quoted like everywhere else it is named, so a field called `order` or
// `group`, reserved words in SQL, is a column like any other.
func enumCheckSQL(column string, tags []string) string {
	return "CHECK(" + quoteIdent(column) + " IN (" + quotedList(tags) + "))"
}

// findEnumCheck locates a column's constructor-set CHECK in a table
// definition. Returns the bounds of the whole CHECK and of its list, or nil
// when the column has none.
func findEnumCheck(ddl, column string) (check, list []int) {
	for _, loc := range checkInPattern.FindAllStringSubmatchIndex(ddl, -1) {
		name := ""
		if loc[2] >= 0 {
			name = strings.ReplaceAll(ddl[loc[2]:loc[3]], `""`, `"`)
		} else {
			name = ddl[loc[4]:loc[5]]
		}
		if strings.EqualFold(name, column) {
			return loc[0:2], loc[6:8]
		}
	}
	return nil, nil
}

// liveEnumSet reads the constructor set a column's CHECK currently enforces.
// Returns ok=false when the column has no CHECK, which is what a column that
// was never an enum looks like.
func (m *Migrator) liveEnumSet(table, column string) ([]string, bool, error) {
	var ddl string
	err := m.db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
	).Scan(&ddl)
	if err != nil {
		return nil, false, err
	}
	_, list := findEnumCheck(ddl, column)
	if list == nil {
		return nil, false, nil
	}
	var tags []string
	for _, raw := range strings.Split(ddl[list[0]:list[1]], ",") {
		raw = strings.TrimSpace(raw)
		if len(raw) < 2 || raw[0] != '\'' || raw[len(raw)-1] != '\'' {
			continue
		}
		tags = append(tags, strings.ReplaceAll(raw[1:len(raw)-1], "''", "'"))
	}
	return tags, true, nil
}

// planEnumSets compares each enum column's declared constructors against the
// set its CHECK enforces, and says what to do about the difference.
//
// The rule is the one the whole migrator follows: do to stored data what the
// language does to a value of the old type written into a column of the new
// one. Widening accepts everything already there, so it applies. Narrowing
// applies when nothing in the table holds a departing tag, and blocks when
// something does — which surviving constructor those rows should say is a fact
// about the app, not about the schema.
//
// A RENAME arrives as one addition and one removal, and the order matters: the
// widening goes out FIRST and applies, so the operator's own
// `UPDATE t SET c = 'New' WHERE c = 'Old'` is not rejected by a constraint
// quoting a set their source no longer contains. The next boot then narrows.
func (m *Migrator) planEnumSets(ent VEntity) ([]MigrationStep, error) {
	var steps []MigrationStep
	var blocked *MigrationStep

	for _, f := range ent.Fields {
		if f.AcceptedCtors == nil {
			continue
		}
		live, ok, err := m.liveEnumSet(ent.Table, f.Name)
		if err != nil {
			return nil, err
		}
		if !ok || sameTagSet(live, f.AcceptedCtors) {
			continue
		}
		target := f.AcceptedCtors
		if removed := missingFrom(live, f.AcceptedCtors); len(removed) > 0 {
			held, err := m.tagsStillHeld(ent.Table, f.Name, removed)
			if err != nil {
				return nil, err
			}
			if len(held) > 0 {
				if blocked == nil {
					blocked = &MigrationStep{
						Kind:  StepBlocked,
						Table: ent.Table,
						Error: enumTagStillHeldError(ent.Table, f.Name, held, f.AcceptedCtors),
					}
				}
				// A rename is an addition and a removal at once. Widen
				// first so the operator's UPDATE is not refused by the
				// old constraint, then let the block stop the boot.
				if len(missingFrom(f.AcceptedCtors, live)) == 0 {
					continue
				}
				target = union(live, f.AcceptedCtors)
			}
		}
		steps = append(steps, changeEnumSetStep(ent.Table, f.Name, target))
	}

	if blocked != nil {
		steps = append(steps, *blocked)
	}
	return steps, nil
}

// changeEnumSetStep sets the constructors a column's CHECK accepts, without
// moving a row.
//
// SQLite has no ALTER for a CHECK, and the general way around that, copying
// the rows into a new table, dropping the old one and renaming the copy,
// rewrites much more than the constraint. Measured on the driver we ship:
// the columns no field declares are lost with their data, DROP TABLE deletes
// the AUTOINCREMENT high-water mark so the ids of deleted rows are handed out
// again (and a session still naming a deleted user signs in as the next one),
// the indexes and triggers go with the old table, and with foreign keys on,
// DROP TABLE first deletes every row, which runs ON DELETE CASCADE in the
// tables that point at this one.
//
// A CHECK is not part of how a row is stored. It exists only as text in the
// table's definition in sqlite_master and is evaluated when a row is written,
// so changing that text changes the constraint and nothing else. SQLite
// documents this procedure for constraint changes
// (https://www.sqlite.org/lang_altertable.html#otheralter): edit the
// definition under writable_schema, then bump schema_version so every
// connection reads it again, all in one transaction.
//
// The statements are worked out when the step applies, from the definition as
// it is then: an earlier step of the same run may have added a column to it.
func changeEnumSetStep(table, column string, tags []string) MigrationStep {
	return MigrationStep{
		Kind:   StepChangeEnumSet,
		Table:  table,
		Column: column,
		run: func(tx *sql.Tx) ([]string, error) {
			return rewriteEnumCheck(tx, table, column, tags)
		},
		Description: fmt.Sprintf("set the constructors %s.%s accepts to %s",
			table, column, strings.Join(tags, ", ")),
	}
}

// rewriteEnumCheck replaces a column's CHECK in the table definition and
// returns the statements it ran, for the audit row.
//
// Two checks run inside the transaction, after the new definition is in
// place, and either one rolls it back. Reading the table makes SQLite parse
// the new definition, so one that does not parse fails here instead of
// leaving a database that cannot be opened. And no row may hold a constructor
// outside the new set: the plan looked, but another writer can add one before
// the step applies, and SQLite never checks a CHECK against rows already
// stored.
func rewriteEnumCheck(tx *sql.Tx, table, column string, tags []string) ([]string, error) {
	var ddl string
	if err := tx.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
	).Scan(&ddl); err != nil {
		return nil, err
	}
	check, _ := findEnumCheck(ddl, column)
	if check == nil {
		return nil, fmt.Errorf("the definition of %s has no CHECK for %s: %s", table, column, ddl)
	}
	rewritten := ddl[:check[0]] + enumCheckSQL(column, tags) + ddl[check[1]:]

	var version int64
	if err := tx.QueryRow(`PRAGMA schema_version`).Scan(&version); err != nil {
		return nil, err
	}
	stmts := []string{
		"PRAGMA writable_schema = ON",
		"UPDATE sqlite_master SET sql = " + quotedList([]string{rewritten}) +
			" WHERE type = 'table' AND name = " + quotedList([]string{table}),
		fmt.Sprintf("PRAGMA schema_version = %d", version+1),
		"PRAGMA writable_schema = OFF",
	}
	var err error
	for _, stmt := range stmts[:3] {
		if _, err = tx.Exec(stmt); err != nil {
			break
		}
	}
	// writable_schema belongs to the connection, not to the transaction: a
	// rollback leaves it on. It goes off whatever happened above.
	if _, offErr := tx.Exec(stmts[3]); err == nil {
		err = offErr
	}
	if err != nil {
		return nil, err
	}

	held, err := tagsOutside(tx, table, column, tags)
	if err != nil {
		return nil, err
	}
	if len(held) > 0 {
		return nil, enumTagStillHeldError(table, column, held, tags)
	}
	return stmts, nil
}

// tagsOutside returns the values rows hold that are not in tags, with their
// counts, in the same shape tagsStillHeld reports them.
func tagsOutside(tx *sql.Tx, table, column string, tags []string) ([]string, error) {
	col := quoteIdent(column)
	rows, err := tx.Query(
		"SELECT " + col + ", count(*) FROM " + quoteIdent(table) +
			" WHERE " + col + " NOT IN (" + quotedList(tags) + ")" +
			" GROUP BY " + col + " ORDER BY " + col)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var tag string
		var n int
		if err := rows.Scan(&tag, &n); err != nil {
			return nil, err
		}
		held = append(held, fmt.Sprintf("%s (%d row%s)", tag, n, plural(n, "")))
	}
	return held, rows.Err()
}

// tagsStillHeld returns which of the departing tags any row still holds.
func (m *Migrator) tagsStillHeld(table, column string, departing []string) ([]string, error) {
	var held []string
	for _, tag := range departing {
		var n int
		err := m.db.QueryRow(
			"SELECT count(*) FROM "+quoteIdent(table)+" WHERE "+quoteIdent(column)+" = ?", tag,
		).Scan(&n)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			held = append(held, fmt.Sprintf("%s (%d row%s)", tag, n, plural(n, "")))
		}
	}
	return held, nil
}

func enumTagStillHeldError(table, column string, held, declared []string) error {
	return &BlockedMigrationError{
		Summary: fmt.Sprintf(
			"migration blocked for entity `%s.%s`: rows still hold a constructor the type no longer declares: %s",
			table, column, strings.Join(held, ", ")),
		Hint: "Reading one of those rows fails, because the value is not one the type has.\n" +
			"Which of " + strings.Join(quoteEach(declared), ", ") + " they should say is a fact about\n" +
			"the app, so it is not something a migration can choose.\n\n" +
			"    UPDATE " + quoteIdent(table) + " SET " + quoteIdent(column) + " = '<value>' WHERE " +
			quoteIdent(column) + " NOT IN (" + quotedList(declared) + ");\n\n" +
			"Fill in a constructor and restart.",
	}
}

func quotedList(tags []string) string {
	out := make([]string, len(tags))
	for i, t := range tags {
		out[i] = "'" + strings.ReplaceAll(t, "'", "''") + "'"
	}
	return strings.Join(out, ", ")
}

func sameTagSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]bool{}
	for _, x := range a {
		seen[x] = true
	}
	for _, y := range b {
		if !seen[y] {
			return false
		}
	}
	return true
}

// missingFrom returns the members of `from` that `to` does not contain.
func missingFrom(from, to []string) []string {
	has := map[string]bool{}
	for _, x := range to {
		has[x] = true
	}
	var out []string
	for _, x := range from {
		if !has[x] {
			out = append(out, x)
		}
	}
	return out
}

// union keeps the declared order and appends whatever the live set still has,
// which is what makes the transitional CHECK accept both spellings during a
// rename.
func union(live, declared []string) []string {
	out := append([]string(nil), declared...)
	has := map[string]bool{}
	for _, x := range declared {
		has[x] = true
	}
	for _, x := range live {
		if !has[x] {
			out = append(out, x)
		}
	}
	return out
}
