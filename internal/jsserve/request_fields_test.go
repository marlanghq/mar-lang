package jsserve

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/project"
	"mar/internal/runtime"
)

// A request is checked against its declared type, and a key the type does not
// declare is accepted so a newer client is not refused. Accepted is not kept:
// the handler gets a value of the declared type and nothing more.
//
// The handler below passes its request straight to Repo.update, which writes
// every field it is given. A member sending `role` and `email` beside
// `displayName` would otherwise make themselves Admin and take another
// sign-in address. This drives the whole server path: the project loader that
// stamps the request shape, the route, the dispatcher, and SQLite.
func TestARequestKeyTheTypeDoesNotDeclareNeverReachesTheRow(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "Main.mar")
	const src = `module Main exposing (..)


type Role
    = Member
    | Admin


type alias User =
    { id : Int
    , email : String
    , displayName : String
    , role : Role
    }


type alias ProfileEdit =
    { displayName : String }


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


updateMe : Service ProfileEdit (Maybe User)
updateMe =
    Service.declare PUT "/me"


echo : Service ProfileEdit String
echo =
    Service.declare POST "/echo"


services =
    [ Service.implement updateMe (\edit -> Repo.update users 1 edit)
    , Service.implement echo (\edit -> Task.succeed (JSON.encode edit))
    ]
`
	if err := os.WriteFile(entry, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime.SetDBPath(filepath.Join(dir, "app.db"))
	t.Cleanup(func() { runtime.SetDBPath("") })

	env, _, err := project.LoadIntoEnvForRuntime(entry, nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	listed, ok := env.Lookup("Main.services")
	if !ok {
		t.Fatal("services is not bound")
	}
	var routes []runtime.Value
	for _, v := range listed.(runtime.VList).Elements {
		routes = append(routes, runtime.ExposedServiceToRoute(v.(runtime.VExposedService)))
	}

	db, err := runtime.OpenDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.NewMigrator(db, runtime.RegisteredEntities()).Run(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users (email, displayName, role) VALUES ('member@corp.com', 'M', 'Member')`); err != nil {
		t.Fatal(err)
	}

	send := func(method, path, body string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if !dispatchBackend(routes, path, rec, req) {
			t.Fatalf("no route answered %s %s", method, path)
		}
		return rec.Code, rec.Body.String()
	}

	code, body := send("PUT", "/me", `{"displayName":"Alice","role":{"__ctor":"Admin"},"email":"boss@corp.com"}`)
	if code != 200 {
		t.Fatalf("PUT /me: %d %s", code, body)
	}
	var email, name, role string
	if err := db.QueryRow(`SELECT email, displayName, role FROM users WHERE id = 1`).Scan(&email, &name, &role); err != nil {
		t.Fatal(err)
	}
	if name != "Alice" {
		t.Errorf("the declared field must still be written: displayName = %q", name)
	}
	if role != "Member" || email != "member@corp.com" {
		t.Fatalf("keys the request type does not declare reached the row: role = %q, email = %q", role, email)
	}

	// What the handler holds, read back through JSON.encode: the declared
	// field and nothing else.
	code, body = send("POST", "/echo", `{"displayName":"Alice","role":"Admin"}`)
	if code != 200 {
		t.Fatalf("POST /echo: %d %s", code, body)
	}
	var held string
	if err := json.Unmarshal([]byte(body), &held); err != nil {
		t.Fatalf("echo body %q: %v", body, err)
	}
	if held != `{"displayName":"Alice"}` {
		t.Fatalf("the handler held %s, want only the declared field", held)
	}
}
