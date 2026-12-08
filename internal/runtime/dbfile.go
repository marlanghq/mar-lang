package runtime

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	goruntime "runtime"
	"strings"
)

// ownerOnlyDBFiles makes the database file, and the -wal and -shm files
// SQLite keeps next to it, readable and writable by their owner only. Every
// place that opens the app's database calls it first (getDB, OpenSnapshotDB).
//
// The database holds every row of the app, session hashes and sign-in codes
// included, so on a machine other people log in to it must be as private as
// its backups, which are 0600 in a 0700 folder (internal/admin/snapshot.go).
// SQLite creates a new database as 0644 minus the umask, and creates -wal and
// -shm with the mode of the database file. So a missing database file is
// created 0600 here, before the driver opens it, and the files an earlier run
// left are tightened, the way ensureBackupDir tightens a backup folder made
// before that policy. Tightening takes the group and other bits away and
// leaves the owner's as they are.
//
// A file this process cannot change (it belongs to another user) is reported
// and left as it is, and the database opens with the mode the file has.
//
// path is a file path: the database path from mar.json or MAR_DATABASE_PATH
// reaches here made absolute by project.ResolveDatabasePath, so even a value
// written as a `file:` URI names a file of that name, in the folder relative
// database paths start from (the project folder under `mar dev`, the folder
// a built server was started in). ":memory:" and a `file:` URI, which only a
// caller that passes one itself can bring, name no file to set a mode on, and
// are left alone.
//
// Windows has no such mode bits, so nothing happens there.
func ownerOnlyDBFiles(path string) error {
	if goruntime.GOOS == "windows" || path == "" || path == ":memory:" || strings.HasPrefix(path, "file:") {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	switch {
	case err == nil:
		if err := f.Close(); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrExist):
		return err
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		perm := info.Mode().Perm()
		if perm&0o077 == 0 {
			continue
		}
		if err := os.Chmod(p, perm&^0o077); err != nil {
			fmt.Fprintf(os.Stderr, "[mar] could not make %s private to its owner: %v\n", p, err)
		}
	}
	return nil
}
