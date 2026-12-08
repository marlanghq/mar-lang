//go:build unix

package runtime

import (
	"database/sql"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The live database holds every row of the app, session hashes and sign-in
// codes included. Its backups are 0600 in a 0700 folder; the database, its
// -wal and its -shm must not be readable by other users of the machine
// either, whatever the umask.

func withUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func requireOwnerOnly(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", filepath.Base(p), err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("%s mode = %o, want 600", filepath.Base(p), got)
		}
	}
}

func TestANewDatabaseIsPrivateToItsOwner(t *testing.T) {
	withUmask(t, 0o022)
	path := filepath.Join(t.TempDir(), "app.db")
	SetDBPath(path)
	t.Cleanup(func() { SetDBPath("") })

	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE notes (body TEXT); INSERT INTO notes VALUES ('x')`); err != nil {
		t.Fatal(err)
	}
	requireOwnerOnly(t, path, path+"-wal", path+"-shm")
}

// Files an earlier run created with the old mode are tightened when the
// database is opened again, the way the backup folder is.
func TestAnExistingDatabaseIsMadePrivateWhenOpened(t *testing.T) {
	withUmask(t, 0o022)
	path := filepath.Join(t.TempDir(), "app.db")
	earlier, err := sql.Open("sqlite", path+"?_pragma=journal_mode(wal)")
	if err != nil {
		t.Fatal(err)
	}
	defer earlier.Close()
	if _, err := earlier.Exec(`CREATE TABLE notes (body TEXT); INSERT INTO notes VALUES ('x')`); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{path: 0o644, path + "-wal": 0o664, path + "-shm": 0o644} {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}

	SetDBPath(path)
	t.Cleanup(func() { SetDBPath("") })
	db, err := getDB()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM notes`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the data must still be there: %d rows (%v)", n, err)
	}
	requireOwnerOnly(t, path, path+"-wal", path+"-shm")
}

// The backup scheduler opens the database on its own connection, and in a
// fresh project it can be the first to open it.
func TestTheBackupConnectionAlsoCreatesAPrivateFile(t *testing.T) {
	withUmask(t, 0o022)
	path := filepath.Join(t.TempDir(), "app.db")
	db, err := OpenSnapshotDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	requireOwnerOnly(t, path)
}
