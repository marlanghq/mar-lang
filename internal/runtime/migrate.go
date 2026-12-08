// Schema migrator: see docs/migrations.md for the full spec.
//
// The migrator runs on every server boot (and every `mar dev`
// hot-reload), takes the list of registered entities, and brings the
// live SQLite schema in line with what the code declares. Forward-only,
// safe-by-default, blocks unsafe changes with copy-pasteable manual
// SQL hints.
//
// Three rough phases per Run():
//
//  1. Lock the database for the duration. SQLite serializes writers
//     anyway via BEGIN IMMEDIATE; we layer on top with a small retry
//     loop so concurrent boots (zero-downtime deploys) don't fail
//     loudly when the lock is briefly held.
//  2. Ensure the audit table (_mar_schema_migrations) exists.
//  3. For each entity: read the live schema with PRAGMA table_info,
//     diff against the declaration, apply safe changes, block unsafe
//     ones with helpful errors. Every applied statement gets recorded
//     in the audit table.
//
// The same diff machinery powers `mar migrate plan` (read-only) and
// the boot-time apply path. Plan walks the diff and returns
// MigrationStep values; Run iterates the steps and executes.

package runtime

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"mar/internal/clio"
)

// BlockedMigrationError is the structured error type the migrator
// returns for unsafe schema changes. It splits the message into a
// one-line `Summary` and a multi-line `Hint` so the CLI can render
// them as the standard `Error:` (red) + `Hint:` (yellow) blocks
// (see cmd/mar/color.go: fprintError / fprintHint).
//
// The Error() method falls back to the bundled `Summary\n\nHint`
// shape so callers that just stringify the error still get a
// readable message: useful for tests, logging, and the SSE
// compile-error channel.
type BlockedMigrationError struct {
	Summary string // one-line headline (e.g. "migration blocked for entity tasks: ...")
	Hint    string // multi-line body: root cause + remediation SQL + closing note
}

func (e *BlockedMigrationError) Error() string {
	if e.Hint == "" {
		return e.Summary
	}
	return e.Summary + "\n\n" + e.Hint
}

// MigrationStepKind classifies what a planned migration would do.
// Used both for execution dispatch and for human-readable output.
type MigrationStepKind int

const (
	StepCreateTable MigrationStepKind = iota
	StepAddColumn
	StepRecreateEmpty // drop+recreate when nullability changed and table is empty
	StepNoteOrphanTable
	StepBlocked // unsafe, has a non-nil Error
	// StepCreateUniqueIndex: a `CREATE UNIQUE INDEX IF NOT EXISTS`
	// for a unique constraint declared via `Entity.unique`. Emitted
	// after the table itself is present (so column references in the
	// index resolve). Idempotent: re-running the migrator against a
	// DB that already has the index is a no-op.
	StepCreateUniqueIndex
	// StepRestateColumn: the stored numbers stay where they are and are
	// multiplied so they keep meaning the same amount, after a change the
	// storage type cannot show — today, a Decimal scale. See
	// migrate_declared.go.
	StepRestateColumn
	// StepChangeEnumSet: the constructors an `Entity.enum` column accepts,
	// changed in the CHECK where the table is defined. The rows are not
	// touched. See migrate_enum.go.
	StepChangeEnumSet
	// StepCreateIdentityIndex: the unique index on the Auth entity's
	// identity column, folded the way sign-in folds an address. Emitted
	// only when the index is missing or not as the migrator writes it.
	// See identity.go.
	StepCreateIdentityIndex
	// StepDropIndex: an index the sign-in identity index makes redundant,
	// dropped once that index is in place, at the end of the plan. Column
	// holds the index's name. See planIdentityIndex.
	StepDropIndex
)

// MigrationStep is one item in the diff plan.
type MigrationStep struct {
	Kind MigrationStepKind

	// Table is always set; identifies which entity table this affects.
	Table string

	// Column is set for AddColumn steps; identifies the new column.
	Column string

	// SQL is the statement that would (or did) execute. Empty for
	// blocked or note-only steps, and empty when a step carries SQLs
	// instead.
	SQL string

	// SQLs is a step that takes more than one statement, run as one
	// transaction. It exists because the obvious spelling does not work:
	// handing "BEGIN; ...; COMMIT" to a single db.Exec does NOT roll back
	// on the driver we ship — a rebuild whose CREATE failed left the DROP
	// committed and the table simply gone, with later writes going through
	// as if nothing had happened. A migration is the one place where half
	// of something is worse than none of it.
	SQLs []string

	// run is a step whose statements depend on the table as it is when the
	// step applies, which can differ from the table the plan read: an
	// earlier step of the same run may have changed it. applyStep calls it
	// inside the step's transaction, in place of SQL/SQLs, and records the
	// statements it returns.
	run func(tx *sql.Tx) ([]string, error)

	// Remember lists the fields whose declared type this step makes true of
	// the table. applyStep writes them to the declared-type catalog inside
	// the step's own transaction, so the catalog never disagrees with a
	// step that committed: a run can stop at a later step, and the next one
	// must not restate the same column again.
	Remember []EntityField

	// Description is a one-line human summary used in plan/status output
	// and in the audit table's `migration_kind` column. Stable:
	// downstream code grepping the audit log can rely on the format.
	Description string

	// Error is set when Kind == StepBlocked. The error message is the
	// long-form, copy-pasteable hint.
	Error error
}

// migrationKind returns the audit-table key for the step. Stable
// across releases so log greps remain valid.
func (s MigrationStep) migrationKind() string {
	switch s.Kind {
	case StepCreateTable:
		return "create_table"
	case StepAddColumn:
		return "add_column_" + s.Column
	case StepRecreateEmpty:
		return "recreate_empty_table"
	case StepNoteOrphanTable:
		return "orphan_table"
	case StepCreateUniqueIndex:
		// Column carries the underscore-joined column list (set by
		// planUniqueIndexes); using it as the audit suffix means
		// audit log greps can distinguish indexes on the same table.
		return "create_unique_index_" + s.Column
	case StepChangeEnumSet:
		return "change_enum_set_" + s.Column
	case StepCreateIdentityIndex:
		return "create_identity_index_" + s.Column
	case StepDropIndex:
		return "drop_index_" + s.Column
	}
	return "unknown"
}

// Migrator applies pending schema migrations to a SQLite database.
//
// Constructed with a connection + the entities to migrate; Run() is
// the apply path, Plan() is the read-only diff. Both are idempotent.
type Migrator struct {
	db       *sql.DB
	entities []VEntity

	// identity is the Auth entity's sign-in column, which gets a UNIQUE
	// index on its folded form whether or not the app declares one
	// (planIdentityIndex). Two request-code calls for a new address would
	// otherwise both miss in EnsureUser and both insert; with the index the
	// second insert fails. See docs/security-audit-2026-07-15.md #11. The
	// index folds the address the way sign-in does, so a write that gives a
	// row an address that already signs in to another row fails too.
	identity authIdentity
	// identityKnown is false when the program has an `Auth.config` whose
	// `identify` does not name the column (currentAuthIdentity). Then no
	// identity index is dropped as stale (staleIdentityIndexes).
	identityKnown bool
}

// NewMigrator builds a migrator over the given entities. Order matters
// only for deterministic output: actual execution is independent
// per-table.
func NewMigrator(db *sql.DB, entities []VEntity) *Migrator {
	identity, known := currentAuthIdentity()
	return &Migrator{db: db, entities: entities, identity: identity, identityKnown: known}
}

// RunBootMigrations is the top-level entry point invoked by `mar dev`
// after `main` has run (registering all entities) and before the
// HTTP listener accepts traffic. Plus on each hot-reload.
//
// Returns silently when:
//   - no DB is configured (dbPath empty): the project doesn't use Repo;
//   - no entities are registered: same situation, just from the
//     other side of the lookup;
//   - everything is up-to-date (no changes to apply).
//
// On changes, prints a one-line summary plus per-step lines for
// applied migrations and per-orphan-table notes. On block, returns
// the formatted error so the caller can `log.Fatalf` (boot path) or
// surface in the dev banner (hot-reload path).
func RunBootMigrations() error {
	entities := RegisteredEntities()
	if len(entities) == 0 {
		return nil
	}
	if currentDBPath() == "" {
		// No DB configured but entities exist: that's a user bug.
		// Surface it loud rather than letting Repo.* fail later
		// with the cryptic "no database configured" message.
		return fmt.Errorf(
			"%d entity declaration(s) found but no database configured (set `database.path` in mar.json)",
			len(entities))
	}
	db, err := getDB()
	if err != nil {
		return err
	}
	m := NewMigrator(db, entities)
	summary, err := m.Run()
	if err != nil {
		return err
	}
	// Tell the request path it has nothing left to do. Without this the boot
	// pass migrated every entity and then the first request to touch each
	// table planned the whole diff again — the cache the comment on
	// ensureMigrated described was never actually filled by anyone.
	for _, e := range entities {
		markMigrated(e.Table)
	}
	if summary.HasChanges() || len(summary.Notes) > 0 {
		printRunSummary(summary)
	}
	return nil
}

// printRunSummary writes the boot-time migration log.
//
// Two shapes, same as the dev banner (internal/jsserve/banner.go):
//
//   - Non-TTY (CI / piped logs): the grep-stable `[migrate] ...` lines,
//     no colors or blanks, so tooling can match them.
//
//   - TTY (interactive `mar dev`): the house style from
//     docs/cli-style.md §1/§3: a leading blank to separate from prior
//     output, a bold "Migrations" header with a dim summary, and dim,
//     indented detail lines.
func printRunSummary(s RunSummary) {
	if !migrateStderrTTY() {
		if len(s.Applied) > 0 {
			fmt.Fprintf(os.Stderr, "[migrate] applied %d change(s) in %s\n",
				len(s.Applied), s.Elapsed.Round(time.Millisecond))
			for _, step := range s.Applied {
				fmt.Fprintf(os.Stderr, "[migrate]   %s\n", step.Description)
			}
		}
		for _, note := range s.Notes {
			fmt.Fprintf(os.Stderr, "[migrate] %s\n", note)
		}
		return
	}

	dim := migrateWrapANSI("\x1b[38;5;245m")
	bold := migrateWrapANSI("\x1b[1m")

	// Leading blank: separates the block from preceding boot output,
	// skipped if the previous block already ended with one.
	if clio.WantLeadingBlank() {
		fmt.Fprintln(os.Stderr)
	}
	if len(s.Applied) > 0 {
		fmt.Fprintf(os.Stderr, "  %s  %s\n",
			bold("Migrations"),
			dim(fmt.Sprintf("applied %s in %s",
				pluralizeChanges(len(s.Applied)),
				s.Elapsed.Round(time.Millisecond))))
		for _, step := range s.Applied {
			fmt.Fprintf(os.Stderr, "    %s %s\n", dim("•"), step.Description)
		}
	}
	for _, note := range s.Notes {
		fmt.Fprintf(os.Stderr, "  %s\n", dim(note))
	}
	// Tight ending: let the next block (the dev banner) emit its own
	// leading blank rather than us trailing one here.
	clio.ClearTrailingBlank()
}

// pluralizeChanges renders "1 change" / "N changes".
func pluralizeChanges(n int) string {
	if n == 1 {
		return "1 change"
	}
	return fmt.Sprintf("%d changes", n)
}

// migrateStderrTTY reports whether stderr is an interactive terminal
// (so colors are safe). Honors NO_COLOR. Mirrors the stdout check in
// internal/jsserve/banner.go.
func migrateStderrTTY() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stderr.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

// migrateWrapANSI wraps a string in the given SGR prefix + reset.
func migrateWrapANSI(prefix string) func(string) string {
	return func(s string) string { return prefix + s + "\x1b[0m" }
}

// Run applies every pending migration. Returns a summary of applied
// steps so the caller can format the boot-time log line.
//
// Wraps the diff loop in a SQLite-busy retry: 3 attempts at 100ms /
// 500ms / 2s. The retry only triggers on the initial lock attempt:
// once we're past the audit-table bootstrap, individual ALTER
// statements that hit BUSY would already be unusual and surface
// directly as errors.
func (m *Migrator) Run() (RunSummary, error) {
	if err := m.acquireWithRetry(); err != nil {
		return RunSummary{}, err
	}

	if err := m.ensureMigrationMetaTable(); err != nil {
		return RunSummary{}, fmt.Errorf("create _mar_schema_migrations: %w", err)
	}

	plan, err := m.planLocked()
	if err != nil {
		return RunSummary{}, err
	}

	start := time.Now()
	var applied []MigrationStep
	var notes []string
	for _, step := range plan {
		switch step.Kind {
		case StepBlocked:
			return RunSummary{}, step.Error
		case StepNoteOrphanTable:
			notes = append(notes, step.Description)
		default:
			if err := m.applyStep(step); err != nil {
				return RunSummary{}, err
			}
			applied = append(applied, step)
		}
	}
	// The catalog says what the numbers in each column MEAN. A step that
	// gives a column its type has already written it, in its own
	// transaction (see applyStep), so a run that stopped above left the
	// catalog true of every step that committed. What is left is adopting
	// the columns the catalog has never seen, and that waits until every
	// step has applied: before then the declaration is a claim the data has
	// not caught up with.
	for _, ent := range m.entities {
		if err := m.rememberDeclaredTypes(ent); err != nil {
			return RunSummary{}, fmt.Errorf("record declared types for %s: %w", ent.Table, err)
		}
	}

	return RunSummary{
		Applied: applied,
		Notes:   notes,
		Elapsed: time.Since(start),
	}, nil
}

// applyStep runs one step and records it, as one transaction.
//
// The audit row and the declared types the step establishes go inside the
// transaction with the DDL they describe, not after it: a crash or a later
// failure between the two would leave the ledger claiming a migration that
// did not happen, or the catalog describing data the step already changed,
// and the next boot would trust either.
func (m *Migrator) applyStep(step MigrationStep) error {
	stmts := step.SQLs
	if len(stmts) == 0 {
		stmts = []string{step.SQL}
	}
	tx, err := m.db.Begin()
	if err != nil {
		return fmt.Errorf("migration %s on %s: begin: %w",
			step.migrationKind(), step.Table, err)
	}
	if step.run != nil {
		ran, err := step.run(tx)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s on %s failed: %w",
				step.migrationKind(), step.Table, err)
		}
		step.SQL, step.SQLs = "", ran
	} else {
		for _, stmt := range stmts {
			if strings.TrimSpace(stmt) == "" {
				continue
			}
			if _, err := tx.Exec(stmt); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("migration %s on %s failed: %w",
					step.migrationKind(), step.Table, err)
			}
		}
	}
	if err := rememberFieldsTx(tx, step.Table, step.Remember); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("record declared types for %s: %w", step.Table, err)
	}
	if err := m.recordMigrationTx(tx, step); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("audit migration %s on %s: %w",
			step.migrationKind(), step.Table, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration %s on %s: commit: %w",
			step.migrationKind(), step.Table, err)
	}
	return nil
}

// Plan computes the full diff without applying it. Returns even
// blocked steps so callers (mar migrate plan) can show the user what
// WOULD fail. The plan is stable: re-running Plan against an
// unchanged DB produces the same result.
func (m *Migrator) Plan() ([]MigrationStep, error) {
	if err := m.acquireWithRetry(); err != nil {
		return nil, err
	}
	if err := m.ensureMigrationMetaTable(); err != nil {
		return nil, fmt.Errorf("create _mar_schema_migrations: %w", err)
	}
	return m.planLocked()
}

// RunSummary is the result of an apply operation. Used by the boot
// path to format `[migrate] applied N changes in <duration>`.
type RunSummary struct {
	Applied []MigrationStep
	Notes   []string // orphan-table warnings, etc.
	Elapsed time.Duration
}

// HasChanges reports whether the run actually applied anything. The
// boot path uses this to silence the "no changes" log line on
// hot-reload.
func (s RunSummary) HasChanges() bool {
	return len(s.Applied) > 0
}

// ---------- Locking + retry ----------

// acquireWithRetry pings the DB up to three times, waiting on busy.
// Cheap call (SELECT 1); the real lock is taken inside each statement
// that mutates schema. The point here is to fail fast with a useful
// error if the file is unreadable, vs. fail loudly later.
//
// SQLite's busy backoff happens inside individual statements anyway;
// this layer only adds the human-friendly retry log lines so the
// operator sees `[migrate] database is locked; retrying (1/3)`
// instead of a bare error.
func (m *Migrator) acquireWithRetry() error {
	const attempts = 3
	delays := []time.Duration{100 * time.Millisecond, 500 * time.Millisecond, 2 * time.Second}
	dbPath := currentDBPath()
	for i := 0; i < attempts; i++ {
		err := m.db.Ping()
		if err == nil {
			// Probe a write lock with a no-op transaction. If
			// another process is holding the writer lock, we'll
			// see it here and can retry instead of failing
			// inside the audit-table bootstrap.
			tx, err := m.db.Begin()
			if err == nil {
				_ = tx.Rollback()
				return nil
			}
			if !isSqliteBusy(err) {
				return err
			}
		} else if !isSqliteBusy(err) {
			return err
		}
		fmt.Fprintf(os.Stderr, "[migrate] database %s is locked; retrying (%d/%d)\n",
			displayPath(dbPath), i+1, attempts)
		time.Sleep(delays[i])
	}
	return errors.New(formatLockedFinal(dbPath))
}

// formatLockedFinal builds the multi-line "FATAL: locked after retries"
// message documented in docs/migrations.md.
func formatLockedFinal(dbPath string) string {
	return fmt.Sprintf(`[migrate] FATAL: %s locked after 3 retries (~6500ms total)

  Most likely causes:
    - A sqlite3 CLI session is holding the lock (check open terminals)
    - A backup tool or external script is reading the file
    - Filesystem issue (NFS, disk full, sync tool)
    - Another mar instance has a slow-running migration (uncommon
      for ALTER COLUMN; possible for CREATE INDEX on large tables)

  Investigate with: lsof %s`, displayPath(dbPath), displayPath(dbPath))
}

func isSqliteBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	// modernc/sqlite returns "SQLITE_BUSY: database is locked (5)" or
	// similar; match by substring.
	return strings.Contains(msg, "SQLITE_BUSY") ||
		strings.Contains(msg, "database is locked")
}

// ---------- Audit ----------

func (m *Migrator) ensureMigrationMetaTable() error {
	// The declared-type catalog is part of the same bookkeeping: both
	// answer "what has already happened to this database".
	if err := m.ensureDeclaredTypeCatalog(); err != nil {
		return err
	}
	_, err := m.db.Exec(`
		CREATE TABLE IF NOT EXISTS _mar_schema_migrations (
			id              INTEGER PRIMARY KEY AUTOINCREMENT,
			table_name      TEXT    NOT NULL,
			migration_kind  TEXT    NOT NULL,
			sql_text        TEXT    NOT NULL,
			applied_at      INTEGER NOT NULL
		)
	`)
	return err
}

// recordMigrationTx is the same row, written inside the transaction that
// carries the step's own statements. See applyStep.
func (m *Migrator) recordMigrationTx(tx *sql.Tx, step MigrationStep) error {
	_, err := tx.Exec(
		`INSERT INTO _mar_schema_migrations (table_name, migration_kind, sql_text, applied_at) VALUES (?, ?, ?, ?)`,
		step.Table, step.migrationKind(), step.recordedSQL(), time.Now().UnixMilli(),
	)
	return err
}

// recordedSQL is what the audit row shows: one statement as itself, several
// joined the way an operator would paste them back.
func (s MigrationStep) recordedSQL() string {
	return strings.Join(s.Statements(), "; ")
}

// Statements lists the SQL the step runs, in order: SQLs when it has them,
// else SQL, and none for a blocked or note-only step. A step whose statements
// depend on the table as it is when it applies lists none until it has run.
func (s MigrationStep) Statements() []string {
	if len(s.SQLs) > 0 {
		return s.SQLs
	}
	if s.SQL == "" {
		return nil
	}
	return []string{s.SQL}
}

// ---------- Diff ----------

// planLocked builds the full diff. Caller must already hold the
// migrator lock (acquireWithRetry). Read-only.
func (m *Migrator) planLocked() ([]MigrationStep, error) {
	var plan []MigrationStep

	// Track which tables we know about so we can detect orphan
	// tables (in DB but no entity) afterward.
	declared := map[string]bool{}

	// The indexes the sign-in identity index makes redundant are dropped
	// after every step of every entity. Run stops at the first block and
	// reports nothing it applied before it, so a drop planned ahead of a
	// block would change the database behind a boot that only says it
	// stopped. Placed last, a drop applies only in a run that reaches the
	// end, and that run reports it. The identity index it depends on comes
	// earlier, in its entity's steps.
	var drops []MigrationStep
	for _, ent := range m.entities {
		declared[ent.Table] = true
		steps, err := m.planEntity(ent)
		if err != nil {
			return nil, err
		}
		for _, step := range steps {
			if step.Kind == StepDropIndex {
				drops = append(drops, step)
			} else {
				plan = append(plan, step)
			}
		}
	}
	plan = append(plan, drops...)

	// Orphan-table warnings: tables in the live DB that no entity
	// declares. We deliberately ignore framework tables (_mar_*) since
	// they're managed elsewhere.
	live, err := m.liveTableNames()
	if err != nil {
		return nil, err
	}
	for _, t := range live {
		if strings.HasPrefix(t, "_mar_") || strings.HasPrefix(t, "sqlite_") {
			continue
		}
		if declared[t] {
			continue
		}
		plan = append(plan, MigrationStep{
			Kind:        StepNoteOrphanTable,
			Table:       t,
			Description: fmt.Sprintf(`table %q has no entity declaring it; keeping data intact. If no longer needed, drop with: DROP TABLE %s;`, t, t),
		})
	}
	return plan, nil
}

// planEntity computes the steps needed to align one entity's table
// with its declaration.
func (m *Migrator) planEntity(ent VEntity) ([]MigrationStep, error) {
	exists, err := m.tableExists(ent.Table)
	if err != nil {
		return nil, err
	}
	if !exists {
		steps := []MigrationStep{{
			Kind:        StepCreateTable,
			Table:       ent.Table,
			SQL:         buildCreateTableSQLNew(ent),
			Remember:    ent.Fields,
			Description: fmt.Sprintf("create table %s", ent.Table),
		}}
		// Indexes follow the CREATE TABLE so the column references
		// resolve. SQLite would error otherwise.
		steps = append(steps, planUniqueIndexes(ent)...)
		identitySteps, err := m.planIdentityIndex(ent, false, false, nil)
		if err != nil {
			return nil, err
		}
		return append(steps, identitySteps...), nil
	}

	// Existing table: read live schema and diff column-by-column.
	live, err := m.readTableInfo(ent.Table)
	if err != nil {
		return nil, err
	}
	liveByName := map[string]tableInfoRow{}
	for _, r := range live {
		liveByName[r.Name] = r
	}

	var steps []MigrationStep
	hasRows, _ := m.tableHasRows(ent.Table)
	recreating := false

	for _, f := range ent.Fields {
		row, found := liveByName[f.Name]
		if !found {
			step, err := planAddColumn(ent, f, hasRows, liveByName)
			if err != nil {
				return nil, err
			}
			steps = append(steps, step)
			continue
		}
		// Column present: assert compatible.
		if blocked := assertCompatibleColumn(ent, f, row, hasRows, liveByName); blocked != nil {
			if blocked.Kind == StepRecreateEmpty {
				steps = append(steps, *blocked)
				recreating = true
				continue
			}
			steps = append(steps, *blocked)
			return steps, nil // stop on first hard block: clear error path
		}
	}

	// The constructor set of an enum column, which the storage-type diff
	// cannot see: a TEXT column with any set is just TEXT. The old set is
	// recorded exactly in the CHECK the migrator itself wrote. A table being
	// recreated gets every declared CHECK from its new definition.
	if !recreating {
		enumSteps, err := m.planEnumSets(ent)
		if err != nil {
			return nil, err
		}
		steps = append(steps, enumSteps...)
	}

	// The sign-in identity index, planned here and appended last, after any
	// recreate above (which drops it with the table). A column this run adds
	// holds no address yet. The note on a leftover column below leaves out
	// the indexes these steps drop, so it does not tell the operator to drop
	// them again.
	var stale []string
	if !recreating {
		if stale, err = m.staleIdentityIndexes(ent); err != nil {
			return nil, err
		}
	}
	_, identityLive := liveByName[m.identity.column]
	identitySteps, err := m.planIdentityIndex(ent, recreating, hasRows && !recreating && identityLive, stale)
	if err != nil {
		return nil, err
	}
	var dropping []string
	for _, step := range identitySteps {
		if step.Kind == StepDropIndex {
			dropping = append(dropping, step.Column)
		}
	}

	// Columns the live table has and the declaration does not.
	//
	// planEntity walked the DECLARED fields and never looked at what was
	// left over, so removing a field from an entity emitted nothing at all.
	// That is fine when the leftover column can hold a row on its own, and
	// fatal when it cannot: Repo.create names only declared columns, so
	// SQLite has to supply a value for an undeclared NOT NULL column with
	// no default, and cannot. Every create then failed inside a request
	// with a constraint error naming a column the source no longer
	// mentions, on an app that booted clean.
	orphanSteps, err := m.planOrphanColumns(ent, live, dropping)
	if err != nil {
		return nil, err
	}
	steps = append(steps, orphanSteps...)

	// Changes the storage type ERASES: a Decimal scale, and Int against
	// Time. INTEGER covers all of them, so nothing in the database says
	// which one the numbers in a column are. See migrate_declared.go for
	// what that cost, measured.
	declaredSteps, err := m.planDeclaredTypeChanges(ent)
	if err != nil {
		return nil, err
	}
	steps = append(steps, declaredSteps...)

	// Unique indexes: emit unconditionally as IF NOT EXISTS. The
	// migrator doesn't track per-index drift: an index that already
	// matches is a no-op; an index that doesn't exist yet gets
	// created. A removed Entity.unique leaves the old index in the
	// DB (orphan): documented as a v1 limitation; we'd add an
	// "index drift" step later if it becomes a real problem.
	steps = append(steps, planUniqueIndexes(ent)...)

	return append(steps, identitySteps...), nil
}

// planOrphanColumns decides what to do about columns the live table has and
// the entity no longer declares.
//
// Keeping them is the existing policy for orphan TABLES, and it is right for
// the same reason: real apps accumulate legacy fields, and the migrator does
// not delete data it was not asked to delete. So a leftover column that can
// hold a row on its own is a note.
//
// A leftover column that is NOT NULL with no default cannot hold a row on its
// own, and that is a different situation: the app is already broken, it just
// does not know yet. Blocking at boot is strictly better than what happens
// today, which is a listener that opens and then fails every write with a
// SQLite constraint error from inside a request.
//
// It is a block rather than an automatic DROP COLUMN because dropping a
// column deletes what it holds for every row, forever — the only
// irreversible thing the migrator could do. The hint copies first.
//
// dropping lists indexes the same plan drops, at its end (planLocked). A note
// is printed only when the whole run applied, so its DROP INDEX list leaves
// them out; a block stops the run before they are dropped, so its script
// keeps them.
func (m *Migrator) planOrphanColumns(ent VEntity, live []tableInfoRow, dropping []string) ([]MigrationStep, error) {
	declared := map[string]bool{}
	for _, f := range ent.Fields {
		declared[f.Name] = true
	}
	var steps []MigrationStep
	for _, row := range live {
		if declared[row.Name] {
			continue
		}
		indexes, err := m.indexesOnColumn(ent.Table, row.Name)
		if err != nil {
			return nil, err
		}
		if row.NotNull == 0 || row.Default != nil {
			drop := ""
			for _, idx := range indexes {
				if !slices.Contains(dropping, idx) {
					drop += "DROP INDEX " + quoteIdent(idx) + "; "
				}
			}
			steps = append(steps, MigrationStep{
				Kind:  StepNoteOrphanTable,
				Table: ent.Table,
				Description: fmt.Sprintf(
					"column %s.%s has no field declaring it; keeping the data. If no longer needed, drop with: %sALTER TABLE %s DROP COLUMN %s;",
					ent.Table, row.Name, drop, quoteIdent(ent.Table), quoteIdent(row.Name)),
			})
			continue
		}
		steps = append(steps, MigrationStep{
			Kind:  StepBlocked,
			Table: ent.Table,
			Error: orphanRequiredColumnError(ent.Table, row.Name, indexes),
		})
		return steps, nil
	}
	return steps, nil
}

// orphanRequiredColumnError explains a column that no longer has a field and
// cannot be left alone. The script copies the column to a side table before
// it drops the column, so following it verbatim never loses the column's
// contents. The indexes it drops first hold nothing the table does not.
func orphanRequiredColumnError(table, column string, indexes []string) error {
	keep := table + "_" + column + "_kept"
	nl := "\n"
	var script strings.Builder
	for _, idx := range indexes {
		// DROP COLUMN refuses while an index still mentions the column.
		script.WriteString("    DROP INDEX " + quoteIdent(idx) + ";" + nl)
	}
	script.WriteString("    CREATE TABLE " + quoteIdent(keep) + " AS SELECT rowid, " +
		quoteIdent(column) + " FROM " + quoteIdent(table) + ";" + nl)
	script.WriteString("    ALTER TABLE " + quoteIdent(table) + " DROP COLUMN " + quoteIdent(column) + ";" + nl)
	return &BlockedMigrationError{
		Summary: fmt.Sprintf(
			"migration blocked for entity `%s`: the table still has a required column `%s` that no field declares",
			table, column),
		Hint: "Every `Repo.create` names only the declared columns, so the database has to " +
			"supply a value for `" + column + "` and it has none." + nl + nl +
			script.String() + nl +
			"Run that and restart. The CREATE TABLE line keeps the old values in `" + keep +
			"`, which you can drop once the app is up and the data looks right.",
	}
}

// indexesOnColumn lists the indexes that mention a column, because DROP
// COLUMN refuses while one still does. An index mentions it as a key column,
// inside a key expression (the sign-in identity index keys on
// trim("email") COLLATE NOCASE), or in the WHERE clause of a partial index.
//
// PRAGMA index_info names only the plain key columns: an expression key comes
// back with cid -2 and no name, and a WHERE clause does not come back at all.
// For an index with either, the names are read from the CREATE INDEX statement
// SQLite keeps in sqlite_master (indexSQLNamesColumn).
//
// Only indexes made by CREATE INDEX are listed: the ones SQLite makes for a
// UNIQUE or PRIMARY KEY constraint cannot be dropped on their own.
func (m *Migrator) indexesOnColumn(table, column string) ([]string, error) {
	rows, err := m.db.Query(
		`SELECT s.name, coalesce(s.sql, ''), l.partial
		   FROM sqlite_master AS s JOIN pragma_index_list(?) AS l ON l.name = s.name
		  WHERE s.type = 'index' AND l.origin = 'c'
		  ORDER BY s.rowid`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type liveIndex struct {
		name, sql string
		partial   bool
	}
	var indexes []liveIndex
	for rows.Next() {
		var idx liveIndex
		if err := rows.Scan(&idx.name, &idx.sql, &idx.partial); err != nil {
			return nil, err
		}
		indexes = append(indexes, idx)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	var hits []string
	for _, idx := range indexes {
		key, expr, err := m.indexKeyNamesColumn(idx.name, column)
		if err != nil {
			return nil, err
		}
		if key || ((expr || idx.partial) && indexSQLNamesColumn(idx.sql, column)) {
			hits = append(hits, idx.name)
		}
	}
	return hits, nil
}

// indexKeyNamesColumn reads an index's key columns: key says one of them is
// the column, expr that at least one key is an expression.
func (m *Migrator) indexKeyNamesColumn(index, column string) (key, expr bool, err error) {
	rows, err := m.db.Query(`SELECT cid, name FROM pragma_index_info(?)`, index)
	if err != nil {
		return false, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name sql.NullString
		if err := rows.Scan(&cid, &name); err != nil {
			return false, false, err
		}
		key = key || (name.Valid && name.String == column)
		expr = expr || cid == -2
	}
	return key, expr, rows.Err()
}

// indexSQLNamesColumn reports whether a CREATE INDEX statement names a column
// in its key list or its WHERE clause.
//
// It reads the statement as SQLite's tokenizer does: a name inside a string
// literal or a comment does not count, a quoted one ("email", `email`,
// [email]) does, and names match ignoring the case of A to Z, as SQLite's do.
// Only what follows the first "(" is read, because before it come the index
// and table names. A name followed by "(" is a function, one followed by "."
// is a table, and one after COLLATE is a collation, so none of those is the
// column. A bare SQL keyword spelled like the column still counts: that can
// list an index DROP COLUMN would not have refused over, never miss one it
// refuses over.
func indexSQLNamesColumn(createSQL, column string) bool {
	toks := sqlTokens(createSQL)
	open := -1
	for i, t := range toks {
		if t.punct == '(' {
			open = i
			break
		}
	}
	if open < 0 {
		return false
	}
	for i := open + 1; i < len(toks); i++ {
		t := toks[i]
		if !t.name || !sqlNameEqual(t.text, column) {
			continue
		}
		if next := i + 1; next < len(toks) && (toks[next].punct == '(' || toks[next].punct == '.') {
			continue
		}
		if prev := toks[i-1]; prev.name && !prev.quoted && sqlNameEqual(prev.text, "COLLATE") {
			continue
		}
		return true
	}
	return false
}

// sqlToken is one token of a SQL statement, as far as indexSQLNamesColumn
// needs to tell them apart: a name (bare or quoted, text without its quotes),
// a punctuation character, or anything else (literals, numbers, parameters).
type sqlToken struct {
	text   string
	name   bool
	quoted bool
	punct  byte
}

// sqlTokens splits a statement the way SQLite's tokenizer does for the parts
// a schema statement can hold: whitespace and comments are dropped, string
// and blob literals are single tokens, and a name may be quoted with double
// quotes, backticks or square brackets. Operators come out one character at a
// time.
func sqlTokens(s string) []sqlToken {
	var out []sqlToken
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && strings.HasPrefix(s[i:], "--"):
			if end := strings.IndexByte(s[i:], '\n'); end >= 0 {
				i += end + 1
			} else {
				i = len(s)
			}
		case c == '/' && strings.HasPrefix(s[i:], "/*"):
			if end := strings.Index(s[i+2:], "*/"); end >= 0 {
				i += 2 + end + 2
			} else {
				i = len(s)
			}
		case c == '\'' || ((c == 'x' || c == 'X') && strings.HasPrefix(s[i+1:], "'")):
			if c != '\'' {
				i++
			}
			_, i = sqlQuoted(s, i, '\'')
			out = append(out, sqlToken{})
		case c == '"' || c == '`':
			text, next := sqlQuoted(s, i, c)
			out = append(out, sqlToken{text: text, name: true, quoted: true})
			i = next
		case c == '[':
			end := strings.IndexByte(s[i+1:], ']')
			if end < 0 {
				end = len(s) - i - 1
			}
			out = append(out, sqlToken{text: s[i+1 : i+1+end], name: true, quoted: true})
			i += end + 2
		case sqlNameStart(c):
			j := i + 1
			for j < len(s) && sqlNamePart(s[j]) {
				j++
			}
			out = append(out, sqlToken{text: s[i:j], name: true})
			i = j
		case '0' <= c && c <= '9', c == '.' && i+1 < len(s) && '0' <= s[i+1] && s[i+1] <= '9',
			c == '?', c == ':', c == '@', c == '$':
			j := i + 1
			for j < len(s) && (sqlNamePart(s[j]) || s[j] == '.') {
				j++
			}
			out = append(out, sqlToken{})
			i = j
		default:
			out = append(out, sqlToken{punct: c})
			i++
		}
	}
	return out
}

// sqlQuoted reads a quoted token starting at s[i] == q, where a doubled quote
// stands for one. It returns the text inside and the index after the closing
// quote (the end of s when there is none).
func sqlQuoted(s string, i int, q byte) (string, int) {
	var b strings.Builder
	for j := i + 1; j < len(s); j++ {
		if s[j] != q {
			b.WriteByte(s[j])
			continue
		}
		if j+1 < len(s) && s[j+1] == q {
			b.WriteByte(q)
			j++
			continue
		}
		return b.String(), j + 1
	}
	return b.String(), len(s)
}

// sqlNameEqual compares two SQL names the way SQLite does: the letters A to Z
// match their lowercase forms, every other byte only itself.
func sqlNameEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if isASCIIUpper(x) {
			x += 'a' - 'A'
		}
		if isASCIIUpper(y) {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

func sqlNameStart(c byte) bool {
	return c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || c >= 0x80
}

func sqlNamePart(c byte) bool {
	return sqlNameStart(c) || ('0' <= c && c <= '9') || c == '$'
}

// planUniqueIndexes turns the entity's UniqueIndexes slice into a
// sequence of StepCreateUniqueIndex steps. Empty if the entity has
// no unique constraints. Index names are stable across boots
// (<table>_uq_<col1>_<col2>...) so re-running the migrator emits the
// same SQL the existing index already covers.
func planUniqueIndexes(ent VEntity) []MigrationStep {
	if len(ent.UniqueIndexes) == 0 {
		return nil
	}
	steps := make([]MigrationStep, 0, len(ent.UniqueIndexes))
	for _, cols := range ent.UniqueIndexes {
		name := uniqueIndexName(ent.Table, cols)
		steps = append(steps, MigrationStep{
			Kind:        StepCreateUniqueIndex,
			Table:       ent.Table,
			Column:      strings.Join(cols, "_"), // used by migrationKind for audit suffix
			SQL:         buildCreateUniqueIndexSQL(ent.Table, name, cols),
			Description: fmt.Sprintf("create unique index %s on %s(%s)", name, ent.Table, strings.Join(cols, ", ")),
		})
	}
	return steps
}

// uniqueIndexName builds the deterministic name we use for a
// declared unique index. Format: `<table>_uq_<col1>_<col2>...`.
// Stable across boots so `CREATE UNIQUE INDEX IF NOT EXISTS` is
// idempotent: a re-run sees the same name and no-ops.
func uniqueIndexName(table string, cols []string) string {
	return table + "_uq_" + strings.Join(cols, "_")
}

// buildCreateUniqueIndexSQL emits the `CREATE UNIQUE INDEX IF NOT
// EXISTS` statement. Both the index name and the column references
// go through quoteIdent: column names are mar identifiers (alnum)
// but quoting costs nothing and survives any future relaxation of
// the allowed character set.
func buildCreateUniqueIndexSQL(table, name string, cols []string) string {
	quotedCols := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = quoteIdent(c)
	}
	return "CREATE UNIQUE INDEX IF NOT EXISTS " + quoteIdent(name) +
		" ON " + quoteIdent(table) + " (" + strings.Join(quotedCols, ", ") + ")"
}

// planAddColumn decides whether adding a missing column is safe.
//
// SAFE cases:
//   - Column is optional (nullable) → ALTER TABLE ADD COLUMN.
//   - Column is NOT NULL but table is empty → same; SQLite accepts
//     NOT NULL on empty tables.
//
// BLOCKED cases:
//   - NOT NULL on a non-empty table → SQLite would take it with a
//     constant DEFAULT, but what the existing rows should say is a
//     decision only the operator can make (entity columns carry no
//     default), so we stop and hand them the one-line ALTER to run.
//   - Serial column (auto-incrementing PK): SQLite doesn't support
//     adding AUTOINCREMENT via ALTER TABLE.
//
// liveByName is the live schema, used to tell which columns carry over
// in the rebuild and which ones are being added.
func planAddColumn(ent VEntity, f EntityField, hasRows bool, liveByName map[string]tableInfoRow) (MigrationStep, error) {
	if f.Serial {
		return MigrationStep{
			Kind:        StepBlocked,
			Table:       ent.Table,
			Column:      f.Name,
			Description: fmt.Sprintf("blocked: cannot add auto-increment primary key to existing table %s", ent.Table),
			Error: &BlockedMigrationError{
				// Backticks mark identifiers here for the same reason
				// they do in the hints below: the runtime doesn't know
				// about TTY state, so it marks the words and the CLI
				// decides the color. Anything that is not a table or a
				// column name stays unmarked, so cyan keeps meaning
				// "this is a name in your schema".
				Summary: fmt.Sprintf(
					"migration blocked for entity `%s`: cannot add auto-increment primary key `%s` to existing table `%s`.",
					ent.Table, f.Name, ent.Table),
				Hint: fmt.Sprintf("SQLite cannot add a primary key to an existing table, so `%s` has to be rebuilt.\n\n%s\n\n"+
					"Run it and restart. The copies get new ids.\n%s",
					ent.Table, buildRebuildSQL(ent, liveByName, nil), backupLine(ent)),
			},
		}, nil
	}

	if f.NotNull && hasRows {
		return MigrationStep{
			Kind:        StepBlocked,
			Table:       ent.Table,
			Column:      f.Name,
			Description: fmt.Sprintf("blocked: cannot add NOT NULL column %q to non-empty table %s", f.Name, ent.Table),
			Error: &BlockedMigrationError{
				Summary: fmt.Sprintf(
					"migration blocked for entity `%s`: cannot add required column `%s` (%s) to non-empty table `%s`.",
					ent.Table, f.Name, f.SQLType, ent.Table),
				// Backticks mark identifiers; the CLI colorizer turns
				// them cyan in the prose AND finds the same tokens
				// in the SQL block to highlight there too. Don't
				// rephrase without checking colorizeHint stays in
				// sync: bare `tasks` / `position` in either spot
				// is what makes the two halves visually match, and
				// `<value>` verbatim is what makes the placeholder
				// stand out yellow.
				Hint: fmt.Sprintf(`The rows already in `+"`"+`%s`+"`"+` need a value for `+"`"+`%s`+"`"+`, and entity columns carry no default.

%s

Fill in a constant and restart, or drop `+"`"+`Entity.notNull`+"`"+` to make the column optional.`,
					ent.Table, f.Name, buildAddColumnSQL(ent, liveByName)),
			},
		}, nil
	}

	return MigrationStep{
		Kind:        StepAddColumn,
		Table:       ent.Table,
		Column:      f.Name,
		SQL:         fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", quoteIdent(ent.Table), columnDefSQL(f)),
		Remember:    []EntityField{f},
		Description: fmt.Sprintf("add column %s.%s (%s)", ent.Table, f.Name, f.SQLType),
	}, nil
}

// buildAddColumnSQL writes the ALTER that unblocks a required column
// on a populated table: one line per column the entity declares and
// the table doesn't have yet.
//
// A DEFAULT is the whole trick. SQLite refuses `ADD COLUMN ... NOT
// NULL` on its own ("Cannot add a NOT NULL column with default value
// NULL") but accepts it with a constant default, which it records in
// the schema and hands back for the rows that predate the column. No
// table copy, no rewrite of existing rows: it is a schema-only change
// whatever the table's size. The default must be a literal, since
// SQLite also refuses a non-constant one.
//
// Every missing required column is listed, not just the one that
// tripped the plan, so following the hint once doesn't land on the
// same block for the next column.
//
// Identifiers go in unquoted. Safe, because entity and field names are
// Mar identifiers, and it lets the CLI colorizer match them against
// the backtick spans in the prose above. Indented 4 spaces so
// colorizeHint reads the block as code.
func buildAddColumnSQL(ent VEntity, liveByName map[string]tableInfoRow) string {
	var lines []string
	for _, f := range ent.Fields {
		if _, live := liveByName[f.Name]; live || f.Serial || !f.NotNull {
			continue
		}
		lines = append(lines, "    ALTER TABLE "+ent.Table+" ADD COLUMN "+
			columnDefSQL(f)+" DEFAULT <value>;")
	}
	return strings.Join(lines, "\n")
}

// buildRebuildSQL writes the rename-and-copy that a change SQLite
// cannot make in place needs: a new column type, a new primary key, a
// NOT NULL added or dropped.
//
// IT NEVER DROPS THE ORIGINAL. The old rows stay under `<table>_old`
// and the operator removes that table themselves once the app boots
// and the data looks right. This is not politeness, it is the whole
// point: `sqlite3` does NOT stop at the first failed statement unless
// you pass -bail, so a script that ends in DROP TABLE will run that
// DROP even after the copy failed, and take the data with it. The
// version this function emits cannot lose a row no matter which line
// fails.
//
// `expr` overrides the SELECT expression for a column (a CAST when the
// type changed, a COALESCE when a NULL has to become a value);
// anything not overridden is copied across by name. A serial column
// that does not exist yet is left out of the copy so SQLite assigns
// it; one that already exists is copied so the ids survive.
//
// Identifiers go in unquoted so the CLI colorizer can match them
// against the backtick spans in the prose. Indented 4 spaces to read
// as code, 8 for continuations.
func buildRebuildSQL(ent VEntity, liveByName map[string]tableInfoRow, expr map[string]string) string {
	defs := make([]string, 0, len(ent.Fields))
	names := make([]string, 0, len(ent.Fields))
	values := make([]string, 0, len(ent.Fields))
	for _, f := range ent.Fields {
		defs = append(defs, "        "+columnDefSQL(f))
		_, live := liveByName[f.Name]
		if f.Serial && !live {
			continue
		}
		names = append(names, f.Name)
		switch {
		case expr[f.Name] != "":
			values = append(values, expr[f.Name])
		case live:
			values = append(values, f.Name)
		default:
			values = append(values, "<value>")
		}
	}
	old := ent.Table + "_old"
	return "    ALTER TABLE " + ent.Table + " RENAME TO " + old + ";\n" +
		"    CREATE TABLE " + ent.Table + " (\n" +
		strings.Join(defs, ",\n") + "\n" +
		"    );\n" +
		"    INSERT INTO " + ent.Table + " (" + strings.Join(names, ", ") + ")\n" +
		"        SELECT " + strings.Join(values, ", ") + " FROM " + old + ";"
}

// assertCompatibleColumn checks that a live column matches the
// declared field. Returns a Blocked step on incompatibility, or nil
// when the column is fine.
//
// The Empty + Nullability-Change special case returns a
// StepRecreateEmpty: when the table has zero rows AND a nullability
// constraint flipped (add/remove NOT NULL), we drop and rebuild from
// scratch since no rows are at risk. The dev-time UX matters here:
// most projects edit entity fields before any production data
// exists, and a hard "incompatible change" error would feel hostile.
func assertCompatibleColumn(ent VEntity, f EntityField, live tableInfoRow, hasRows bool, liveByName map[string]tableInfoRow) *MigrationStep {
	expectedType := strings.ToUpper(sqlTypeForDDL(f.SQLType))
	liveType := strings.ToUpper(strings.TrimSpace(live.Type))
	if liveType != "" && expectedType != "" && liveType != expectedType {
		return &MigrationStep{
			Kind:        StepBlocked,
			Table:       ent.Table,
			Column:      f.Name,
			Description: fmt.Sprintf("blocked: type changed for %s.%s", ent.Table, f.Name),
			Error: &BlockedMigrationError{
				Summary: fmt.Sprintf(
					"migration blocked for entity `%s.%s`: column type changed from %s to %s in table `%s`.",
					ent.Table, f.Name, liveType, expectedType, ent.Table),
				Hint: fmt.Sprintf("SQLite cannot change a column's type in place, so `%s` has to be rebuilt.\n\n%s\n\n"+
					"Adjust the cast if you need to, run it and restart.\n%s",
					ent.Table,
					buildRebuildSQL(ent, liveByName, map[string]string{
						f.Name: "CAST(" + f.Name + " AS " + expectedType + ")",
					}),
					backupLine(ent)),
			},
		}
	}

	livePrimary := live.PK > 0
	if livePrimary != f.Serial {
		return &MigrationStep{
			Kind:        StepBlocked,
			Table:       ent.Table,
			Column:      f.Name,
			Description: fmt.Sprintf("blocked: primary-key shape changed for %s.%s", ent.Table, f.Name),
			Error: &BlockedMigrationError{
				Summary: fmt.Sprintf(
					"migration blocked for entity `%s.%s`: primary-key shape changed in table `%s`.",
					ent.Table, f.Name, ent.Table),
				Hint: "Mar does not auto-migrate primary-key changes; rename + rebuild the table manually.",
			},
		}
	}

	if !f.Serial {
		liveNotNull := live.NotNull == 1
		expectedNotNull := f.NotNull
		if liveNotNull != expectedNotNull {
			if !hasRows {
				// Empty table: drop+recreate is safe and zero-data-loss.
				return &MigrationStep{
					Kind:        StepRecreateEmpty,
					Table:       ent.Table,
					SQLs:        buildRecreateEmptySQL(ent),
					Remember:    ent.Fields,
					Description: fmt.Sprintf("recreate empty table %s (nullability change)", ent.Table),
				}
			}
			return &MigrationStep{
				Kind:        StepBlocked,
				Table:       ent.Table,
				Column:      f.Name,
				Description: fmt.Sprintf("blocked: nullability changed for %s.%s", ent.Table, f.Name),
				Error: &BlockedMigrationError{
					Summary: fmt.Sprintf(
						"migration blocked for entity `%s.%s`: nullability changed from %s to %s in table `%s`.",
						ent.Table, f.Name, nullabilityLabel(liveNotNull), nullabilityLabel(expectedNotNull), ent.Table),
					Hint: nullabilityHint(ent, f, expectedNotNull, liveByName),
				},
			}
		}
	}
	return nil
}

// nullabilityHint covers both directions of the same rebuild. Going
// required is the one that needs a human: a row already holding NULL
// has to become something, so the copy wraps the column in a COALESCE
// with a placeholder. Going optional just copies.
func nullabilityHint(ent VEntity, f EntityField, expectedNotNull bool, liveByName map[string]tableInfoRow) string {
	expr := map[string]string{}
	action := "Run it and restart."
	if expectedNotNull {
		expr[f.Name] = "COALESCE(" + f.Name + ", <value>)"
		action = "Fill in a constant for the rows holding NULL, run it and restart."
	}
	return fmt.Sprintf("SQLite cannot add or drop NOT NULL in place, so `%s` has to be rebuilt.\n\n%s\n\n%s\n%s",
		ent.Table, buildRebuildSQL(ent, liveByName, expr), action, backupLine(ent))
}

// backupLine is the sentence every rebuild hint ends on. It is the
// counterpart to buildRebuildSQL never dropping anything: the script
// leaves a copy behind, so the hint has to say where it is and that
// removing it is the operator's call.
func backupLine(ent VEntity) string {
	return fmt.Sprintf("`%s_old` keeps the original rows until you drop it.", ent.Table)
}

func nullabilityLabel(notNull bool) string {
	if notNull {
		return "required"
	}
	return "optional"
}

// ---------- Helpers ----------

type tableInfoRow struct {
	Name    string
	Type    string
	NotNull int
	PK      int

	// Default is the column's DEFAULT expression as SQLite reports it, or
	// nil when it has none. PRAGMA has always returned it and readTableInfo
	// has always scanned it into a discarded variable — it is what decides
	// whether an undeclared NOT NULL column merely sits there or breaks
	// every insert.
	Default any
}

func (m *Migrator) tableExists(name string) (bool, error) {
	var found string
	err := m.db.QueryRow(
		`SELECT name FROM sqlite_master WHERE type='table' AND name=? LIMIT 1`,
		name,
	).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (m *Migrator) tableHasRows(name string) (bool, error) {
	var x int
	err := m.db.QueryRow("SELECT 1 FROM " + quoteIdent(name) + " LIMIT 1").Scan(&x)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (m *Migrator) readTableInfo(name string) ([]tableInfoRow, error) {
	rows, err := m.db.Query("PRAGMA table_info(" + quoteIdent(name) + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tableInfoRow
	for rows.Next() {
		var (
			cid       int
			colName   string
			colType   string
			notNull   int
			dfltValue any
			pk        int
		)
		if err := rows.Scan(&cid, &colName, &colType, &notNull, &dfltValue, &pk); err != nil {
			return nil, err
		}
		out = append(out, tableInfoRow{
			Name:    colName,
			Type:    colType,
			NotNull: notNull,
			PK:      pk,
			Default: dfltValue,
		})
	}
	return out, rows.Err()
}

func (m *Migrator) liveTableNames() ([]string, error) {
	rows, err := m.db.Query(`SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// columnDefSQL builds the per-column DDL fragment used inside CREATE
// TABLE and ALTER TABLE ADD COLUMN, so a column is spelled the same
// way whether the migrator creates its table or adds it later.
func columnDefSQL(f EntityField) string {
	parts := []string{quoteIdent(f.Name), sqlTypeForDDL(f.SQLType)}
	if f.Serial {
		parts = append(parts, "PRIMARY KEY AUTOINCREMENT")
	} else if f.NotNull {
		parts = append(parts, "NOT NULL")
	}
	if f.AcceptedCtors != nil {
		parts = append(parts, enumCheckSQL(f.Name, f.AcceptedCtors))
	}
	return strings.Join(parts, " ")
}

// buildCreateTableSQLNew emits a plain `CREATE TABLE` (no IF NOT
// EXISTS) for the migrator. The migrator only emits CREATE for
// tables it has just confirmed don't exist, so the guard would be
// noise, and worse, would mask a real bug if drift were to make
// the table already exist. It is the only CREATE TABLE the runtime
// runs for an entity (the blocked-migration hints spell others out
// for the developer to run): sign-in reaches it through
// ensureMigrated, like every Repo call.
func buildCreateTableSQLNew(e VEntity) string {
	cols := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		cols[i] = columnDefSQL(f)
	}
	return "CREATE TABLE " + quoteIdent(e.Table) + " (" + strings.Join(cols, ", ") + ")"
}

// buildRecreateEmptySQL replaces the (empty) table with one built from
// the current declared schema. Run as one transaction by applyStep, so a
// failure part-way leaves the original table as it was.
//
// The table has no rows, but its AUTOINCREMENT high-water mark still
// matters: an id that was handed out and deleted must never be handed out
// again, or a session still naming it signs in as whoever gets it next.
// DROP TABLE deletes the table's sqlite_sequence row, so the new table is
// created under another name first, takes over the old row's value, and is
// renamed into place: RENAME carries its sqlite_sequence row with it.
func buildRecreateEmptySQL(e VEntity) []string {
	cols := make([]string, len(e.Fields))
	serial := false
	for i, f := range e.Fields {
		cols[i] = columnDefSQL(f)
		serial = serial || f.Serial
	}
	tmp := e.Table + "_mar_recreate"
	stmts := []string{
		"CREATE TABLE " + quoteIdent(tmp) + " (" + strings.Join(cols, ", ") + ")",
	}
	if serial {
		// The CREATE above made sure sqlite_sequence exists.
		stmts = append(stmts, "INSERT INTO sqlite_sequence (name, seq) SELECT "+
			quotedList([]string{tmp})+", seq FROM sqlite_sequence WHERE name = "+
			quotedList([]string{e.Table}))
	}
	return append(stmts,
		"DROP TABLE "+quoteIdent(e.Table),
		"ALTER TABLE "+quoteIdent(tmp)+" RENAME TO "+quoteIdent(e.Table),
	)
}

// sqlTypeForDDL returns the storage type to write into the CREATE /
// ALTER statement. TIMESTAMP, DATE and DECIMAL are conceptual: all three
// stored as INTEGER (Unix ms / days since 1970-01-01 / scaled coefficient)
// so SQLite can compare and sort numerically.
func sqlTypeForDDL(marType string) string {
	if strings.EqualFold(marType, "TIMESTAMP") || strings.EqualFold(marType, "DATE") || strings.EqualFold(marType, "DECIMAL") {
		return "INTEGER"
	}
	return marType
}

func quoteIdent(name string) string {
	// SQLite identifier quoting: double-quote with internal "" escape.
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
