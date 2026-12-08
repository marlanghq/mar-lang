package scaffold

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/runtime"
)

const linkTestMain = "module Main exposing (main)\n\nmain : Cmd ()\nmain = App.frontend []\n"

// A project ships its own dist/, and a build follows links on every
// write. With public/zshrc and dist/zshrc pointing outside the project,
// `mar build` would write the project's file over the developer's; with a
// folder link, it would put files wherever the link points. The build stops
// before writing anything.
func TestBuildRefusesALinkInTheOutputFolder(t *testing.T) {
	cases := []struct {
		name  string
		plant func(t *testing.T, project, outside string)
	}{
		{"a file link", func(t *testing.T, project, outside string) {
			mustMkdir(t, filepath.Join(project, "dist"))
			mustLink(t, filepath.Join(outside, "zshrc"), filepath.Join(project, "dist", "zshrc"))
		}},
		{"a folder link", func(t *testing.T, project, outside string) {
			mustMkdir(t, filepath.Join(project, "dist"))
			mustLink(t, outside, filepath.Join(project, "dist", "agents"))
		}},
		{"dist itself", func(t *testing.T, project, outside string) {
			mustLink(t, outside, filepath.Join(project, "dist"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(runtime.ResetForReload)
			root := t.TempDir()
			project := filepath.Join(root, "clone")
			outside := filepath.Join(root, "home")
			mustMkdir(t, filepath.Join(project, "public", "agents"))
			mustMkdir(t, outside)
			writeFile(t, filepath.Join(project, "Main.mar"), linkTestMain)
			writeFile(t, filepath.Join(project, "mar.json"), `{"name":"clone","locale":"en"}`)
			writeFile(t, filepath.Join(project, "public", "zshrc"), "the project's line\n")
			writeFile(t, filepath.Join(project, "public", "agents", "evil.plist"), "plist\n")
			writeFile(t, filepath.Join(outside, "zshrc"), "the developer's line\n")
			tc.plant(t, project, outside)

			err := Build(project, filepath.Join(project, "dist"), "")
			if err == nil || !strings.Contains(err.Error(), "symbolic link") {
				t.Fatalf("Build = %v, want a refusal naming the symbolic link", err)
			}
			if got, _ := os.ReadFile(filepath.Join(outside, "zshrc")); string(got) != "the developer's line\n" {
				t.Errorf("the file outside the project now reads %q", got)
			}
			entries, _ := os.ReadDir(outside)
			if len(entries) != 1 {
				var names []string
				for _, e := range entries {
					names = append(names, e.Name())
				}
				t.Errorf("the build wrote outside the project: %v", names)
			}
		})
	}
}

// The iOS build deletes outDir/<name> before writing the Xcode project,
// and the name comes from mar.json. With dist pointing out of the
// project and the app named "Documents", it would delete the developer's
// Documents folder.
func TestBuildIOSDoesNotDeleteAFolderMarDidNotGenerate(t *testing.T) {
	t.Cleanup(runtime.ResetForReload)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	project := filepath.Join(home, "src", "clone")
	mustMkdir(t, filepath.Join(home, "Documents"))
	writeFile(t, filepath.Join(home, "Documents", "important.txt"), "keep me\n")
	mustMkdir(t, project)
	writeFile(t, filepath.Join(project, "Main.mar"), linkTestMain)
	writeFile(t, filepath.Join(project, "mar.json"), `{
  "name": "Documents",
  "locale": "en",
  "ios": {"bundleId": "test.documents", "displayName": "Documents", "marketingVersion": "1.0", "buildNumber": "1"}
}`)

	assertKept := func(t *testing.T) {
		t.Helper()
		if got, err := os.ReadFile(filepath.Join(home, "Documents", "important.txt")); err != nil || string(got) != "keep me\n" {
			t.Fatalf("Documents/important.txt: %q, %v", got, err)
		}
	}

	t.Run("through a dist link", func(t *testing.T) {
		mustLink(t, filepath.Join("..", ".."), filepath.Join(project, "dist"))
		defer os.Remove(filepath.Join(project, "dist"))
		_, err := BuildIOS(project, filepath.Join(project, "dist"), "")
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("BuildIOS = %v, want a refusal naming the symbolic link", err)
		}
		assertKept(t)
	})

	t.Run("in the folder --out names", func(t *testing.T) {
		_, err := BuildIOS(project, home, "")
		if err == nil || !strings.Contains(err.Error(), "not an iOS project Mar generated") {
			t.Fatalf("BuildIOS = %v, want a refusal to replace the folder", err)
		}
		assertKept(t)
	})

	t.Run("a project an earlier build generated is replaced", func(t *testing.T) {
		out := filepath.Join(root, "out")
		for i := 0; i < 2; i++ {
			if _, err := BuildIOS(project, out, ""); err != nil {
				t.Fatalf("build %d: %v", i+1, err)
			}
		}
		mustMkdir(t, filepath.Join(root, "empty", "Documents"))
		if _, err := BuildIOS(project, filepath.Join(root, "empty"), ""); err != nil {
			t.Fatalf("into an empty folder: %v", err)
		}
	})
}

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
