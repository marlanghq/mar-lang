// Package ast defines the Mar (Elm-style) abstract syntax tree.
//
// Every node carries position info (line/column) from its first significant
// token. Nodes are immutable values produced by the parser.
package ast

// Pos identifies a source position. Line and Column are 1-indexed.
type Pos struct {
	Line   int
	Column int
}

// --- Module ---

// Module is the top-level unit. One module per source file.
type Module struct {
	Pos      Pos
	Name     ModuleName // e.g. ["Posts", "Backend"]
	Exposing Exposing
	Imports  []Import
	Decls    []Decl

	// elaborated records that the typechecker has run its elaboration
	// pass over this tree. See MarkElaborated.
	elaborated bool
}

// MarkElaborated is called by the typechecker once it has written its
// decisions back into the tree: which integer literals became Decimals,
// which reference resolved to which native implementation, and what order
// the value declarations must be evaluated in.
//
// None of that is recoverable from the tree alone. Types are erased at the
// runtime boundary, no runtime package imports the typechecker, so an
// unelaborated tree is not merely under-optimised, it is *wrong*: it will
// hand Eval an Int where the checker proved a Decimal, or evaluate values
// in an order that reads placeholders. The failure is a disagreement
// between the two halves of the compiler, which surfaces far from its
// cause (`+: expected Int` on `1 + 1.50` was the first one).
//
// Marking it is what lets the evaluating side refuse the tree instead of
// running it and producing a plausible wrong answer.
func (m *Module) MarkElaborated() { m.elaborated = true }

// IsElaborated reports whether the typechecker has finished with this tree.
// Anything that evaluates or serializes a module must refuse when this is
// false.
func (m *Module) IsElaborated() bool { return m.elaborated }

// ModuleName is a dotted identifier path: ["Foo", "Bar"] for "Foo.Bar".
type ModuleName []string

// Exposing controls what a module exposes from itself or imports from another.
type Exposing struct {
	Pos   Pos
	All   bool          // exposing (..)
	Items []ExposedItem // exposing (a, B, C(..))
}

// ExposedItem is a single name in an exposing list.
type ExposedItem struct {
	Pos  Pos
	Name string // "foo" (value) or "Foo" (type)
	Open bool   // true if "Foo(..)": exposes type and all constructors
}

// --- Imports ---

type Import struct {
	Pos      Pos
	Module   ModuleName
	Alias    string   // "" if no alias (import Foo as F)
	Exposing Exposing // empty if no exposing clause
}

// --- Top-level declarations ---

// Decl is one of TypeAliasDecl, CustomTypeDecl, AnnotationDecl, ValueDecl, PortDecl.
type Decl interface {
	declNode()
	Position() Pos
}

// TypeAliasDecl is a type alias: type alias Foo a = ...
type TypeAliasDecl struct {
	Pos    Pos
	Name   string
	Params []string // type parameters: ["a", "b"] for `type alias Foo a b = ...`
	Body   TypeExpr
}

func (d *TypeAliasDecl) declNode()     {}
func (d *TypeAliasDecl) Position() Pos { return d.Pos }

// CustomTypeDecl is a custom type: type Foo a = A | B Int | C String String
type CustomTypeDecl struct {
	Pos          Pos
	Name         string
	Params       []string
	Constructors []Constructor
}

func (d *CustomTypeDecl) declNode()     {}
func (d *CustomTypeDecl) Position() Pos { return d.Pos }

type Constructor struct {
	Pos  Pos
	Name string
	Args []TypeExpr // payload types; empty for tag-only
}

// AnnotationDecl is a type annotation: foo : Int -> String
// Stored separately from ValueDecl so the parser can pair them up.
type AnnotationDecl struct {
	Pos  Pos
	Name string
	Type TypeExpr
}

func (d *AnnotationDecl) declNode()     {}
func (d *AnnotationDecl) Position() Pos { return d.Pos }

// ValueDecl is a value or function definition: foo x y = expr
// Function params are desugared into nested lambdas at parse time? Or kept here?
// We keep them explicit for better error messages.
type ValueDecl struct {
	Pos    Pos
	Name   string
	Params []Pattern
	Body   Expr

	// Dicts names the hidden parameters this definition takes ahead of
	// Params, one per `number` variable its value depends on: a definition
	// such as `double x = x * 2`, used at Int in one place and at Decimal in
	// another, needs to be told which one each time, because the literal 2
	// is a different value in each. Set by the typechecker's elaboration; the
	// parser never sets it.
	//
	// A top-level definition with Dicts is bound twice by every runtime:
	// under Name, at Int, which is the value every caller that wants Int
	// reads (and the only one Go code that looks a definition up by name
	// sees); and under PolyName(Name), as the function of the dictionaries,
	// which a reference that passes anything else calls (EVar.Impl + Dicts).
	Dicts []string
}

// PolyName is the name under which a top-level definition with dictionaries
// is bound as the function of them (ValueDecl.Dicts). `$` cannot occur in a
// Mar identifier, so it names nothing a program can write.
func PolyName(name string) string {
	return name + "$number"
}

func (d *ValueDecl) declNode()     {}
func (d *ValueDecl) Position() Pos { return d.Pos }

// RuntimeBody is the expression a runtime evaluates to get this
// definition's value: the body, as a function of the hidden dictionary
// parameters first and then of the definition's own, when it has either.
func (d *ValueDecl) RuntimeBody() Expr {
	params := RuntimeParams(d.Dicts, d.Params)
	if len(params) == 0 {
		return d.Body
	}
	return &ELambda{Pos: d.Pos, Params: params, Body: d.Body}
}

// RuntimeParams is a definition's parameter list as the runtimes see it:
// one name per hidden dictionary parameter, then the parameters written in
// the source.
func RuntimeParams(dicts []string, params []Pattern) []Pattern {
	if len(dicts) == 0 {
		return params
	}
	out := make([]Pattern, 0, len(dicts)+len(params))
	for _, name := range dicts {
		out = append(out, &PVar{Name: name})
	}
	return append(out, params...)
}

// PortDecl is a port declaration: port foo : SomeType (rare; placeholder)
type PortDecl struct {
	Pos  Pos
	Name string
	Type TypeExpr
}

func (d *PortDecl) declNode()     {}
func (d *PortDecl) Position() Pos { return d.Pos }

// --- Type expressions ---

// TypeExpr is a type appearing in annotations, aliases, constructors.
type TypeExpr interface {
	typeNode()
	Position() Pos
}

// TypeVar is a lowercase type variable: a, b, msg.
type TypeVar struct {
	Pos  Pos
	Name string
}

func (t *TypeVar) typeNode()     {}
func (t *TypeVar) Position() Pos { return t.Pos }

// TypeCon is an uppercase, possibly qualified type constructor: Int, String, MyType.
// May be applied to args: List a, Result e a.
type TypeCon struct {
	Pos    Pos
	Module ModuleName // empty if unqualified
	Name   string
	Args   []TypeExpr
}

func (t *TypeCon) typeNode()     {}
func (t *TypeCon) Position() Pos { return t.Pos }

// TypeArrow is a function type: a -> b
type TypeArrow struct {
	Pos  Pos
	From TypeExpr
	To   TypeExpr
}

func (t *TypeArrow) typeNode()     {}
func (t *TypeArrow) Position() Pos { return t.Pos }

// TypeRecord is a record type: { a : Int, b : String }, or { r | a : Int } for row polymorphism.
type TypeRecord struct {
	Pos     Pos
	Extends string // "" if not extending; "r" for { r | ... }
	Fields  []TypeRecField
}

type TypeRecField struct {
	Pos  Pos
	Name string
	Type TypeExpr
}

func (t *TypeRecord) typeNode()     {}
func (t *TypeRecord) Position() Pos { return t.Pos }

// TypeTuple is a tuple type with n >= 2 members: (Int, String).
type TypeTuple struct {
	Pos     Pos
	Members []TypeExpr
}

func (t *TypeTuple) typeNode()     {}
func (t *TypeTuple) Position() Pos { return t.Pos }

// TypeUnit is () used as a type.
type TypeUnit struct {
	Pos Pos
}

func (t *TypeUnit) typeNode()     {}
func (t *TypeUnit) Position() Pos { return t.Pos }

// --- Patterns (for function params, case branches, let bindings) ---

type Pattern interface {
	patNode()
	Position() Pos
}

// PVar is a pattern that binds a variable: x.
type PVar struct {
	Pos  Pos
	Name string
}

func (p *PVar) patNode()      {}
func (p *PVar) Position() Pos { return p.Pos }

// PWildcard is the wildcard pattern, _.
type PWildcard struct {
	Pos Pos
}

func (p *PWildcard) patNode()      {}
func (p *PWildcard) Position() Pos { return p.Pos }

// PInt is a literal pattern (also covers PString / PFloat literals).
type PInt struct {
	Pos   Pos
	Value int64
}

func (p *PInt) patNode()      {}
func (p *PInt) Position() Pos { return p.Pos }

type PString struct {
	Pos   Pos
	Value string
}

func (p *PString) patNode()      {}
func (p *PString) Position() Pos { return p.Pos }

// PChar is a char literal pattern: `case c of 'a' -> ...`. Compared by
// rune equality at match time.
type PChar struct {
	Pos   Pos
	Value rune
}

func (p *PChar) patNode()      {}
func (p *PChar) Position() Pos { return p.Pos }

// PCtor is a constructor pattern: Just x, Ok value, MyTag a b.
type PCtor struct {
	Pos    Pos
	Module ModuleName
	Name   string
	Args   []Pattern
}

func (p *PCtor) patNode()      {}
func (p *PCtor) Position() Pos { return p.Pos }

// PTuple is a tuple pattern: (a, b).
type PTuple struct {
	Pos     Pos
	Members []Pattern
}

func (p *PTuple) patNode()      {}
func (p *PTuple) Position() Pos { return p.Pos }

// PRecord destructures record fields: { a, b, c }.
type PRecord struct {
	Pos    Pos
	Fields []string
}

func (p *PRecord) patNode()      {}
func (p *PRecord) Position() Pos { return p.Pos }

// PUnit is the unit pattern, ().
type PUnit struct {
	Pos Pos
}

func (p *PUnit) patNode()      {}
func (p *PUnit) Position() Pos { return p.Pos }

// PList is an explicit list pattern: [], [a], [a, b].
type PList struct {
	Pos      Pos
	Elements []Pattern
}

func (p *PList) patNode()      {}
func (p *PList) Position() Pos { return p.Pos }

// PCons is a cons pattern: head :: tail.
type PCons struct {
	Pos  Pos
	Head Pattern
	Tail Pattern
}

func (p *PCons) patNode()      {}
func (p *PCons) Position() Pos { return p.Pos }

// --- Expressions ---

type Expr interface {
	exprNode()
	Position() Pos
}

// EInt is a literal expression (also covers EString / EChar literals).
//
// Every expression node carries an unexported `end` position alongside
// its start `Pos`, stamped by the parser. Read it with EndOf and the
// pair (Position, EndOf) gives the node's full source span for precise
// caret / underline rendering. The field is unexported so it never
// leaks into AST serialization or reflection; the parser sets it via
// SetEnd.
type EInt struct {
	Pos   Pos
	Value int64
	end   Pos

	// AsDecimal is set by the typechecker's elaboration pass when this
	// literal's context resolved its `number` variable to Decimal, so
	// `price : Decimal` / `price = 1` yields a Decimal at runtime. The
	// parser never sets it; the runtimes read it. Rewriting the flag
	// rather than swapping in an EDecimal node keeps the rewrite to one
	// field, and since the serializer walks this same AST the decision
	// reaches every runtime without a second implementation.
	AsDecimal bool

	// Dict is set instead when the context left the literal's type a
	// `number` variable that the enclosing definition is polymorphic over:
	// it names that definition's dictionary parameter (ValueDecl.Dicts,
	// LetBinding.Dicts), and the runtimes apply it to the integer to get the
	// member the caller asked for.
	Dict string
}

func (e *EInt) exprNode()     {}
func (e *EInt) Position() Pos { return e.Pos }

// EDecimal is an exact base-10 literal like 12.50. Coef holds the digit
// string with the point removed ("1250"), Scale the number of digits
// after it (2). A string, not an int64: the coefficient may carry up
// to 34 significant digits. Literals are unsigned; minus arrives as
// ENegate around the node.
type EDecimal struct {
	Pos   Pos
	Coef  string
	Scale int
	end   Pos
}

func (e *EDecimal) exprNode()     {}
func (e *EDecimal) Position() Pos { return e.Pos }

type EString struct {
	Pos   Pos
	Value string
	end   Pos
}

func (e *EString) exprNode()     {}
func (e *EString) Position() Pos { return e.Pos }

// EChar is a single Unicode scalar literal: 'a', '\n', '\u{1F600}'.
// Value is the rune (int32). The lexer carries the decoded character
// as a UTF-8 string in Token.Value; the parser decodes the single
// rune. Used together with TChar in the typechecker and VChar (Go) /
// VChar (JS) / .char (Swift) at runtime.
type EChar struct {
	Pos   Pos
	Value rune
	end   Pos
}

func (e *EChar) exprNode()     {}
func (e *EChar) Position() Pos { return e.Pos }

// EVar is an unqualified value reference: foo, foo'.
type EVar struct {
	Pos  Pos
	Name string
	end  Pos

	// Impl is the sibling of EInt.AsDecimal for a *reference*: when one
	// name stands for several implementations, the elaboration writes down
	// which one this occurrence resolved to, and the runtimes look that up
	// instead of Name. Empty means "resolve Name as usual". See
	// EQualified.Impl.
	Impl string

	// Dicts are the arguments this occurrence passes to the definition's
	// hidden `number` parameters (ValueDecl.Dicts, LetBinding.Dicts), in
	// their order: the instantiation the checker chose here, carried to the
	// runtime. Empty for a definition that takes none.
	Dicts []NumDict
}

func (e *EVar) exprNode()     {}
func (e *EVar) Position() Pos { return e.Pos }

// EQualified is a qualified reference: Module.foo.
type EQualified struct {
	Pos    Pos
	Module ModuleName
	Name   string
	end    Pos

	// Impl names the implementation the typechecker picked for this
	// occurrence, or "" to resolve Module.Name normally. A definition that
	// takes `number` dictionaries (ValueDecl.Dicts) is read in its
	// polymorphic form by every reference that passes anything but Int;
	// `List.sum : List number -> number` has two zeroes, VInt 0 and
	// Decimal 0, so the same reference reads the native that takes the
	// dictionary (stdnames.ListSumWithDict). Every name Impl holds contains
	// a `$`, which no Mar identifier can, so no definition of the program
	// can hide what Impl points at.
	Impl string

	// Dicts: see EVar.Dicts. A definition imported from another module
	// takes its hidden parameters the same way.
	Dicts []NumDict

	// Wire is the shape a decoded value has to have to be the type this
	// occurrence promises, or nil when there is nothing to assert.
	//
	// `JSON.decode "..."` is typed `Result String User` at the CALL SITE
	// and nowhere else, so the type is gone by the time the decoder runs
	// and the decoder answered `Ok` for every input that was valid JSON —
	// `Ok 42` at type `Result String User`, and then reading `.name` off
	// it died inside the runtime. Writing the shape onto the occurrence is
	// how the call site's type survives to meet the string it decodes.
	Wire *WireShape
}

func (e *EQualified) exprNode()     {}
func (e *EQualified) Position() Pos { return e.Pos }

// ECtor is a constructor reference, uppercase and possibly qualified: Just, Ok, MyTag.
type ECtor struct {
	Pos    Pos
	Module ModuleName
	Name   string
	end    Pos
}

func (e *ECtor) exprNode()     {}
func (e *ECtor) Position() Pos { return e.Pos }

// EFieldAccessor is .foo, a function of type { r | foo : a } -> a.
type EFieldAccessor struct {
	Pos   Pos
	Field string
	end   Pos
}

func (e *EFieldAccessor) exprNode()     {}
func (e *EFieldAccessor) Position() Pos { return e.Pos }

// EFieldAccess reads a field: expr.foo.
type EFieldAccess struct {
	Pos    Pos
	Record Expr
	Field  string
	end    Pos
}

func (e *EFieldAccess) exprNode()     {}
func (e *EFieldAccess) Position() Pos { return e.Pos }

// EApp is a single application, f x; chained calls become nested EApp.
type EApp struct {
	Pos Pos
	Fn  Expr
	Arg Expr
	end Pos
}

func (e *EApp) exprNode()     {}
func (e *EApp) Position() Pos { return e.Pos }

// EBinop is e1 OP e2, kept as a binary node before precedence resolution.
type EBinop struct {
	Pos   Pos
	Op    string
	Left  Expr
	Right Expr
	end   Pos
}

func (e *EBinop) exprNode()     {}
func (e *EBinop) Position() Pos { return e.Pos }

// ELambda is a lambda: \x y -> body.
type ELambda struct {
	Pos    Pos
	Params []Pattern
	Body   Expr
	end    Pos
}

func (e *ELambda) exprNode()     {}
func (e *ELambda) Position() Pos { return e.Pos }

// EIf is a conditional: if c then t else e.
type EIf struct {
	Pos  Pos
	Cond Expr
	Then Expr
	Else Expr
	end  Pos
}

func (e *EIf) exprNode()     {}
func (e *EIf) Position() Pos { return e.Pos }

// ECase is a case expression: case e of branches.
type ECase struct {
	Pos      Pos
	Subject  Expr
	Branches []CaseBranch
	end      Pos
}

type CaseBranch struct {
	Pos     Pos
	Pattern Pattern
	Body    Expr
}

func (e *ECase) exprNode()     {}
func (e *ECase) Position() Pos { return e.Pos }

// ELet is a let expression: let bindings in body.
type ELet struct {
	Pos      Pos
	Bindings []LetBinding
	Body     Expr
	end      Pos
}

// LetBinding is either a value binding (=) or an effect bind (<-).
type LetBinding struct {
	Pos        Pos
	Pattern    Pattern
	Annotation TypeExpr // optional; may be nil
	Body       Expr
	IsBind     bool // true for "x <- effect" (effect bind), false for "x = expr"

	// Dicts: see ValueDecl.Dicts. A `let` binding is polymorphic like a
	// top-level one, so `inc = \x -> x + 1` takes a dictionary parameter
	// when it is used at a type its own body does not fix. Its uses are all
	// in the same body, so it takes one only for a variable some use puts
	// at Decimal or hands a dictionary to; a binding used at Int throughout
	// takes none. Unlike a top-level definition it is bound once, as the
	// function of its dictionaries, and each use applies it.
	Dicts []string
}

// NumDict is the argument passed for one hidden `number` parameter: either
// the enclosing definition's own parameter, passed along by name, or one of
// the two members, when the checker resolved the type at this occurrence.
// At run time a dictionary is the function that turns an integer literal
// into that member: the identity for Int, Decimal.fromInt for Decimal.
type NumDict struct {
	// Param names an enclosing dictionary parameter; empty for a constant.
	Param string
	// Decimal picks the member of a constant: Decimal when true, Int when
	// false. Ignored when Param is set.
	Decimal bool
}

func (e *ELet) exprNode()     {}
func (e *ELet) Position() Pos { return e.Pos }

// RuntimeBody is the expression a runtime evaluates for this binding: its
// body, as a function of its hidden dictionary parameters when it has any.
func (b *LetBinding) RuntimeBody() Expr {
	if len(b.Dicts) == 0 {
		return b.Body
	}
	return &ELambda{Pos: b.Pos, Params: RuntimeParams(b.Dicts, nil), Body: b.Body}
}

// ETuple is a tuple used as an expression: (a, b).
type ETuple struct {
	Pos     Pos
	Members []Expr
	end     Pos
}

func (e *ETuple) exprNode()     {}
func (e *ETuple) Position() Pos { return e.Pos }

// EList is a list literal: [a, b, c].
type EList struct {
	Pos      Pos
	Elements []Expr
	end      Pos
}

func (e *EList) exprNode()     {}
func (e *EList) Position() Pos { return e.Pos }

// ERecord is a record literal: { a = 1, b = 2 }.
type ERecord struct {
	Pos    Pos
	Fields []RecField
	end    Pos
}

type RecField struct {
	Pos   Pos
	Name  string
	Value Expr
}

func (e *ERecord) exprNode()     {}
func (e *ERecord) Position() Pos { return e.Pos }

// ERecordUpdate is a record update: { record | field = newValue, other = ... }.
type ERecordUpdate struct {
	Pos    Pos
	Record Expr // typically EVar; could be field access too
	Fields []RecField
	end    Pos
}

func (e *ERecordUpdate) exprNode()     {}
func (e *ERecordUpdate) Position() Pos { return e.Pos }

// EUnit is the unit expression, ().
type EUnit struct {
	Pos Pos
	end Pos
}

func (e *EUnit) exprNode()     {}
func (e *EUnit) Position() Pos { return e.Pos }

// ENegate is unary minus: -expr.
type ENegate struct {
	Pos   Pos
	Inner Expr
	end   Pos
}

func (e *ENegate) exprNode()     {}
func (e *ENegate) Position() Pos { return e.Pos }

// SetEnd stamps an expression's source-span end (the position just past
// its last token). The parser calls this as it finishes each node;
// EndOf reads it back. Centralized here so the field can stay
// unexported.
func SetEnd(e Expr, end Pos) {
	switch n := e.(type) {
	case *EInt:
		n.end = end
	case *EDecimal:
		n.end = end
	case *EString:
		n.end = end
	case *EChar:
		n.end = end
	case *EVar:
		n.end = end
	case *EQualified:
		n.end = end
	case *ECtor:
		n.end = end
	case *EFieldAccessor:
		n.end = end
	case *EFieldAccess:
		n.end = end
	case *EApp:
		n.end = end
	case *EBinop:
		n.end = end
	case *ELambda:
		n.end = end
	case *EIf:
		n.end = end
	case *ECase:
		n.end = end
	case *ELet:
		n.end = end
	case *ETuple:
		n.end = end
	case *EList:
		n.end = end
	case *ERecord:
		n.end = end
	case *ERecordUpdate:
		n.end = end
	case *EUnit:
		n.end = end
	case *ENegate:
		n.end = end
	}
}

// EndOf returns an expression's source-span end. Falls back to the
// start position (a zero-width span, rendered as a single caret) for
// nodes the parser didn't stamp.
func EndOf(e Expr) Pos {
	var end Pos
	switch n := e.(type) {
	case *EInt:
		end = n.end
	case *EDecimal:
		end = n.end
	case *EString:
		end = n.end
	case *EChar:
		end = n.end
	case *EVar:
		end = n.end
	case *EQualified:
		end = n.end
	case *ECtor:
		end = n.end
	case *EFieldAccessor:
		end = n.end
	case *EFieldAccess:
		end = n.end
	case *EApp:
		end = n.end
	case *EBinop:
		end = n.end
	case *ELambda:
		end = n.end
	case *EIf:
		end = n.end
	case *ECase:
		end = n.end
	case *ELet:
		end = n.end
	case *ETuple:
		end = n.end
	case *EList:
		end = n.end
	case *ERecord:
		end = n.end
	case *ERecordUpdate:
		end = n.end
	case *EUnit:
		end = n.end
	case *ENegate:
		end = n.end
	}
	if end == (Pos{}) {
		return e.Position()
	}
	return end
}
