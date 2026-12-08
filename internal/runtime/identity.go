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
// sign-in: the spaces around it are ignored, and the ASCII letters A to Z
// match their lowercase forms. Nothing else is folded.
//
// It is exactly what SQLite does to identityKeySQL: trim() removes spaces
// (U+0020) and nothing else, and the NOCASE collation folds A to Z and nothing
// else. A wider fold would let one row reach another's sign-in while the index
// keeps the two apart: Go's strings.ToLower turns the Kelvin sign U+212A into
// "k", so a stored "\u212Aim@x.com" would answer the sign-in of kim@x.com.
// Addresses typed at sign-in are ASCII (project.IsValidEmail checks the folded
// address before anything is looked up or sent), so the narrow rule turns no
// valid address away.
func FoldEmail(s string) string {
	s = strings.Trim(s, " ")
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
// trim() and the NOCASE collation are the same everywhere.
//
// NOCASE stops comparing at a NUL byte, so two stored values that agree up to
// a NUL at the same place, and have the same length, count as one address.
// That only makes the index stricter than FoldEmail among stored values that
// hold a NUL. A value without a NUL, which every typed address is, equals a
// stored value under NOCASE exactly when FoldEmail says so.
func identityKeySQL(column string) string {
	return "trim(" + quoteIdent(column) + ") COLLATE NOCASE"
}

// identityIndexName names the unique index on the folded identity column.
// It cannot meet a name uniqueIndexName gives, which always holds "_uq_".
func identityIndexName(table, column string) string {
	return table + "_identity_" + column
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

// errSharedIdentity is LookupUserID's answer when more than one row holds the
// address. Sign-in refuses: no row is more entitled to it than another.
var errSharedIdentity = errors.New("more than one row holds this sign-in address")

// authIdentity is the table and column the sign-in identity lives in.
type authIdentity struct {
	table, column string
}

// currentAuthIdentity reads it from the program's `Auth.config`. Zero when the
// program has no auth, or when the column cannot be determined (the boot
// refuses that case separately, in CheckAuthIdentity).
func currentAuthIdentity() authIdentity {
	a := CurrentAuth()
	if a == nil {
		return authIdentity{}
	}
	col, err := identifyColumn(*a)
	if err != nil {
		return authIdentity{}
	}
	return authIdentity{table: a.Entity.Table, column: col}
}

// planIdentityIndex keeps the unique index on the folded identity column in
// place on the Auth entity's table.
//
// replaced says that an earlier step of this plan drops and recreates the
// table, which takes its indexes with it. rowsToCheck says that the table
// already holds rows in the identity column, which have to be checked for
// addresses that fold together before the index can exist.
//
// Nothing is emitted when the index is already there as identityIndexSQL
// writes it, so a boot does no work and records nothing. An index of that name
// on another table (left on `users_old` by the rebuild the migrator prints) or
// with another definition is dropped first: dropping an index loses no data,
// and CREATE INDEX IF NOT EXISTS would keep the wrong one.
func (m *Migrator) planIdentityIndex(ent VEntity, replaced, rowsToCheck bool) ([]MigrationStep, error) {
	if m.identity.table != ent.Table || m.identity.column == "" {
		return nil, nil
	}
	col := m.identity.column
	name := identityIndexName(ent.Table, col)
	want := identityIndexSQL(ent.Table, col)

	var onTable, have string
	err := m.db.QueryRow(
		`SELECT tbl_name, coalesce(sql, '') FROM sqlite_master WHERE type = 'index' AND name = ?`, name,
	).Scan(&onTable, &have)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if found && onTable == ent.Table && have == want && !replaced {
		return nil, nil
	}

	if rowsToCheck {
		clashes, err := m.identityClashes(ent, col)
		if err != nil {
			return nil, err
		}
		if len(clashes) > 0 {
			return []MigrationStep{{
				Kind:        StepBlocked,
				Table:       ent.Table,
				Column:      col,
				Description: fmt.Sprintf("blocked: rows of %s share a sign-in address in %s", ent.Table, col),
				Error:       identityClashError(ent, col, clashes),
			}}, nil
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
			"create unique index %s on %s(%s), ignoring case and surrounding spaces",
			name, ent.Table, col),
	}
	if len(stmts) == 1 {
		step.SQL = stmts[0]
	} else {
		step.SQLs = stmts
	}
	return []MigrationStep{step}, nil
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
		Hint: "Sign-in reads `" + col + "` without case and without the spaces around it, so each group" + nl +
			"below is one address, and only one row of a group can be the account that signs in:" + nl + nl +
			list.String() + listAll + nl +
			"Keep one row for each address. Give the others another address, or delete them:" + nl + nl +
			"    UPDATE " + qTable + " SET " + qCol + " = '<address>' WHERE " + idExpr + " = <" + idLabel + ">;" + nl +
			"    DELETE FROM " + qTable + " WHERE " + idExpr + " = <" + idLabel + ">;" + nl + nl +
			"Then restart.",
	}
}
