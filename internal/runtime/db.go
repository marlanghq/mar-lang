package runtime

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"sync"

	sqlite "modernc.org/sqlite"
)

// foldEmailSQL is FoldEmail, callable from a query. The sign-in lookup folds
// each stored address with it, so the stored side and the typed side are
// compared by one rule. SQLite's own lower() and NOCASE fold ASCII letters
// only: `ÉLODIE@exemple.fr` stored and `élodie@exemple.fr` typed would not
// meet.
const foldEmailSQL = "mar_fold_email"

func init() {
	sqlite.MustRegisterDeterministicScalarFunction(foldEmailSQL, 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			switch v := args[0].(type) {
			case string:
				return FoldEmail(v), nil
			case []byte:
				return FoldEmail(string(v)), nil
			}
			return args[0], nil
		})
}

// SQLite is a runtime-managed resource: user code interacts with the
// database only through `Entity` / `Repo`, never with raw connections.
// The path is configured once (typically in mar.json's `database.path`),
// the runtime opens lazily on first Repo call and reuses the connection
// for the process lifetime.
//
// Migrations and per-call SQL generation live in repo.go; this file only
// owns the global handle and the Go-value ⇄ runtime-Value scan helpers.

var (
	dbMu      sync.Mutex
	dbPath    string
	dbHandle  *sql.DB
	dbOpenErr error
)

// currentDBPath returns the configured path under the same lock that
// SetDBPath / getDB use. Read-only access for callers (e.g. the
// migrator's lock-failure log lines) that don't need the live handle.
func currentDBPath() string {
	dbMu.Lock()
	defer dbMu.Unlock()
	return dbPath
}

// CurrentDBPath is the exported counterpart for callers outside the
// runtime package: used by `mar migrate plan/status` to decide
// whether the project has a DB configured before opening it.
func CurrentDBPath() string {
	return currentDBPath()
}

// OpenDB exposes getDB to the cmd/mar package for the migrate
// subcommand. Same lazy semantics: opens on first call, reuses the
// cached handle thereafter. Cleaner than re-implementing the open
// logic in cmd/mar.
func OpenDB() (*sql.DB, error) {
	return getDB()
}

// displayPath truncates an absolute path for log output. The migrator
// uses this when it can't say the full path won't be unwieldy. Empty
// path becomes "<unset>" so the message still parses.
func displayPath(p string) string {
	if p == "" {
		return "<unset>"
	}
	return p
}

// SetDBPath records the SQLite file the runtime should open on first use.
// Called by `mar dev` / `mar build` after reading mar.json. Empty path is
// allowed (and means "no DB available": Repo calls will error out with a
// clear message, but the rest of the program runs fine).
func SetDBPath(path string) {
	dbMu.Lock()
	changed := path != dbPath
	if dbHandle != nil && changed {
		// Path changed mid-session (hot-reload after editing mar.json).
		// Close the old handle so the next Repo call reopens.
		_ = dbHandle.Close()
		dbHandle = nil
		dbOpenErr = nil
	}
	dbPath = path
	dbMu.Unlock()
	// The migration cache says "this table is current" about a DATABASE,
	// and is keyed by table name alone: it has to be forgotten with the
	// file it described. Outside dbMu, because ensureMigrated takes the
	// two locks in the other order (cache, then currentDBPath).
	if changed {
		ResetMigrationCache()
	}
}

// getDB returns the lazy-opened SQLite handle. First call opens the file
// (creating it if absent); subsequent calls return the cached handle.
func getDB() (*sql.DB, error) {
	dbMu.Lock()
	defer dbMu.Unlock()
	if dbHandle != nil {
		return dbHandle, nil
	}
	if dbOpenErr != nil {
		return nil, dbOpenErr
	}
	if dbPath == "" {
		dbOpenErr = fmt.Errorf("no database configured: set `database.path` in mar.json")
		return nil, dbOpenErr
	}
	conn, err := sql.Open("sqlite", appDSN(dbPath))
	if err != nil {
		dbOpenErr = err
		return nil, err
	}
	// Serialize all access through a single connection.
	//
	// SQLite allows only one writer at a time. With database/sql's
	// default unbounded pool, two request handlers writing through
	// different connections race for the write lock, and the classic
	// failure mode is unrecoverable: both grab a read lock, both try
	// to upgrade to a write lock, and SQLite returns "database is
	// locked" immediately (busy_timeout can't retry a read-lock-
	// upgrade deadlock). One connection makes requests queue in Go
	// instead of colliding in SQLite, so that error never happens.
	//
	// Reads serialize too. For Mar's target scale (solo apps, small
	// teams) that's fine, and the one long-running recurring operation
	//, the auto-backup's VACUUM INTO, runs on its own connection
	// (OpenSnapshotDB) so it never stalls request handlers.
	conn.SetMaxOpenConns(1)
	if err := conn.Ping(); err != nil {
		dbOpenErr = err
		_ = conn.Close()
		return nil, err
	}
	dbHandle = conn
	return dbHandle, nil
}

// appDSN builds the connection string for the app's request-serving
// handle. PRAGMAs (applied per-connection by modernc/sqlite):
//
//   - busy_timeout(5000): wait up to 5s on a busy lock before
//     erroring, instead of failing instantly.
//   - journal_mode(wal): writers don't block readers and vice versa.
//     Persists in the DB file once set, so reopens see WAL storage.
//   - synchronous(normal): the WAL sweet spot. A crash or power loss
//     can drop the last few committed transactions but never corrupts
//     the database. Markedly faster writes than the default (full).
//   - foreign_keys(on): SQLite ships with FK enforcement off for
//     legacy reasons; turn it on so declared relations are enforced.
func appDSN(path string) string {
	return path +
		"?_pragma=busy_timeout(5000)" +
		"&_pragma=journal_mode(wal)" +
		"&_pragma=synchronous(normal)" +
		"&_pragma=foreign_keys(on)"
}

// OpenSnapshotDB opens an independent SQLite handle for read-only
// snapshot work: specifically the auto-backup's VACUUM INTO. Kept
// separate from the app's single-connection pool (getDB) so a
// periodic backup runs concurrently under WAL without blocking
// request handlers: VACUUM INTO reads a consistent snapshot of the
// source (a reader, not a writer) and writes to a brand-new output
// file, so it never contends for the source's write lock.
//
// The caller owns the returned handle. In practice it lives for the
// process lifetime (the scheduler runs until shutdown) and is reaped
// by the OS on exit, mirroring getDB's handle.
func OpenSnapshotDB(path string) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("OpenSnapshotDB: empty database path")
	}
	conn, err := sql.Open("sqlite",
		path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(wal)")
	if err != nil {
		return nil, err
	}
	if err := conn.Ping(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}
