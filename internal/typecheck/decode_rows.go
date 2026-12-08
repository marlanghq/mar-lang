package typecheck

import (
	"sort"

	"mar/internal/ast"
	"mar/internal/stdnames"
)

// A value read from outside the program holds exactly the fields its type
// names. That is Elm's rule, and it is what makes a decoded record safe to
// hand to code that writes every field it is given: `Repo.update users id
// edit` stores whatever `edit` holds, so a `role` the type never named,
// riding along in a member's JSON, would make them Admin.
//
// The runtimes decode against the shape the checker writes onto each
// occurrence of JSON.decode (elaborate), so the rule is decided here, per
// occurrence, from the type the occurrence has once the module is inferred.
// A variable can still be left in that type, in one of two ways:
//
//   - No definition around the occurrence is polymorphic in it. `case
//     JSON.decode raw of Ok edit -> Repo.update users id edit` leaves `edit`
//     a record that names no field, with a rest nobody chooses, because a
//     Repo write takes any record. Every choice of that rest type-checks,
//     the empty row included, and with the empty row no code reads a field
//     the type does not name. So a rest nobody chooses is closed where the
//     value is read (wireShapeAt). A bare variable nobody chooses is a value
//     no typed code looks inside: it can only be passed on, to `JSON.encode`
//     or `==`, and a Repo write cannot take it, because a Repo write needs a
//     record. The same holds when the variable also appears in the type of
//     some other definition the value flows through, an unannotated
//     `toMaybe` for example: inside its own module that definition has one
//     type, and the uses elsewhere that generalize it never see this value.
//
//   - A definition around the occurrence is polymorphic in it: a top-level
//     `parse : String -> Result String a` with the decode in its body, or a
//     `let` binding generalized over the decode's result. Every use of that
//     definition chooses the type, and one use may read fields another never
//     names. The occurrence cannot know them, so it is refused
//     (checkDecodeTargets), and the message names the definition and the
//     annotation to write.
//
// "Around" is what the dictionary pass for `number` (numdict.go) asks too: a
// variable only the enclosing definitions can let their uses choose.

// wireBuiltins are the builtins that read their type where they are written,
// keyed by their user-facing name, with what each one takes from that type.
// The checker writes the type onto the occurrence as a wire shape
// (elaborate), and the three runtimes read it from the one node kind that
// carries it, the qualified name. So these builtins are written qualified and
// in no other way: `decode` after `import JSON exposing (decode)`, the
// internal `jsonDecode`, or `Other.decode` would reach the same builtin with
// no shape, and a decoder with no shape keeps every key it reads.
var wireBuiltins = map[string]string{
	"JSON.decode":     "the type to decode into",
	"Service.call":    "the response type to check",
	"Auth.verifyCode": "the user type to check",
	"Auth.me":         "the user type to check",
}

// wireBuiltinOf maps the internal name of each builtin in wireBuiltins to
// its user-facing one.
var wireBuiltinOf = func() map[string]string {
	aliases := stdnames.QualifiedAliases()
	out := make(map[string]string, len(wireBuiltins))
	for name := range wireBuiltins {
		if internal, ok := aliases[name]; ok && internal != "" {
			out[internal] = name
		}
	}
	return out
}()

// noteWireRef looks at one reference as inference resolves it: spelled is
// the name as written, builtin the internal name of the builtin it resolved
// to ("" for anything else). A builtin in wireBuiltins is recorded for
// elaborate when it is written by its qualified name, and refused when it is
// written any other way.
func (s *Subst) noteWireRef(e ast.Expr, pos ast.Pos, spelled, builtin string) error {
	if builtin == "" {
		return nil
	}
	name, ok := wireBuiltinOf[builtin]
	if !ok {
		return nil
	}
	if spelled != name {
		what := "`" + spelled + "` is `" + name + "` under another name"
		if spelled == builtin {
			what = "`" + spelled + "` is the internal name of `" + name + "`"
		}
		return errorf(pos, "%s. Write `%s` here.\n"+
			"  `%s` learns %s from the place it is written, and only that name carries it there.",
			what, name, name, wireBuiltins[name])
	}
	if s.wireRefs != nil {
		s.wireRefs[e] = name
	}
	return nil
}

// polyOwner is a definition that is polymorphic in a type variable: its name,
// its type as the finished substitution has it, whether it carries an
// annotation, and whether it is a `let` binding, which cannot carry one.
type polyOwner struct {
	name      string
	typ       Type
	annotated bool
	let       bool
}

// binder is one definition around a point of the program, with the variables
// it is polymorphic in as the finished substitution has them.
type binder struct {
	owner polyOwner
	vars  map[int]bool
}

// wireSite is one occurrence of a builtin in wireBuiltins.
type wireSite struct {
	node    *ast.EQualified
	builtin string
	// typ is the occurrence's own type, the instantiated arrow, as the
	// finished substitution has it.
	typ Type
	// owners maps every variable a definition around the occurrence is
	// polymorphic in to the innermost such definition. A variable not in it
	// is one nobody chooses.
	owners map[int]polyOwner
}

// siteWalker finds the definitions around each recorded occurrence.
type siteWalker struct {
	s         *Subst
	exprTypes map[ast.Expr]Type
	sites     map[ast.Expr]*wireSite
}

// newSiteWalker starts with every occurrence inference recorded, none of them
// inside a definition yet: one the walk does not reach is checked and stamped
// as one nobody chooses.
func newSiteWalker(s *Subst, exprTypes map[ast.Expr]Type) *siteWalker {
	w := &siteWalker{s: s, exprTypes: exprTypes, sites: map[ast.Expr]*wireSite{}}
	for e, name := range s.wireRefs {
		q, ok := e.(*ast.EQualified)
		if !ok {
			continue
		}
		w.sites[e] = &wireSite{node: q, builtin: name, typ: exprTypes[e], owners: map[int]polyOwner{}}
	}
	return w
}

// resolvedVars is the set of variables ids stand for in the finished
// substitution.
func (w *siteWalker) resolvedVars(ids []int) map[int]bool {
	out := map[int]bool{}
	for _, id := range ids {
		for v := range w.s.FreeVars(TVar{ID: id}) {
			out[v] = true
		}
	}
	return out
}

// walk visits x with stack the definitions around it, outermost first.
func (w *siteWalker) walk(x ast.Expr, stack []binder) {
	if site, ok := w.sites[x]; ok {
		for i := len(stack) - 1; i >= 0; i-- {
			for v := range stack[i].vars {
				if _, inner := site.owners[v]; !inner {
					site.owners[v] = stack[i].owner
				}
			}
		}
		return
	}
	if let, ok := x.(*ast.ELet); ok {
		for i := range let.Bindings {
			b := &let.Bindings[i]
			ids, generalized := w.s.lets[b]
			if !generalized {
				w.walk(b.Body, stack)
				continue
			}
			owner := polyOwner{name: "_", typ: w.exprTypes[b.Body], let: true}
			if p, ok := b.Pattern.(*ast.PVar); ok {
				owner.name = p.Name
			}
			inner := append(stack[:len(stack):len(stack)], binder{owner: owner, vars: w.resolvedVars(ids)})
			w.walk(b.Body, inner)
		}
		w.walk(let.Body, stack)
		return
	}
	ast.EachChild(x, func(c ast.Expr) { w.walk(c, stack) })
}

// list returns the occurrences in source order, so that the first refusal
// is the same one on every run.
func (w *siteWalker) list() []*wireSite {
	out := make([]*wireSite, 0, len(w.sites))
	for _, site := range w.sites {
		out = append(out, site)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].node.Pos, out[j].node.Pos
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})
	return out
}

// moduleWireSites lists the occurrences of the builtins in wireBuiltins in a
// checked module, each with the definitions around it.
//
// A top-level definition is polymorphic in what its annotation quantifies,
// or, without one, in every variable left in its type: Pass 4 generalizes it
// against the base environment, which has none of its own. Inside its own
// module an unannotated definition has one type, so it is polymorphic only
// for the occurrences in its own body. A `let` binding is polymorphic in what
// inferLet generalized it over.
func moduleWireSites(mod *ast.Module, s *Subst, exprTypes map[ast.Expr]Type,
	annotationVars map[string][]int, placeholders map[string]int, valueTypes map[string]Type) []*wireSite {
	w := newSiteWalker(s, exprTypes)
	for _, d := range mod.Decls {
		v, ok := d.(*ast.ValueDecl)
		if !ok {
			continue
		}
		top := binder{owner: polyOwner{name: v.Name, typ: StripForall(valueTypes[v.Name])}}
		if ids, ok := annotationVars[v.Name]; ok {
			top.owner.annotated = true
			top.vars = w.resolvedVars(ids)
		} else if id, ok := placeholders[v.Name]; ok {
			top.vars = w.resolvedVars([]int{id})
		}
		w.walk(v.Body, []binder{top})
	}
	return w.list()
}

// exprWireSites is moduleWireSites for one expression checked on its own, as
// the REPL checks a line: only its `let` bindings can be polymorphic.
func exprWireSites(e ast.Expr, s *Subst, exprTypes map[ast.Expr]Type) []*wireSite {
	w := newSiteWalker(s, exprTypes)
	w.walk(e, nil)
	return w.list()
}

// quantifiedIn lists the variables of t that a definition is polymorphic in,
// in the order they first appear.
func quantifiedIn(t Type, quantified map[int]polyOwner) []int {
	var out []int
	seen := map[int]bool{}
	var walk func(Type)
	walk = func(t Type) {
		switch n := StripForall(t).(type) {
		case TVar:
			if _, ok := quantified[n.ID]; ok && !seen[n.ID] {
				seen[n.ID] = true
				out = append(out, n.ID)
			}
		case TCon:
			for _, a := range n.Args {
				walk(a)
			}
		case TArrow:
			walk(n.From)
			walk(n.To)
		case TRecord:
			fields, order, tail := flattenRecord(n)
			for _, name := range order {
				walk(fields[name])
			}
			if tail != nil {
				walk(tail)
			}
		case TTuple:
			for _, m := range n.Members {
				walk(m)
			}
		}
	}
	walk(t)
	return out
}

// namingEveryField is the type a definition's annotation would have with the
// given variables written out, the example a refusal shows: a record whose
// rest each use chose names only its own fields, and a bare variable, or a
// record that names no field at all, becomes a type the developer names.
func namingEveryField(t Type, vars []int) Type {
	want := make(map[int]bool, len(vars))
	for _, v := range vars {
		want[v] = true
	}
	yours := TCon{Name: "YourType"}
	var walk func(Type) Type
	walk = func(t Type) Type {
		switch n := t.(type) {
		case TVar:
			if want[n.ID] {
				return yours
			}
			return n
		case TCon:
			if len(n.Args) == 0 {
				return n
			}
			args := make([]Type, len(n.Args))
			for i, a := range n.Args {
				args[i] = walk(a)
			}
			return TCon{Name: n.Name, Args: args}
		case TArrow:
			return TArrow{From: walk(n.From), To: walk(n.To)}
		case TRecord:
			fields, order, tail := flattenRecord(n)
			v, isVar := tail.(TVar)
			chosen := isVar && want[v.ID]
			if chosen && len(order) == 0 {
				return yours
			}
			out := TRecord{Fields: make(map[string]Type, len(fields)), Order: order}
			for name, f := range fields {
				out.Fields[name] = walk(f)
			}
			if !chosen {
				out.Tail = tail
			}
			return out
		case TTuple:
			members := make([]Type, len(n.Members))
			for i, m := range n.Members {
				members[i] = walk(m)
			}
			return TTuple{Members: members}
		case TForall:
			return walk(n.Body)
		}
		return t
	}
	return walk(t)
}
