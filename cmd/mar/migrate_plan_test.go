package main

import (
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/runtime"
)

// `mar migrate plan` shows the SQL of every step that would apply, a step that
// runs several statements included: the plan is what an operator reads before
// a deploy, and a step shown without its statements cannot be checked.
//
// The project's empty `notes` table has `body` nullable while the entity says
// notNull, so the plan recreates the table: a copy is created, the table is
// dropped and the copy renamed, in one step.
func TestMigratePlanPrintsEveryStatementOfAStep(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"mar.json": `{"name":"plan","locale":"en","database":{"path":"plan.db"}}`,
		"Main.mar": `module Main exposing (main)


type alias Note =
    { id : Int
    , body : String
    }


notes : Entity Note
notes =
    Entity.define
        { name = "notes"
        , columns =
            { id = Entity.serial
            , body = Entity.text Entity.notNull
            }
        , uniques = []
        }


listNotes : Service () (List Note)
listNotes =
    Service.declare GET "/notes"


main : Cmd ()
main =
    App.backend { services = [ Service.implement listNotes (\_ -> Repo.all notes) ] }
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NO_COLOR", "1")
	t.Setenv("MAR_DATABASE_PATH", filepath.Join(dir, "plan.db"))
	t.Cleanup(func() { runtime.SetDBPath("") })

	out := captureStdout(t, func() {
		if code := runMigratePlan(dir); code != 0 {
			t.Errorf("exit %d on a plan with nothing blocked", code)
		}
	})
	for _, want := range []string{`CREATE TABLE "notes_mar_recreate"`, `DROP TABLE "notes"`, `RENAME TO "notes"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan does not show %s:\n%s", want, out)
		}
	}
}

// captureStdout returns what f writes to standard output.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	defer func() { os.Stdout = saved }()
	f()
	os.Stdout = saved
	_ = w.Close()
	return <-done
}
