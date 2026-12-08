package scaffold

import "fmt"

// backendFiles returns the file set for `mar init` when the operator
// picks the backend-only kind. Single Main.mar exposing two RPC
// services (listEntries + addEntry) over an Entity, mounted via
// App.backend. No frontend: useful for API services consumed by an
// iOS app, an external SPA, or shell tooling via plain HTTP POST.
func backendFiles(name string) map[string]string {
	files := sharedFiles(name)
	// locale is required; see init_backend.go on why the scaffold picks "en".
	files["mar.json"] = fmt.Sprintf(`{
  "name": "%s",
  "locale": "en"
}
`, name)
	files["Main.mar"] = `module Main exposing (main)


-- A backend-only mar app: one Entity, two Services, no UI. App.backend
-- mounts every Service.implement at the verb + path its contract
-- declares. From the shell:
--
--     curl http://localhost:3000/entries
--     curl http://localhost:3000/entries -H 'Content-Type: application/json' -d '{"name":"hello"}'
--
-- A POST has to say it is JSON: the server refuses one that does not,
-- because a form on any web page could send it.
--
-- The same contracts can be called by a Mar frontend (App.frontend),
-- an iOS app, or anything that speaks JSON over HTTP.


type alias Entry =
    { id   : Int
    , name : String
    }


type alias NewEntry =
    { name : String
    }


-- Database schema. Schema migrations are derived from this Entity
-- definition and auto-applied at startup.
entries : Entity Entry
entries =
    Entity.define
        { name = "entries"
        , columns =
            { id   = Entity.serial
            , name = Entity.text Entity.notNull
            }
        , uniques = []
        }


-- RPC contracts. Each declares the HTTP verb and path it answers on.
-- Service.declare is the contract; Service.implement attaches the
-- handler below.
listEntries : Service () (List Entry)
listEntries = Service.declare GET "/entries"


addEntry : Service NewEntry Entry
addEntry = Service.declare POST "/entries"


-- Service handlers.
listEntriesImpl : () -> Task (List Entry)
listEntriesImpl _ =
    Repo.all entries


addEntryImpl : NewEntry -> Task Entry
addEntryImpl input =
    Repo.create entries input


services =
    [ Service.implement listEntries listEntriesImpl
    , Service.implement addEntry   addEntryImpl
    ]


main : Cmd ()
main =
    App.backend
        { services = services
        }
`
	return files
}
