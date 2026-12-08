package typecheck

import (
	"sort"
	"strings"
	"testing"
)

// Every read of an entity hands back all of its columns, so a column its row
// type leaves out goes out in every response that sends rows, with no field
// for the program to name it by. The shape lint refuses that for the entity it
// reads, `notes = Entity.define { ... }`; written any other way, the lint sees
// no entity, so the checker compares the row with the columns itself.
func TestAClosedRowIsComparedWithItsColumnsHoweverTheEntityIsWritten(t *testing.T) {
	const columns = `{ id = Entity.serial, body = Entity.text Entity.notNull, secret = Entity.text Entity.notNull }`
	const spec = `{ name = "notes", columns = ` + columns + `, uniques = [] }`
	forms := map[string]string{
		"spec declared above": "notesSpec =\n    " + spec + "\n\n\nnotes : Entity ROW\nnotes =\n    Entity.define notesSpec\n",
		"spec declared below": "notes : Entity ROW\nnotes =\n    Entity.define notesSpec\n\n\nnotesSpec =\n    " + spec + "\n",
		"forward pipe":        "notes : Entity ROW\nnotes =\n    " + spec + "\n        |> Entity.define\n",
		"backward pipe":       "notes : Entity ROW\nnotes =\n    Entity.define <| " + spec + "\n",
		"internal name":       "notes : Entity ROW\nnotes =\n    entityDefine " + spec + "\n",
		"let binding": "notes : Entity ROW\nnotes =\n    let\n        entity =\n            Entity.define " + spec +
			"\n    in\n    entity\n",
		"helper": "mk : { name : String, columns : { id : Column Int, body : Column String, secret : Column String }, uniques : List (List String) } -> Entity ROW\n" +
			"mk s =\n    Entity.define s\n\n\nnotes : Entity ROW\nnotes =\n    mk " + spec + "\n",
	}
	names := make([]string, 0, len(forms))
	for name := range forms {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			src := "module M exposing (..)\n\n\n" + forms[name]
			_, err := checkSource(t, strings.ReplaceAll(src, "ROW", "{ id : Int, body : String }"))
			if err == nil {
				t.Fatal("the row leaves out `secret`, and every read would hand it back")
			}
			if !strings.Contains(err.Error(), "secret") {
				t.Errorf("the error must name the column: %v", err)
			}
			if _, err := checkSource(t, strings.ReplaceAll(src, "ROW", "{ id : Int, body : String, secret : String }")); err != nil {
				t.Errorf("the row the columns describe: %v", err)
			}
		})
	}
}

// A closed row whose columns this module never learns cannot be compared with
// them, so it is refused, as an open one is.
func TestAClosedRowNeedsItsColumnsKnownToo(t *testing.T) {
	_, err := checkSource(t, `module M exposing (..)


mk : c -> Entity { id : Int }
mk cols =
    let
        entity =
            Entity.define { name = "notes", columns = cols, uniques = [] }
    in
    entity
`)
	if err == nil || !strings.Contains(err.Error(), "not known here") {
		t.Fatalf("want the columns refused as unknown, got: %v", err)
	}
}
