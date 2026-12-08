package jsserve

import (
	"database/sql"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/project"
	"mar/internal/runtime"
)

// decodeIntoRepoDecls are the types, tables and routes the apps below share.
// Each app adds its own imports and `services`.
const decodeIntoRepoDecls = `

type Role
    = Member
    | Admin


type alias User =
    { id : Int
    , email : String
    , displayName : String
    , role : Role
    }


type alias Note =
    { id : Int
    , ownerId : Int
    , body : String
    }


type alias Raw =
    { raw : String }


users : Entity User
users =
    Entity.define
        { name = "users"
        , columns =
            { id = Entity.serial
            , email = Entity.text Entity.notNull
            , displayName = Entity.text Entity.notNull
            , role = Entity.enum [ Member, Admin ] Entity.notNull
            }
        , uniques = []
        }


notes : Entity Note
notes =
    Entity.define
        { name = "notes"
        , columns =
            { id = Entity.serial
            , ownerId = Entity.int Entity.notNull
            , body = Entity.text Entity.notNull
            }
        , uniques = []
        }


importMe : Service Raw (Maybe User)
importMe =
    Service.declare PUT "/me/import"


renameMe : Service Raw (Maybe User)
renameMe =
    Service.declare PUT "/me/rename"


postNote : Service Raw (Maybe Note)
postNote =
    Service.declare POST "/notes"


throughMe : Service Raw (Maybe User)
throughMe =
    Service.declare PUT "/me/through"


`

// decodeApp is a loaded app with one member row (id 1) and its routes.
type decodeApp struct {
	t      *testing.T
	db     *sql.DB
	routes []runtime.Value
}

// loadDecodeApp loads Main.mar made of imports, the shared declarations and
// services, through the same project loader the server uses, and migrates a
// fresh database. A load error is returned, not reported.
func loadDecodeApp(t *testing.T, imports, services string) (*decodeApp, error) {
	t.Helper()
	dir := t.TempDir()
	entry := filepath.Join(dir, "Main.mar")
	src := "module Main exposing (..)\n\n" + imports + "\n" + decodeIntoRepoDecls + services
	if err := os.WriteFile(entry, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	// The entity registry is per process, and other tests here declare a
	// `users` table of their own.
	runtime.ResetForReload()
	t.Cleanup(runtime.ResetForReload)
	runtime.SetDBPath(filepath.Join(dir, "app.db"))
	t.Cleanup(func() { runtime.SetDBPath("") })

	env, _, err := project.LoadIntoEnvForRuntime(entry, nil)
	if err != nil {
		return nil, err
	}
	listed, ok := env.Lookup("Main.services")
	if !ok {
		t.Fatal("services is not bound")
	}
	app := &decodeApp{t: t}
	for _, v := range listed.(runtime.VList).Elements {
		app.routes = append(app.routes, runtime.ExposedServiceToRoute(v.(runtime.VExposedService)))
	}
	db, err := runtime.OpenDB()
	if err != nil {
		t.Fatal(err)
	}
	app.db = db
	if _, err := runtime.NewMigrator(db, runtime.RegisteredEntities()).Run(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users (email, displayName, role) VALUES ('member@corp.com', 'M', 'Member')`); err != nil {
		t.Fatal(err)
	}
	return app, nil
}

func (a *decodeApp) send(method, path, body string) (int, string) {
	a.t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if !dispatchBackend(a.routes, rec, req) {
		a.t.Fatalf("no route answered %s %s", method, path)
	}
	return rec.Code, rec.Body.String()
}

// row reads the member's row.
func (a *decodeApp) row() (email, name, role string) {
	a.t.Helper()
	if err := a.db.QueryRow(`SELECT email, displayName, role FROM users WHERE id = 1`).Scan(&email, &name, &role); err != nil {
		a.t.Fatal(err)
	}
	return
}

// reset puts the member's row back after a check that let a key through, so
// the next check starts from a Member.
func (a *decodeApp) reset() {
	a.t.Helper()
	if _, err := a.db.Exec(`UPDATE users SET email = 'member@corp.com', role = 'Member' WHERE id = 1`); err != nil {
		a.t.Fatal(err)
	}
}

// The attack: the member's raw JSON carries a role and an email.
const decodeAttack = `{"raw":"{\"role\":{\"__ctor\":\"Admin\"},\"email\":\"boss@corp.com\"}"}`

// A request body is held to its declared type, but a handler can also read
// client text itself, with JSON.decode, and write what it decoded. A Repo
// write takes any record and stores every field the record holds, so the
// decode is where the fields are decided: a value read from outside holds
// exactly the fields its type names.
//
// The handlers below decode a member's raw JSON, read one field, and pass the
// result to Repo.update or Repo.create without naming a type. The decoded
// record's rest is chosen by nobody, so it is closed, and the `role`, `email`
// and `ownerId` the client slipped in never reach a row. That holds when the
// value passes through an unannotated helper on its way, whose type the
// decode's variable becomes part of. This drives the whole server path: the
// project loader that stamps the decode's shape, the route, the dispatcher,
// and SQLite.
func TestADecodedKeyTheTypeDoesNotNameNeverReachesTheRow(t *testing.T) {
	app, err := loadDecodeApp(t, "", `
toMaybe r =
    case r of
        Ok v ->
            Just v

        Err _ ->
            Nothing


services =
    [ Service.implement renameMe
        (\r ->
            case JSON.decode r.raw of
                Ok edit ->
                    if edit.displayName == "" then
                        Task.succeed Nothing

                    else
                        Repo.update users 1 edit

                Err _ ->
                    Task.succeed Nothing
        )
    , Service.implement postNote
        (\r ->
            case JSON.decode r.raw of
                Ok note ->
                    if note.body == "" then
                        Task.succeed Nothing

                    else
                        Task.map Just (Repo.create notes note)

                Err _ ->
                    Task.succeed Nothing
        )
    , Service.implement throughMe
        (\r ->
            case toMaybe (JSON.decode r.raw) of
                Just edit ->
                    if edit.displayName == "" then
                        Task.succeed Nothing

                    else
                        Repo.update users 1 edit

                Nothing ->
                    Task.succeed Nothing
        )
    ]
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	const renameAttack = `{"raw":"{\"displayName\":\"Alice\",\"role\":{\"__ctor\":\"Admin\"},\"email\":\"boss@corp.com\"}"}`

	// The handler reads displayName, so that field is the one written.
	for _, path := range []string{"/me/rename", "/me/through"} {
		code, body := app.send("PUT", path, renameAttack)
		if code != 200 {
			t.Fatalf("PUT %s: %d %s", path, code, body)
		}
		email, name, role := app.row()
		if name != "Alice" {
			t.Errorf("PUT %s: the field the handler names must still be written: displayName = %q", path, name)
		}
		if role != "Member" || email != "member@corp.com" {
			t.Errorf("PUT %s: a decoded key no type names reached the row: role = %q, email = %q", path, role, email)
			app.reset()
		}
	}

	// Repo.create: the note's owner is not a field the handler names, so a
	// member cannot plant a note under someone else.
	code, body := app.send("POST", "/notes", `{"raw":"{\"body\":\"hi\",\"ownerId\":2}"}`)
	var planted int
	if err := app.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE ownerId = 2`).Scan(&planted); err != nil {
		t.Fatal(err)
	}
	if planted != 0 {
		t.Errorf("POST /notes: a member planted a note under owner 2 (answered %d %s)", code, body)
	}
}

// A handler that passes the decoded value to Repo.update with nothing reading
// a field of it would always write the empty record: the member's role and
// email stay out, and so does every change the handler meant to make. The
// project does not load, and the message asks for the fields to be named.
func TestADecodeIntoARecordThatNamesNoFieldIsRefusedAtLoad(t *testing.T) {
	_, err := loadDecodeApp(t, "", `
services =
    [ Service.implement importMe
        (\r ->
            case JSON.decode r.raw of
                Ok edit ->
                    Repo.update users 1 edit

                Err _ ->
                    Task.succeed Nothing
        )
    ]
`)
	if err == nil || !strings.Contains(err.Error(), "reads a record whose type names no field") {
		t.Fatalf("want the load refused for a decode whose record names no field, got %v", err)
	}
}

// JSON.decode reads the type to decode into from the place it is written,
// and only the qualified name carries it there. Every other way to reach the
// same builtin is refused when the project loads: the bare name an import
// exposes, and the internal name. Were one of them to load, its decode would
// keep every key, and the attack above would make the member Admin.
func TestADecodeSpelledAnotherWayIsRefusedAtLoad(t *testing.T) {
	for _, c := range []struct{ name, imports, call string }{
		{"exposing decode", "import JSON exposing (decode)\n", "decode r.raw"},
		{"exposing everything", "import JSON exposing (..)\n", "decode r.raw"},
		{"the internal name", "", "jsonDecode r.raw"},
	} {
		t.Run(c.name, func(t *testing.T) {
			app, err := loadDecodeApp(t, c.imports, `
services =
    [ Service.implement importMe
        (\r ->
            case `+c.call+` of
                Ok edit ->
                    Repo.update users 1 edit

                Err _ ->
                    Task.succeed Nothing
        )
    ]
`)
			if err != nil {
				if !strings.Contains(err.Error(), "Write `JSON.decode` here") {
					t.Fatalf("refused, but the message does not say what to write: %v", err)
				}
				return
			}
			code, body := app.send("PUT", "/me/import", decodeAttack)
			email, _, role := app.row()
			t.Fatalf("the app loaded; PUT /me/import answered %d %s and left role = %q, email = %q", code, body, role, email)
		})
	}
}
