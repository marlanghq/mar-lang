package scaffold

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// checkOutputDir refuses an output folder that is, or holds, a symbolic
// link. Every build runs it before writing anything.
//
// The writes a build makes into its output (MkdirAll, WriteFile, the
// server binary, the iOS project and the folder it replaces) all follow
// links. dist/ sits inside the project, and a project can ship links
// there: dist/zshrc -> ~/.zshrc would have the build write the
// project's public/zshrc over the developer's shell profile, and
// dist -> ../../.. would have the iOS build replace a folder outside
// the project. Mar's own output never holds a link, so a link there
// was put there by someone else.
//
// The folder's ancestors are not checked: they are the path the
// developer chose, the project folder or --out.
func checkOutputDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return linkInOutputError(dir)
	}
	if !info.IsDir() {
		return nil
	}
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return linkInOutputError(p)
		}
		return nil
	})
}

func linkInOutputError(p string) error {
	return fmt.Errorf("%s is a symbolic link, and a build writes only into real files and folders. "+
		"Nothing was written. Remove the link, or choose another output folder with --out", p)
}
