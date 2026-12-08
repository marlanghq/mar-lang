package runtime

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The sign-in identity: which row of the Auth entity an address typed at
// sign-in reaches.
//
// One rule decides it, written twice: FoldEmail in Go and identityKeySQL in
// SQLite. The migrator keeps a UNIQUE index on identityKeySQL of the identity
// column (planIdentityIndex), and LookupUserID asks for an equality on that
// same expression. So the index refuses a second row whose address already
// signs in to another row, whoever writes it (Repo, a migration, the sqlite3
// shell), and the same index answers the lookup without reading the table.

// FoldEmail is the rule for when two spellings of an address are the same
// sign-in: the ASCII whitespace around it (space, tab, line feed, vertical
// tab, form feed, carriage return) is ignored, and the ASCII letters A to Z
// match their lowercase forms. Nothing else is folded.
//
// It is exactly what SQLite does to identityKeySQL: trim() with those six
// characters removes them and nothing else, and the NOCASE collation folds A
// to Z and nothing else. A wider fold would let one row reach another's
// sign-in while the index keeps the two apart: Go's strings.ToLower turns the
// Kelvin sign U+212A into "k", so a stored "\u212Aim@x.com" would answer the
// sign-in of kim@x.com. Addresses typed at sign-in are ASCII
// (project.IsValidEmail checks the folded address before anything is looked
// up or sent), so the narrow rule turns no valid address away. Trimming all
// six means an address an app saved with a line break after it (pasted into
// an invite form, say) is the account the person typing it without one signs
// in to.
func FoldEmail(s string) string {
	s = strings.Trim(s, foldedSpace)
	for i := 0; i < len(s); i++ {
		if isASCIIUpper(s[i]) {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if isASCIIUpper(b[j]) {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func isASCIIUpper(c byte) bool { return 'A' <= c && c <= 'Z' }

// foldedSpace is the whitespace FoldEmail and identityKeySQL remove around an
// address, and foldedSpaceSQL is the same set as a SQLite expression.
const (
	foldedSpace    = " \t\n\v\f\r"
	foldedSpaceSQL = "' '||char(9)||char(10)||char(11)||char(12)||char(13)"
)

// identityKeySQL is FoldEmail as a SQLite expression over a column, in the
// form both the unique index and the sign-in lookup use. SQLite only answers a
// query from an index on an expression when the query spells the same
// expression, so both are built here.
//
// Only built-ins that mean the same thing in every SQLite build, because the
// database is also opened by the sqlite3 shell and by Mar's backup connection.
// That rules out a function Mar registers (a connection without it cannot write
// the table at all) and rules out lower(): builds with the ICU extension
// replace it, and the Android SDK's sqlite3 lowercases "É" where Mar's does
// not. An index whose key is computed one way on insert and another way on
// delete stops matching its rows, and SQLite reports the file as malformed.
// trim(), char(), || and the NOCASE collation are the same everywhere. The
// characters to trim are written with char() so the statement SQLite keeps in
// sqlite_master, which `sqlite3 .schema` prints, holds no control characters.
//
// NOCASE stops comparing at a NUL byte, so two stored values that agree up to
// a NUL at the same place, and have the same length, count as one address.
// That only makes the index stricter than FoldEmail among stored values that
// hold a NUL. A value without a NUL, which every typed address is, equals a
// stored value under NOCASE exactly when FoldEmail says so.
func identityKeySQL(column string) string {
	return "trim(" + quoteIdent(column) + ", " + foldedSpaceSQL + ") COLLATE NOCASE"
}

// identityIndexName names the unique index on the folded identity column.
//
// Among the indexes of one table it cannot meet a name uniqueIndexName gives:
// right after the table's name, one goes on with "_identity_" and the other
// with "_uq_". Index names are shared by the whole database, though, so
// another table can spell the same name: the identity index of a table t_uq_x
// on email is t_uq_x_identity_email, and so is the Entity.unique index of a
// table t on a column x_identity_email. planIdentityIndexCreate therefore
// drops an index of this name on another table only when it is an identity
// index.
func identityIndexName(table, column string) string {
	return table + "_identity_" + column
}

// isIdentityIndexSQL reports whether a CREATE INDEX statement, as SQLite keeps
// it in sqlite_master, is an identity index the migrator wrote: the unique
// index called name on table, keyed on the trimmed column under NOCASE. The
// characters trimmed are not compared, so the index an earlier Mar wrote,
// which trimmed spaces alone, counts too.
func isIdentityIndexSQL(createSQL, name, table, column string) bool {
	prefix := "CREATE UNIQUE INDEX " + quoteIdent(name) + " ON " + quoteIdent(table) +
		" (trim(" + quoteIdent(column)
	return strings.HasPrefix(createSQL, prefix) && strings.HasSuffix(createSQL, ") COLLATE NOCASE)")
}

// identityIndexSQL is the CREATE statement for that index, written the way
// SQLite stores it in sqlite_master, so the migrator can tell an index that is
// in place from one that was changed by hand or moved by a table rename.
func identityIndexSQL(table, column string) string {
	return "CREATE UNIQUE INDEX " + quoteIdent(identityIndexName(table, column)) +
		" ON " + quoteIdent(table) + " (" + identityKeySQL(column) + ")"
}

// lookupIdentitySQL finds the rows whose identity column holds a folded
// address. LIMIT 2, not 1: a second row means the index is missing, and the
// caller refuses rather than choose.
func lookupIdentitySQL(table, idColumn, identityColumn string) string {
	return "SELECT " + quoteIdent(idColumn) + " FROM " + quoteIdent(table) +
		" WHERE " + identityKeySQL(identityColumn) + " = ? LIMIT 2"
}

// holdsIdentitySQL asks whether the row with an id holds a folded address.
func holdsIdentitySQL(table, idColumn, identityColumn string) string {
	return "SELECT 1 FROM " + quoteIdent(table) +
		" WHERE " + quoteIdent(idColumn) + " = ? AND " + identityKeySQL(identityColumn) + " = ?"
}

// errSharedIdentity is LookupUserID's answer when more than one row holds the
// address. Sign-in refuses: no row is more entitled to it than another.
var errSharedIdentity = errors.New("more than one row holds this sign-in address")

// authIdentity is the table and column the sign-in identity lives in.
type authIdentity struct {
	table, column string
}

// currentAuthIdentity reads it from the program's `Auth.config`. Zero when the
// program has no auth, or when the column cannot be determined. known says
// that the column is the one `identify` reads, or that there is no auth: it is
// false when the column is identifyColumn's guess or there is none, which the
// boot refuses separately (CheckAuthIdentity). Then which identity index is
// the current one is not known either.
func currentAuthIdentity() (id authIdentity, known bool) {
	a := CurrentAuth()
	if a == nil {
		return authIdentity{}, true
	}
	col, err := identifyColumn(*a)
	if err != nil {
		return authIdentity{}, false
	}
	_, projected := projectedIdentityColumn(*a)
	return authIdentity{table: a.Entity.Table, column: col}, projected
}

// staleIdentityIndexes lists the identity indexes the migrator made on ent's
// table for a column that is not the sign-in column: the one left when
// `identify` moved to another column or the Auth entity to another table, or
// when the program stopped using Auth. Such an index keeps refusing a case
// variant of an address in a column sign-in does not read.
//
// Only indexes named and written as identityIndexSQL writes them are listed,
// so an index the app made by hand is never one. Nothing is listed when the
// identity is not known (currentAuthIdentity): then any of them could be the
// current one.
func (m *Migrator) staleIdentityIndexes(ent VEntity) ([]string, error) {
	if !m.identityKnown {
		return nil, nil
	}
	rows, err := m.db.Query(
		`SELECT name, coalesce(sql, '') FROM sqlite_master WHERE type = 'index' AND tbl_name = ? ORDER BY name`,
		ent.Table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prefix := ent.Table + "_identity_"
	var stale []string
	for rows.Next() {
		var name, createSQL string
		if err := rows.Scan(&name, &createSQL); err != nil {
			return nil, err
		}
		col, ok := strings.CutPrefix(name, prefix)
		if !ok || (m.identity.table == ent.Table && col == m.identity.column) {
			continue
		}
		if isIdentityIndexSQL(createSQL, name, ent.Table, col) {
			stale = append(stale, name)
		}
	}
	return stale, rows.Err()
}

// planIdentityIndex keeps the unique index on the folded identity column in
// place on the Auth entity's table, and drops the indexes on ent's table that
// it replaces.
//
// replaced says that an earlier step of this plan drops and recreates the
// table, which takes its indexes with it. rowsToCheck says that the table
// already holds rows in the identity column, which have to be checked for
// addresses that fold together before the index can exist. stale is what
// staleIdentityIndexes listed for the table.
//
// Nothing is emitted when the index is already there as identityIndexSQL
// writes it, so a boot does no work and records nothing. An identity index of
// that name on another table (left on `users_old` by the rebuild the migrator
// prints) or one with another definition (written by an earlier Mar, or
// changed by hand) is dropped first: dropping an index loses no data, and
// CREATE INDEX IF NOT EXISTS would keep the wrong one. An index of that name
// on another table that is not an identity index belongs to that table, and
// the boot stops instead.
//
// Two kinds of index are dropped once the identity index is in place, each in
// a step of its own, so the run reports it: the stale identity indexes, and
// the byte-wise unique index on the identity column alone that the migrator
// added to the Auth entity before the identity index existed
// (replacedUniqueIndex). The identity index refuses every address that one
// refuses. A blocked identity index drops neither, and planLocked moves every
// drop to the end of the plan, so a run that stops on a block anywhere has
// dropped none of them.
func (m *Migrator) planIdentityIndex(ent VEntity, replaced, rowsToCheck bool, stale []string) ([]MigrationStep, error) {
	var steps []MigrationStep
	byteWise := ""
	if m.identity.table == ent.Table && m.identity.column != "" {
		col := m.identity.column
		create, blocked, err := m.planIdentityIndexCreate(ent, col, replaced, rowsToCheck)
		if err != nil {
			return nil, err
		}
		if blocked != nil {
			return []MigrationStep{*blocked}, nil
		}
		if create != nil {
			steps = append(steps, *create)
		}
		if !replaced {
			if byteWise, err = m.replacedUniqueIndex(ent, col); err != nil {
				return nil, err
			}
		}
	}
	if replaced {
		return steps, nil
	}
	for _, name := range stale {
		col := strings.TrimPrefix(name, ent.Table+"_identity_")
		steps = append(steps, MigrationStep{
			Kind:        StepDropIndex,
			Table:       ent.Table,
			Column:      name,
			SQL:         "DROP INDEX " + quoteIdent(name),
			Description: fmt.Sprintf("drop index %s on %s(%s): %s is not the sign-in column", name, ent.Table, col, col),
		})
	}
	if byteWise != "" {
		steps = append(steps, MigrationStep{
			Kind:   StepDropIndex,
			Table:  ent.Table,
			Column: byteWise,
			SQL:    "DROP INDEX " + quoteIdent(byteWise),
			Description: fmt.Sprintf("drop index %s on %s(%s): the sign-in index %s refuses every address it refuses",
				byteWise, ent.Table, m.identity.column, identityIndexName(ent.Table, m.identity.column)),
		})
	}
	return steps, nil
}

// planIdentityIndexCreate is the step that creates the identity index on col,
// nil when it is in place, or the step that blocks the boot instead.
func (m *Migrator) planIdentityIndexCreate(
	ent VEntity, col string, replaced, rowsToCheck bool,
) (create, blocked *MigrationStep, err error) {
	name := identityIndexName(ent.Table, col)
	want := identityIndexSQL(ent.Table, col)

	var onTable, have string
	err = m.db.QueryRow(
		`SELECT tbl_name, coalesce(sql, '') FROM sqlite_master WHERE type = 'index' AND name = ?`, name,
	).Scan(&onTable, &have)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	if found && onTable != ent.Table && !isIdentityIndexSQL(have, name, onTable, col) {
		return nil, &MigrationStep{
			Kind:        StepBlocked,
			Table:       ent.Table,
			Column:      col,
			Description: fmt.Sprintf("blocked: the index name %s is taken on %s", name, onTable),
			Error:       identityNameTakenError(ent.Table, col, name, onTable),
		}, nil
	}
	if found && onTable == ent.Table && have == want && !replaced {
		return nil, nil, nil
	}
	if rowsToCheck {
		clashes, err := m.identityClashes(ent, col)
		if err != nil {
			return nil, nil, err
		}
		if len(clashes) > 0 {
			return nil, &MigrationStep{
				Kind:        StepBlocked,
				Table:       ent.Table,
				Column:      col,
				Description: fmt.Sprintf("blocked: rows of %s share a sign-in address in %s", ent.Table, col),
				Error:       identityClashError(ent, col, clashes),
			}, nil
		}
	}
	var stmts []string
	if found && !(onTable == ent.Table && replaced) {
		stmts = append(stmts, "DROP INDEX "+quoteIdent(name))
	}
	stmts = append(stmts, want)
	step := MigrationStep{
		Kind:   StepCreateIdentityIndex,
		Table:  ent.Table,
		Column: col,
		Description: fmt.Sprintf(
			"create unique index %s on %s(%s), ignoring case and surrounding whitespace",
			name, ent.Table, col),
	}
	if len(stmts) == 1 {
		step.SQL = stmts[0]
	} else {
		step.SQLs = stmts
	}
	return &step, nil, nil
}

// replacedUniqueIndex names the byte-wise unique index on the identity column
// alone, when the table has one the app does not declare, and is "" otherwise.
// It is the index the migrator gave the Auth entity's identity column before
// the identity index existed, under the name an `Entity.unique` on that column
// gets: a plain UNIQUE index on the one column, not partial. One the app
// declares in `uniques` stays: the app asked for it.
func (m *Migrator) replacedUniqueIndex(ent VEntity, col string) (string, error) {
	for _, cols := range ent.UniqueIndexes {
		if len(cols) == 1 && cols[0] == col {
			return "", nil
		}
	}
	name := uniqueIndexName(ent.Table, []string{col})
	var unique, partial int
	var origin string
	err := m.db.QueryRow(
		`SELECT "unique", origin, partial FROM pragma_index_list(?) WHERE name = ?`, ent.Table, name,
	).Scan(&unique, &origin, &partial)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if unique != 1 || origin != "c" || partial != 0 {
		return "", nil
	}
	rows, err := m.db.Query(`SELECT name FROM pragma_index_info(?)`, name)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key sql.NullString
		if err := rows.Scan(&key); err != nil {
			return "", err
		}
		keys = append(keys, key.String)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(keys) != 1 || keys[0] != col {
		return "", nil
	}
	return name, nil
}

// identityNameTakenError is the boot refusal for an identity index whose name
// another table's index already holds. Index names are shared by the whole
// database, and that index is the other table's, so the operator decides what
// becomes of it.
//
// Only dropping that index frees the name: SQLite keeps an index's name
// through ALTER TABLE RENAME and RENAME COLUMN. When an `Entity.unique`
// declares it, the unique has to leave the entity first, since the two
// indexes cannot both have the name.
func identityNameTakenError(table, col, name, onTable string) error {
	nl := "\n"
	return &BlockedMigrationError{
		Summary: fmt.Sprintf(
			"migration blocked for entity `%s`: the name of its sign-in index, `%s`, is taken by an index on `%s`",
			table, name, onTable),
		Hint: "Sign-in needs a unique index named `" + name + "` on `" + table + "`(`" + col + "`)." + nl +
			"Index names are shared by the whole database, so drop the index on `" + onTable + "`, and create" + nl +
			"it again under another name if you still want it:" + nl + nl +
			"    DROP INDEX " + quoteIdent(name) + ";" + nl + nl +
			"If an `Entity.unique` on `" + onTable + "` declares it, remove that unique from the entity first." + nl +
			"Renaming the table or the column keeps the name of its index." + nl + nl +
			"Then restart.",
	}
}

// identityClash is one row whose address folds to the same one as another
// row's. Rows of one address share a group number.
type identityClash struct {
	group int64
	id    int64
	value string
}

// identityRowID is the expression that names a row of the entity in the
// clash report: its serial column, which Auth requires, else the rowid.
func identityRowID(ent VEntity) (expr, label string) {
	for _, f := range ent.Fields {
		if f.Serial {
			return quoteIdent(f.Name), f.Name
		}
	}
	return "rowid", "rowid"
}

// identityClashes lists every row whose identity folds to the same address as
// another row's, grouped by that address, by the SQL rule the index applies.
func (m *Migrator) identityClashes(ent VEntity, col string) ([]identityClash, error) {
	idExpr, _ := identityRowID(ent)
	key := identityKeySQL(col)
	rows, err := m.db.Query(
		"SELECT g, id, v FROM (SELECT " + idExpr + " AS id, " + quoteIdent(col) + " AS v, " +
			"count(*) OVER (PARTITION BY " + key + ") AS n, " +
			"dense_rank() OVER (ORDER BY " + key + ") AS g " +
			"FROM " + quoteIdent(ent.Table) + " WHERE " + quoteIdent(col) + " IS NOT NULL) " +
			"WHERE n > 1 ORDER BY g, id")
	if err != nil {
		return nil, fmt.Errorf("check %s.%s for shared sign-in addresses: %w", ent.Table, col, err)
	}
	defer rows.Close()
	var out []identityClash
	for rows.Next() {
		var c identityClash
		var v sql.NullString
		if err := rows.Scan(&c.group, &c.id, &v); err != nil {
			return nil, err
		}
		c.value = v.String
		out = append(out, c)
	}
	return out, rows.Err()
}

// identityClashShown caps the rows the clash report prints. The query that
// lists them all goes with it.
const identityClashShown = 20

// identityClashError is the boot refusal for a table whose rows already share
// sign-in addresses. Which row an address belongs to is the operator's call,
// so the migrator lists them and says what to run, the way it does for every
// change it will not make on its own.
//
// The SQL it prints quotes every name, so it runs as written even when the
// table or a column is named like an SQL keyword.
func identityClashError(ent VEntity, col string, clashes []identityClash) error {
	idExpr, idLabel := identityRowID(ent)
	table := ent.Table
	qTable, qCol, key := quoteIdent(table), quoteIdent(col), identityKeySQL(col)
	nl := "\n"
	var list strings.Builder
	for i, c := range clashes {
		if i == identityClashShown {
			more := "    and 1 more row"
			if left := len(clashes) - i; left > 1 {
				more = fmt.Sprintf("    and %d more rows", left)
			}
			list.WriteString(nl + more + nl)
			break
		}
		if i > 0 && c.group != clashes[i-1].group {
			list.WriteString(nl)
		}
		list.WriteString(fmt.Sprintf("    %s %d: %s", idLabel, c.id, strconv.Quote(c.value)) + nl)
	}
	listAll := ""
	if len(clashes) > identityClashShown {
		listAll = nl + "To list them all:" + nl + nl +
			"    SELECT " + idExpr + ", " + qCol + " FROM " + qTable +
			" WHERE " + key + " IN (SELECT " + key + " FROM " + qTable +
			" GROUP BY 1 HAVING count(*) > 1) ORDER BY " + key + ", " + idExpr + ";" + nl
	}
	return &BlockedMigrationError{
		Summary: fmt.Sprintf(
			"migration blocked for entity `%s`: rows hold the same sign-in address in `%s`",
			table, col),
		Hint: "Sign-in reads `" + col + "` without case and without the whitespace around it, so each group" + nl +
			"below is one address, and only one row of a group can be the account that signs in:" + nl + nl +
			list.String() + listAll + nl +
			"Keep one row for each address. Give the others another address, or delete them:" + nl + nl +
			"    UPDATE " + qTable + " SET " + qCol + " = '<address>' WHERE " + idExpr + " = <" + idLabel + ">;" + nl +
			"    DELETE FROM " + qTable + " WHERE " + idExpr + " = <" + idLabel + ">;" + nl + nl +
			"Then restart.",
	}
}
