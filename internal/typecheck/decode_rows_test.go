package typecheck

import (
	"strings"
	"testing"

	"mar/internal/ast"
	"mar/internal/parser"
)

// A value read from outside holds exactly the fields its type names. These
// tests pin that rule at the checker, where the shape every runtime decodes
// against is decided: a record rest nobody chooses is closed at the decode; a
// decode whose record names no field is refused, because closed it is always
// empty; and a decode whose type a definition lets each use choose is
// refused, because the decode site cannot know the fields.

const decodeRowsUsers = `

type Role
    = Member
    | Admin


type alias User =
    { id : Int
    , email : String
    , displayName : String
    , role : Role
    }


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
`

// decodeShapes checks src and returns the shape stamped on each JSON.decode,
// in source order (nil where the node carries none).
func decodeShapes(t *testing.T, src string) []*ast.WireShape {
	t.Helper()
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	var out []*ast.WireShape
	for _, d := range mod.Decls {
		v, ok := d.(*ast.ValueDecl)
		if !ok {
			continue
		}
		for _, q := range collect[*ast.EQualified](v.Body) {
			if joinName(q.Module, q.Name) == "JSON.decode" {
				out = append(out, q.Wire)
			}
		}
	}
	return out
}

func recordFieldNames(s *ast.WireShape) []string {
	var out []string
	for _, f := range s.Fields {
		out = append(out, f.Name)
	}
	return out
}

// A member's raw JSON decoded and handed to Repo.update, which writes every
// field the record holds, would let the member set their own role. A Repo
// write takes any record, so the decode's type is a record whose rest nobody
// chooses. The rest is closed: the shape is a record with exactly the fields
// the handler names, so `role` and `email` are dropped on the way in.
func TestARecordRestNobodyChoosesIsClosedAtTheDecode(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"the handler reads one field first", `
renameMe : String -> Task (Maybe User)
renameMe raw =
    case JSON.decode raw of
        Ok edit ->
            if edit.displayName == "" then
                Task.succeed Nothing

            else
                Repo.update users 1 edit

        Err _ ->
            Task.succeed Nothing
`},
		// An unannotated helper has one type inside its own module, so the
		// decode's variable becomes part of `toMaybe`'s type here. Only
		// other modules use `toMaybe` at types of their own, and they never
		// see this value: nobody chooses the rest of this record either.
		{"through an unannotated helper defined beside it", `
toMaybe r =
    case r of
        Ok v ->
            Just v

        Err _ ->
            Nothing


renameMe : String -> Task (Maybe User)
renameMe raw =
    case toMaybe (JSON.decode raw) of
        Just edit ->
            if edit.displayName == "" then
                Task.succeed Nothing

            else
                Repo.update users 1 edit

        Nothing ->
            Task.succeed Nothing
`},
		{"passed to an unannotated apply", `
apply f x =
    f x


renameMe : String -> Task (Maybe User)
renameMe raw =
    case apply JSON.decode raw of
        Ok edit ->
            if edit.displayName == "" then
                Task.succeed Nothing

            else
                Repo.update users 1 edit

        Err _ ->
            Task.succeed Nothing
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shapes := decodeShapes(t, "module M exposing (..)\n"+decodeRowsUsers+tc.body)
			if len(shapes) != 1 {
				t.Fatalf("want one JSON.decode, got %d", len(shapes))
			}
			s := shapes[0]
			if s == nil || s.Kind != ast.WireRecord {
				t.Fatalf("the decode must carry a record shape, got %+v", s)
			}
			if s.Open {
				t.Fatal("a record rest nobody chooses must be closed: an open shape keeps role and email")
			}
			if got := strings.Join(recordFieldNames(s), ","); got != "displayName" {
				t.Fatalf("fields = %q, want displayName", got)
			}
		})
	}
}

// A decode whose record names no field, with nothing on the way reading one,
// can only give the empty record: its rest is closed where the text is read.
// Handed to a Repo write or filter, it would change nothing, insert nothing,
// or match every row, whatever the text holds. The checker refuses it and asks
// for the annotation that names the fields.
func TestADecodeIntoARecordThatNamesNoFieldIsRefused(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"the value only reaches Repo.update", `
importMe : String -> Task (Maybe User)
importMe raw =
    case JSON.decode raw of
        Ok edit ->
            Repo.update users 1 edit

        Err _ ->
            Task.succeed Nothing
`},
		{"through Repo.create", `
plant : String -> Task (Maybe User)
plant raw =
    case JSON.decode raw of
        Ok row ->
            Task.map Just (Repo.create users row)

        Err _ ->
            Task.succeed Nothing
`},
		{"as a Repo.findBy filter", `
search : String -> Task (List User)
search raw =
    case JSON.decode raw of
        Ok filter ->
            Repo.findBy users filter

        Err _ ->
            Task.succeed []
`},
		{"through an unannotated helper defined beside it", `
toMaybe r =
    case r of
        Ok v ->
            Just v

        Err _ ->
            Nothing


importMe : String -> Task (Maybe User)
importMe raw =
    case toMaybe (JSON.decode raw) of
        Just edit ->
            Repo.update users 1 edit

        Nothing ->
            Task.succeed Nothing
`},
		{"passed to an unannotated apply", `
apply f x =
    f x


importMe : String -> Task (Maybe User)
importMe raw =
    case apply JSON.decode raw of
        Ok edit ->
            Repo.update users 1 edit

        Err _ ->
            Task.succeed Nothing
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mod, err := parser.Parse("module M exposing (..)\n" + decodeRowsUsers + tc.body)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			_, err = CheckModule(mod)
			if err == nil {
				t.Fatal("this type-checked, and its decode always gives the empty record")
			}
			for _, w := range []string{
				"reads a record whose type names no field",
				"`decodeEdit : String -> Result String { displayName : String }`",
			} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the message does not say %q:\n%v", w, err)
				}
			}
		})
	}
}

// A decode nothing reads inside stays unpinned: its value can only be passed
// on, and a Repo write cannot take it, because a Repo write needs a record.
func TestADecodeNothingReadsStaysUnpinned(t *testing.T) {
	shapes := decodeShapes(t, `module M exposing (..)


echo : String -> String
echo raw =
    case JSON.decode raw of
        Ok v ->
            JSON.encode v

        Err e ->
            e
`)
	if len(shapes) != 1 || shapes[0] != nil {
		t.Fatalf("an unpinned decode carries no shape, got %+v", shapes)
	}
}

// A decode whose type a definition lets each use choose cannot know the
// fields: one use may read a field another never names. It is refused, and
// the message names the definition and the annotation to write.
func TestADecodeWhoseTypeEachUseChoosesIsRefused(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want []string
	}{
		{"an annotated helper over any type", `
decodeAs : String -> Result String a
decodeAs s =
    JSON.decode s


importMe : String -> Task (Maybe User)
importMe raw =
    case decodeAs raw of
        Ok edit ->
            Repo.update users 1 edit

        Err _ ->
            Task.succeed Nothing
`, []string{"each use of `decodeAs` chooses", "`decodeAs : String -> Result String YourType`"}},
		{"a helper over a record with some fields named", `
parseAtLeastId : String -> Result String { a | id : Int }
parseAtLeastId s =
    JSON.decode s
`, []string{"each use of `parseAtLeastId` chooses", "`parseAtLeastId : String -> Result String { id : Int }`"}},
		{"an unannotated helper", `
parse s =
    JSON.decode s


name : String -> String
name raw =
    case parse raw of
        Ok r ->
            r.displayName

        Err e ->
            e
`, []string{"each use of `parse` chooses", "Give `parse` an annotation", "`parse : String -> Result String { displayName : String }`"}},
		{"an unannotated helper whose type names no field", `
dec =
    JSON.decode


importMe : String -> Task (Maybe User)
importMe raw =
    case dec raw of
        Ok edit ->
            Repo.update users 1 edit

        Err _ ->
            Task.succeed Nothing
`, []string{"each use of `dec` chooses", "`dec : String -> Result String YourType`"}},
		{"a let binding", `
name : String -> String
name raw =
    let
        parsed =
            JSON.decode raw
    in
    case parsed of
        Ok r ->
            r.displayName

        Err e ->
            e
`, []string{"each use of `parsed` chooses", "cannot carry a type annotation", "`decodeParsed : String -> Result String YourType`"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mod, err := parser.Parse("module M exposing (..)\n" + decodeRowsUsers + tc.src)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			_, err = CheckModule(mod)
			if err == nil {
				t.Fatal("this type-checked; the decode site cannot know which fields its uses read")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the message does not say %q:\n%v", w, err)
				}
			}
		})
	}
}

// Writing the type out is the fix the message asks for, and it type-checks.
func TestADecodeHelperWithItsTypeWrittenOutIsAccepted(t *testing.T) {
	shapes := decodeShapes(t, "module M exposing (..)\n"+decodeRowsUsers+`
parse : String -> Result String { displayName : String }
parse s =
    JSON.decode s
`)
	if len(shapes) != 1 || shapes[0] == nil || shapes[0].Open {
		t.Fatalf("want one closed record shape, got %+v", shapes)
	}
}

// A Service.call inside a helper polymorphic over a record's rest hands each
// caller a response whose other fields that caller chose and reads, and the
// server sent them: the response shape keeps them. Only JSON.decode is refused
// in that position, because only a decode reads text nothing typed wrote.
func TestAResponseInAHelperOverARecordRestKeepsTheRest(t *testing.T) {
	mod, err := parser.Parse(`module M exposing (..)


fetch : Service () { r | id : Int } -> (Result Service.Error { r | id : Int } -> msg) -> Cmd msg
fetch svc toMsg =
    Service.call svc () toMsg
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	var shape *ast.WireShape
	for _, d := range mod.Decls {
		if v, ok := d.(*ast.ValueDecl); ok {
			for _, q := range collect[*ast.EQualified](v.Body) {
				if joinName(q.Module, q.Name) == "Service.call" {
					shape = q.Wire
				}
			}
		}
	}
	if shape == nil || shape.Kind != ast.WireRecord || !shape.Open {
		t.Fatalf("the response of a helper over a record rest keeps the rest, got %+v", shape)
	}
}

// JSON.decode reads the type to decode into from the place it is written, and
// the shape the runtimes decode against is written onto that occurrence of the
// qualified name. The same builtin reached under another name would decode
// with no shape and keep every key, so every other name for it is refused,
// whether the decode's type is concrete or each use chooses it.
func TestJSONDecodeUnderAnotherNameIsRefused(t *testing.T) {
	const handler = `
importMe : String -> Task (Maybe User)
importMe raw =
    case DECODE raw of
        Ok edit ->
            Repo.update users 1 edit

        Err _ ->
            Task.succeed Nothing
`
	cases := []struct {
		name, imports, src, want string
	}{
		{"a name an import exposes", "import JSON exposing (decode)\n", strings.Replace(handler, "DECODE", "decode", 1),
			"`decode` is `JSON.decode` under another name. Write `JSON.decode` here."},
		{"a name an import exposing everything brings in", "import JSON exposing (..)\n", strings.Replace(handler, "DECODE", "decode", 1),
			"`decode` is `JSON.decode` under another name. Write `JSON.decode` here."},
		{"the internal name", "", strings.Replace(handler, "DECODE", "jsonDecode", 1),
			"`jsonDecode` is the internal name of `JSON.decode`. Write `JSON.decode` here."},
		{"another module's qualifier", "import JSON exposing (decode)\n", strings.Replace(handler, "DECODE", "Other.decode", 1),
			"`Other.decode` is `JSON.decode` under another name. Write `JSON.decode` here."},
		{"inside a helper each use chooses the type of", "import JSON exposing (decode)\n", `
parse : String -> Result String a
parse s =
    decode s
`, "`decode` is `JSON.decode` under another name. Write `JSON.decode` here."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mod, err := parser.Parse("module M exposing (..)\n\n" + tc.imports + decodeRowsUsers + tc.src)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			_, err = CheckModule(mod)
			if err == nil {
				t.Fatal("this type-checked, and its decode would keep every key")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the message does not say %q:\n%v", tc.want, err)
			}
		})
	}
}

// Service.call and Auth read their type at the occurrence too, so the same
// holds for them: written another way, the response would go unchecked.
func TestAWireBuiltinUnderAnotherNameIsRefused(t *testing.T) {
	cases := []struct {
		name, src, want string
	}{
		{"Service.call exposed", `module M exposing (..)

import Service exposing (call)


fetch : Service () Int -> (Result Service.Error Int -> msg) -> Cmd msg
fetch svc toMsg =
    call svc () toMsg
`, "`call` is `Service.call` under another name. Write `Service.call` here."},
		{"Auth.me by its internal name", `module M exposing (..)


type alias Me =
    { id : Int, email : String }


who : (Result String (Maybe Me) -> msg) -> Cmd msg
who toMsg =
    authMe toMsg
`, "`authMe` is the internal name of `Auth.me`. Write `Auth.me` here."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mod, err := parser.Parse(tc.src)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			_, err = CheckModule(mod)
			if err == nil {
				t.Fatal("this type-checked, and the occurrence carries no shape")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the message does not say %q:\n%v", tc.want, err)
			}
		})
	}
}

// A name of the program's own hides the builtin, as any binding does: a
// parameter, a `let` binding or a top-level definition called `decode` or
// `jsonDecode` is that definition and nothing else.
func TestANameOfTheProgramsOwnIsNotTheBuiltin(t *testing.T) {
	mod, err := parser.Parse(`module M exposing (..)

import JSON exposing (decode)


decode : String -> Int
decode s =
    String.length s


twice : (String -> Int) -> Int
twice decode =
    decode "x" + decode "y"


three : Int
three =
    let
        jsonDecode =
            String.length
    in
    jsonDecode "abc"
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := CheckModule(mod); err != nil {
		t.Fatalf("a name the program defines was taken for the builtin: %v", err)
	}
}

// Every builtin that reads its type where it is written has an internal name,
// so the refusal knows each one under that name too.
func TestEveryWireBuiltinIsKnownByItsInternalName(t *testing.T) {
	if len(wireBuiltinOf) != len(wireBuiltins) {
		t.Fatalf("internal names known for %d of %d builtins: %v", len(wireBuiltinOf), len(wireBuiltins), wireBuiltinOf)
	}
}
