package typecheck

import (
	"sort"
	"strings"
	"testing"
)

// An entity reads back the row its columns describe, and nothing else. With
// the row left to its uses, `mar check` would type `notes` as
// `Entity { id : Int, zzz : Int, extra : Bool, … }` and pass, and a service
// reading `n.zzz` would answer 500 on a running server: every row the
// database hands back holds `id` and `body` only.

const unannotatedNotes = `
notes =
    Entity.define
        { name = "notes"
        , columns =
            { id   = Entity.serial
            , body = Entity.text Entity.notNull
            }
        , uniques = []
        }
`

const readsZzz = `
weird : () -> Task (List Int)
weird _ =
    Repo.all notes |> Task.map (List.map (\n -> n.id + n.zzz))
`

const notesRow = "Entity { id : Int, body : String }"

// entityForms is every way of writing the same entity this file knows of.
// Each defines `notes` with an `id` and a `body` column.
var entityForms = map[string]string{
	"applied": unannotatedNotes,
	"parenthesized": `
notes =
    (Entity.define
        { name = "notes"
        , columns = { id = Entity.serial, body = Entity.text Entity.notNull }
        , uniques = []
        }
    )
`,
	"backward pipe": `
notes =
    Entity.define <|
        { name = "notes"
        , columns = { id = Entity.serial, body = Entity.text Entity.notNull }
        , uniques = []
        }
`,
	"forward pipe": `
notes =
    { name = "notes"
    , columns = { id = Entity.serial, body = Entity.text Entity.notNull }
    , uniques = []
    }
        |> Entity.define
`,
	"let body": `
notes =
    let
        cols =
            { id = Entity.serial, body = Entity.text Entity.notNull }
    in
    Entity.define { name = "notes", columns = cols, uniques = [] }
`,
	"let binding": `
notes =
    let
        entity =
            Entity.define
                { name = "notes"
                , columns = { id = Entity.serial, body = Entity.text Entity.notNull }
                , uniques = []
                }
    in
    entity
`,
	"spec declared above": `
notesSpec =
    { name = "notes"
    , columns = { id = Entity.serial, body = Entity.text Entity.notNull }
    , uniques = []
    }


notes =
    Entity.define notesSpec
`,
	"spec declared below": `
notes =
    Entity.define notesSpec


notesSpec =
    { name = "notes"
    , columns = { id = Entity.serial, body = Entity.text Entity.notNull }
    , uniques = []
    }
`,
	"columns declared below": `
notes =
    Entity.define { name = "notes", columns = noteColumns, uniques = [] }


noteColumns =
    { id = Entity.serial, body = Entity.text Entity.notNull }
`,
}

func formNames() []string {
	names := make([]string, 0, len(entityForms))
	for name := range entityForms {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func TestAnUnannotatedEntityHasTheRowItsColumnsDescribe(t *testing.T) {
	for _, name := range formNames() {
		t.Run(name, func(t *testing.T) {
			res, err := checkSource(t, "module M exposing (..)\n"+entityForms[name])
			if err != nil {
				t.Fatalf("an ordinary entity: %v", err)
			}
			// Closed, and with no variable left: an importer gets this type,
			// not a scheme it can instantiate at any row.
			if got := res.ValueTypes["notes"].String(); got != notesRow {
				t.Fatalf("notes : %s, want %s", got, notesRow)
			}
		})
	}
}

func TestReadingAFieldThatIsNotAColumnIsATypeError(t *testing.T) {
	// The entity above its use and below it: the error is at the read either
	// way, where the annotation puts it.
	for _, name := range formNames() {
		for order, src := range map[string]string{
			"entity first": "module M exposing (..)\n" + entityForms[name] + readsZzz,
			"entity last":  "module M exposing (..)\n" + readsZzz + entityForms[name],
		} {
			t.Run(name+", "+order, func(t *testing.T) {
				_, err := checkSource(t, src)
				if err == nil {
					t.Fatal("`zzz` is not a column of notes; every read of it fails at run time")
				}
				ie, ok := err.(*InferError)
				if !ok {
					t.Fatalf("want a type error, got %T: %v", err, err)
				}
				if !strings.Contains(ie.Message, "zzz") {
					t.Errorf("the error must name the field: %s", ie.Message)
				}
				if ie.Pos.Line != lineOf(src, "Repo.all notes") {
					t.Errorf("the error belongs on the read (line %d), got line %d: %s",
						lineOf(src, "Repo.all notes"), ie.Pos.Line, ie.Message)
				}
			})
		}
	}
}

func lineOf(src, needle string) int {
	i := strings.Index(src, needle)
	if i < 0 {
		return -1
	}
	return strings.Count(src[:i], "\n") + 1
}

// A module that imports the entity reads it through its exported type. Left
// open, that type would be `forall a. Entity a`, and the importer could read any
// field at all.
func TestAnImporterCannotReadAFieldThatIsNotAColumn(t *testing.T) {
	for _, form := range []string{"applied", "backward pipe", "spec declared below"} {
		entity := modSrc{"A", "module A exposing (..)\n" + entityForms[form]}
		mustFail(t, form+": a read of a non-column", []modSrc{entity, {"B", `module B exposing (..)

import A

weird : () -> Task (List Bool)
weird _ =
    Repo.all A.notes |> Task.map (List.map (\n -> not n.extra))
`}}, "extra")

		mustPass(t, form+": a read of a column", []modSrc{entity, {"B", `module B exposing (..)

import A

bodies : () -> Task (List String)
bodies _ =
    Repo.all A.notes |> Task.map (List.map (\n -> n.body))
`}})
	}
}

// A function that builds the entity gives it the row of the columns it is
// called with. The entity's own declaration does not name `Entity.define`, so
// it is inferred in source order, and a read written above it is reported at
// the definition.
func TestAnEntityBuiltByAFunctionHasTheRowOfItsColumns(t *testing.T) {
	const helper = `
define spec =
    Entity.define spec


notes =
    define
        { name = "notes"
        , columns = { id = Entity.serial, body = Entity.text Entity.notNull }
        , uniques = []
        }
`
	res, err := checkSource(t, "module M exposing (..)\n"+helper)
	if err != nil {
		t.Fatalf("an entity built by a function: %v", err)
	}
	if got := res.ValueTypes["notes"].String(); got != notesRow {
		t.Fatalf("notes : %s, want %s", got, notesRow)
	}
	for order, src := range map[string]string{
		"entity first": "module M exposing (..)\n" + helper + readsZzz,
		"entity last":  "module M exposing (..)\n" + readsZzz + helper,
	} {
		_, err := checkSource(t, src)
		if err == nil || !strings.Contains(err.Error(), "zzz") {
			t.Errorf("%s: `zzz` is not a column of notes, got: %v", order, err)
		}
	}
}

// A `let` that binds an entity is not generalized over its row while the row
// waits for its columns: each use would get a copy of the row that the
// columns never reach.
func TestALetBoundEntityKeepsItsRow(t *testing.T) {
	_, err := checkSource(t, `module M exposing (..)

build cols =
    let
        entity =
            Entity.define { name = "notes", columns = cols, uniques = [] }
    in
    entity


notes =
    build { id = Entity.serial, body = Entity.text Entity.notNull }
`+readsZzz)
	if err == nil || !strings.Contains(err.Error(), "zzz") {
		t.Fatalf("`zzz` is not a column of notes, got: %v", err)
	}

	_, err = checkSource(t, `module M exposing (..)

weird : () -> Task (List Int)
weird _ =
    let
        entity =
            Entity.define
                { name = "notes"
                , columns = { id = Entity.serial, body = Entity.text Entity.notNull }
                , uniques = []
                }
    in
    Repo.all entity |> Task.map (List.map (\n -> n.zzz))
`)
	if err == nil || !strings.Contains(err.Error(), "zzz") {
		t.Fatalf("`zzz` is not a column of this entity, got: %v", err)
	}
}

// An annotation that leaves the row open claims fields the columns do not
// give, the same claim the unannotated entity's uses made.
func TestAnEntityTypeCannotBeMoreGeneralThanItsColumns(t *testing.T) {
	const define = `
notes =
    Entity.define
        { name = "notes"
        , columns = { id = Entity.serial, body = Entity.text Entity.notNull }
        , uniques = []
        }
`
	for _, annotation := range []string{
		"notes : Entity a",
		"notes : Entity { r | id : Int, body : String }",
		"notes : Entity Int",
	} {
		_, err := checkSource(t, "module M exposing (..)\n\n"+annotation+define+readsZzz)
		if err == nil {
			t.Errorf("%s: every row of notes holds exactly id and body", annotation)
		}
	}
	if _, err := checkSource(t, "module M exposing (..)\n\nnotes : "+notesRow+define); err != nil {
		t.Fatalf("the row the columns describe: %v", err)
	}
}

// A columns record this module never learns leaves nothing to say what the
// rows hold, and the type would leave the module as `Entity a`.
func TestTheColumnsOfAnEntityMustBeKnownWhereItIsDefined(t *testing.T) {
	for name, src := range map[string]string{
		"never called": `
define cols =
    Entity.define { name = "notes", columns = cols, uniques = [] }
`,
		"annotated over any columns": `
define : c -> Entity a
define cols =
    Entity.define { name = "notes", columns = cols, uniques = [] }
`,
	} {
		_, err := checkSource(t, "module M exposing (..)\n"+src)
		if err == nil || !strings.Contains(err.Error(), "not known here") {
			t.Errorf("%s: want the columns refused as unknown, got: %v", name, err)
		}
	}
	// A declared row is the program's own statement, compared with the
	// columns by the shape lint where it can read them.
	if _, err := checkSource(t, `module M exposing (..)

define : c -> Entity { id : Int }
define cols =
    Entity.define { name = "notes", columns = cols, uniques = [] }
`); err != nil {
		t.Fatalf("a declared row: %v", err)
	}
}

// With the row known, the shape lint holds an unannotated entity to its
// columns the way it holds an annotated one: here, a type with a constructor
// the enum column refuses.
func TestAnUnannotatedEntityIsCheckedAgainstItsColumns(t *testing.T) {
	src := `module M exposing (..)
` + statusUnion + `
rows =
    Entity.define
        { name = "rows"
        , columns =
            { id     = Entity.serial
            , status = Entity.enum [ Open, Closed ] Entity.notNull
            }
        , uniques = []
        }
`
	issues := lintWithTypes(t, src)
	if len(issues) == 0 {
		t.Fatal("the program can build `Pending` and the column refuses it")
	}
	if !strings.Contains(issues[0].Message, "Pending") {
		t.Errorf("the message must name the constructor: %s", issues[0].Message)
	}

	accepted := strings.Replace(src, "[ Open, Closed ]", "[ Open, Closed, Pending ]", 1)
	if issues := lintWithTypes(t, accepted); len(issues) > 0 {
		t.Fatalf("every constructor is accepted: %s", issues[0].Message)
	}
}

// A column built by a value declared further down is still a column: it is
// inferred before the entity, and its type joins the row.
func TestAColumnDeclaredElsewhereJoinsTheRow(t *testing.T) {
	res, err := checkSource(t, `module M exposing (..)

notes =
    Entity.define
        { name = "notes"
        , columns =
            { id   = Entity.serial
            , body = textColumn
            }
        , uniques = []
        }


textColumn =
    Entity.text Entity.notNull
`)
	if err != nil {
		t.Fatalf("a column may come from another value: %v", err)
	}
	if got := res.ValueTypes["notes"].String(); got != notesRow {
		t.Fatalf("notes : %s, want %s", got, notesRow)
	}
}

// The shape lint reads the columns record as written, and a column built by
// another value is one it cannot read. It is a column all the same: the
// runtime creates it, and a write, a read, a unique index or a key lookup
// that names it is not an error. Annotated or not, the program below runs.
func TestAColumnBuiltByAnotherValueIsAColumnToTheLint(t *testing.T) {
	const program = `
key =
    Entity.serial


textColumn =
    Entity.text Entity.notNull


notes =
    Entity.define
        { name = "notes"
        , columns = { id = key, body = textColumn }
        , uniques = [ [ "body" ] ]
        }


add : String -> Task Note
add body =
    Repo.create notes { body = body }


addBound : String -> Task Note
addBound body =
    let
        row =
            { body = body }
    in
    Repo.create notes row


rename : Int -> String -> Task (Maybe Note)
rename id body =
    Repo.update notes id { body = body }


one : Int -> Task (Maybe Note)
one id =
    Repo.findById notes id


bodies : () -> Task (List String)
bodies _ =
    Repo.all notes |> Task.map (List.map (\n -> n.body))
`
	const note = `
type alias Note =
    { id : Int, body : String }
`
	for name, src := range map[string]string{
		"unannotated": "module M exposing (..)\n" + note + program,
		"annotated": "module M exposing (..)\n" + note +
			strings.Replace(program, "\nnotes =", "\nnotes : Entity Note\nnotes =", 1),
	} {
		t.Run(name, func(t *testing.T) {
			for _, issue := range lintWithTypes(t, src) {
				t.Errorf("line %d: %s", issue.Pos.Line, issue.Message)
			}
		})
	}
}

// A column read through a value keeps every check a column written in place
// gets. The row below says `tag` may be missing while the column always holds
// a value: a `Just` written there is stored bare and read back as a String,
// and a checked `case` over it reaches "no case branch matched". Read through
// `textColumn` or not, that row is refused, and so is an enum column that
// refuses a constructor the program can build.
func TestAColumnReadThroughAValueKeepsItsChecks(t *testing.T) {
	maybeRow := `module M exposing (..)

type alias Tagged =
    { id : Int, tag : Maybe String }


textColumn =
    Entity.text Entity.notNull


tags : Entity Tagged
tags =
    Entity.define
        { name = "tags"
        , columns = { id = Entity.serial, tag = textColumn }
        , uniques = []
        }
`
	issues := lintWithTypes(t, maybeRow)
	if len(issues) == 0 || !strings.Contains(issues[0].Message, "optional") {
		t.Fatalf("a Maybe field over a column that always holds a value must be refused, got %v", issues)
	}

	enumRow := `module M exposing (..)
` + statusUnion + `
statusColumn =
    Entity.enum [ Open, Closed ] Entity.notNull


rows =
    Entity.define
        { name = "rows"
        , columns = { id = Entity.serial, status = statusColumn }
        , uniques = []
        }
`
	issues = lintWithTypes(t, enumRow)
	if len(issues) == 0 || !strings.Contains(issues[0].Message, "Pending") {
		t.Fatalf("the column refuses `Pending`, which the program can build, got %v", issues)
	}
}

// A column built in a way the lint does not read has no kind, no key and no
// accepted constructors to check anything against, so the entity is refused
// with the column named, rather than registered with a hole in it.
func TestAColumnTheLintCannotReadIsRefused(t *testing.T) {
	src := `module M exposing (..)

type alias Note =
    { id : Int, body : String }


column : Bool -> Column String
column _ =
    Entity.text Entity.notNull


notes : Entity Note
notes =
    Entity.define
        { name = "notes"
        , columns = { id = Entity.serial, body = column True }
        , uniques = []
        }
`
	issues := lintWithTypes(t, src)
	if len(issues) != 1 {
		t.Fatalf("want one issue naming `body`, got %v", issues)
	}
	if !strings.Contains(issues[0].Message, `"body"`) || !strings.Contains(issues[0].Message, "builder") {
		t.Errorf("the message must name the column and say how to write it: %s", issues[0].Message)
	}
}
