package typecheck

import (
	"fmt"
	"sort"
	"strings"

	"mar/internal/ast"
)

// CheckResult holds the outcome of type-checking a module.
type CheckResult struct {
	// ValueTypes maps top-level value name -> generalized scheme.
	ValueTypes map[string]Type
	// TypeDecls registered: alias name -> body, custom type name -> info.
	TypeAliases map[string]TypeAlias
	CustomTypes map[string]CustomType

	// ExprTypes maps every expression node the inferencer visited to
	// its post-substitution type. Populated when CheckModuleWith
	// enables Subst.EnableExprTracking: used by the shape lint
	// (shape_lint.go) to validate non-literal record values that the
	// polymorphic framework signatures don't constrain.
	ExprTypes map[ast.Expr]Type
}

// TypeAlias holds the registered form of a `type alias` declaration.
//
// `ParamIDs` is index-aligned with `Params`: `ParamIDs[i]` is the
// TVar ID that occurrences of `Params[i]` were rewritten to when
// `Body` was built. At alias-use time we substitute ParamIDs[i] →
// user's i-th type argument, which makes parametric aliases like
// `type alias Pair a b = (a, b)` resolve correctly. Without this,
// the resolver couldn't reconstruct the param-name → TVar-ID
// mapping after the fact and parametric alias inlining silently
// dropped substitutions.
type TypeAlias struct {
	Name     string
	Params   []string
	ParamIDs []int
	Body     Type
}

// CustomType holds the registered form of a `type X = A | B Int` declaration.
type CustomType struct {
	Name         string
	Params       []string
	Constructors map[string]CustomCtor
	CtorOrder    []string
	// Module is the qualified prefix under which a BUILTIN union's
	// constructors exist at runtime ("Canvas" → Canvas.Translate, "Keyboard"
	// → Keyboard.KeyW). It is the single source the ctor-registry generator
	// (internal/ctorgen) reads to emit the JS + Swift registrations, so a
	// builtin union is registered everywhere or nowhere, never half. Empty
	// means "not part of the generated registry": user-declared types, the
	// core types with native representations (Bool, Maybe, Result), and the
	// unions whose constructors are deliberately GLOBAL bare names (Order,
	// Method, Pointer, CanvasMode), which each runtime registers by hand.
	Module string
}

// CustomCtor describes one constructor: its arg types (in order) and the
// resulting type (TCon over Params).
type CustomCtor struct {
	Args   []Type
	Result Type
}

// bareBuiltinCtors maps each constructor Mar auto-exposes without a module
// prefix (Elm's default-import set) to the type it belongs to. A user type
// may not redefine one of these names: it would silently shadow the
// built-in in that module and resolve `Ok` / `True` / etc. to the wrong
// constructor. Elm rejects the same clash.
var bareBuiltinCtors = map[string]string{
	"Just": "Maybe", "Nothing": "Maybe",
	"Ok": "Result", "Err": "Result",
	"True": "Bool", "False": "Bool",
	"LT": "Order", "EQ": "Order", "GT": "Order",
	"GET": "Method", "POST": "Method", "PUT": "Method",
	"PATCH": "Method", "DELETE": "Method",
}

// reservedTypeNames are built-in type names a user `type` or `type alias`
// may not reuse: doing so shadows the built-in for the whole module and
// produces baffling unification errors (e.g. `Result` against `Result e a`).
// The scope is the language vocabulary, not the internal view-host phantom
// types (Section / Text / Input / ...), several of which are common domain
// words app authors legitimately model.
var reservedTypeNames = map[string]bool{
	"Int": true, "String": true, "Bool": true, "Char": true, "Decimal": true,
	"Time": true, "Date": true, "Duration": true, "Angle": true, "Order": true,
	"List": true, "Dict": true, "Set": true,
	"Maybe": true, "Result": true,
	"Task": true, "Cmd": true, "Sub": true, "View": true, "Service": true, "Entity": true,
	"Auth": true, "Page": true, "Method": true,
}

// ReservedTypeNames is the language's own type vocabulary: the names a module
// may not reuse. Exported so the editor's grammar can be held to it -- the
// plugin colours 44 names and 24 of them are these; the rest are the view
// host's phantom types, which app authors legitimately model and which are the
// plugin's own taste rather than the language's.
func ReservedTypeNames() []string {
	out := make([]string, 0, len(reservedTypeNames))
	for n := range reservedTypeNames {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// CheckModule runs the full type-check pass over a parsed module using the
// default (BaseEnv) value environment.
func CheckModule(mod *ast.Module) (*CheckResult, error) {
	return CheckModuleWith(mod, BaseEnv(), nil, nil)
}

// CheckModuleWith runs the full type-check pass over a parsed module using
// the given starting environment plus pre-known type aliases and custom
// types (typically imported from other modules).
//
// Order:
//  1. Pre-register type declarations (aliases + custom types) in a type env.
//  2. Register all custom-type constructors as values in the value env.
//  3. Pre-register annotations as monomorphic placeholders for recursion.
//  4. Infer each value declaration's body. Unify with annotation if present.
//  5. Generalize the result and register the final scheme.
//
// Returns a CheckResult plus the first error, if any.
func CheckModuleWith(
	mod *ast.Module,
	valueEnv *TypeEnv,
	importedAliases map[string]TypeAlias,
	importedCustoms map[string]CustomType,
) (*CheckResult, error) {
	res := &CheckResult{
		ValueTypes:  map[string]Type{},
		TypeAliases: map[string]TypeAlias{},
		CustomTypes: map[string]CustomType{},
	}

	// This module's own prefix. Types it declares are canonically
	// `Module.Name` (ADR 0027). The synthetic `__entry` module apphost
	// appends has no name; its types keep the bare form.
	modPrefix := strings.Join([]string(mod.Name), ".")

	// One frame for everything this module declares at its top level; see
	// TypeEnv.Scope. The caller's environment is not touched.
	valueEnv = valueEnv.Scope()

	tEnv := newTypeNameEnv()
	// Imported types arrive keyed CANONICALLY (`Shared.User`). Each is
	// registered under that key and ALSO bound to its bare tail, because
	// writing `User` after a plain `import Shared` is the established idiom
	//: 40 sites across the examples do it. Restricting the bare form to
	// `exposing` lists is a separate tightening this change does not make.
	for k, v := range importedAliases {
		tEnv.aliases[k] = v
		tEnv.bindBare(baseName(k), k)
	}
	for k, v := range importedCustoms {
		tEnv.customs[k] = v
		tEnv.bindBare(baseName(k), k)
		// Imported customs also need to be visible at the value-env
		// level for exhaustiveness checking to find them: under the
		// canonical key, which is what a TCon now carries.
		valueEnv.RegisterCustom(k, v)
	}

	// Process `import M exposing (foo, bar, ...)` clauses: for each
	// listed name, bind the bare form so the user can write `foo`
	// instead of `M.foo`. Items with `Open: true` (e.g. `Type(..)`)
	// also expose all constructors of the type.
	//
	// `exposing (..)` binds EVERYTHING the module exports: every
	// `M.name` already registered in the env (values, ctors, and for
	// builtin modules like UI the whole vocabulary) comes in bare.
	// Type names need no extra handling: imported aliases/customs
	// are already visible unqualified (see the loops above).
	for _, imp := range mod.Imports {
		if len(imp.Exposing.Items) == 0 && !imp.Exposing.All {
			continue
		}
		modName := strings.Join(imp.Module, ".")
		if imp.Exposing.All {
			for name := range valueEnv.ExportsOf(modName) {
				valueEnv.bindImported(name, modName+"."+name)
			}
		}
		for _, item := range imp.Exposing.Items {
			qual := modName + "." + item.Name
			valueEnv.bindImported(item.Name, qual)
			// Type names: naming a type in an `exposing` list binds its bare
			// form. The loops above already bound every imported type's bare
			// tail, so this is only about being explicit: the lookup is by
			// the canonical key either way.
			if alias, ok := importedAliases[qual]; ok {
				tEnv.aliases[qual] = alias
				tEnv.bindBare(item.Name, qual)
			}
			if ct, ok := importedCustoms[qual]; ok {
				tEnv.customs[qual] = ct
				tEnv.bindBare(item.Name, qual)
				if item.Open {
					// Expose constructors as bare values too.
					for _, ctorName := range ct.CtorOrder {
						if t, ok := valueEnv.Lookup(modName + "." + ctorName); ok {
							valueEnv.bindHere(ctorName, t)
						}
					}
				}
			}
		}
	}

	// `import A as B`: every `B.name` becomes the module that has the name,
	// before anything below reads a qualifier. See import_alias.go.
	if err := resolveImportAliases(mod, valueEnv, tEnv); err != nil {
		return nil, err
	}

	// Two declarations of one name is a whole-module question, so it is
	// asked here: before Pass 1 overwrites the first declaration with the
	// second, and long before orderValueDecls indexes a deduplicated list
	// by slot and panics. See duplicates.go.
	if err := checkDuplicateDecls(mod); err != nil {
		return nil, err
	}
	// A store is a top-level definition of its own (ADR 0026). See
	// shared_defs.go.
	if err := checkSharedDefs(mod); err != nil {
		return nil, err
	}

	// Claim every name this module declares BEFORE any body is converted.
	// Dependency order handles the common case, but mutually recursive types
	// have no order that works: whichever is built first references the other
	// before it exists. Without this the forward reference fell through to an
	// opaque bare TCon while the declaration produced the canonical one, and
	// the two halves of the same type refused to unify.
	for _, d := range mod.Decls {
		switch n := d.(type) {
		case *ast.TypeAliasDecl:
			tEnv.declareBare(n.Name, canonicalIn(modPrefix, n.Name))
		case *ast.CustomTypeDecl:
			tEnv.declareBare(n.Name, canonicalIn(modPrefix, n.Name))
		}
	}

	// --- Pass 1: type declarations ---
	// Dependency order, not source order: an alias has to be registered
	// before a body that names it, or it silently becomes an opaque TCon.
	// See typeDeclsInDependencyOrder.
	for _, d := range typeDeclsInDependencyOrder(mod) {
		switch n := d.(type) {
		case *ast.TypeAliasDecl:
			if reservedTypeNames[n.Name] {
				return nil, errorf(n.Pos, "the name `%s` is reserved for a built-in type; rename your type alias (for example, `My%s`)", n.Name, n.Name)
			}
			// Build the param → TVar-ID scope first so we can both
			// thread it into the body conversion AND record the
			// per-position IDs on the alias for later substitution.
			// `convertTypeExpr` would have built this internally and
			// thrown the mapping away: by doing it here we keep
			// both halves.
			paramIDs := make([]int, len(n.Params))
			scope := map[string]int{}
			for i, p := range n.Params {
				v := FreshVar()
				paramIDs[i] = v.ID
				scope[p] = v.ID
			}
			var body Type
			var err error
			if len(n.Params) == 0 {
				body, err = convertTypeExprWithIDs(n.Body, tEnv, nil)
			} else {
				body, err = convertTypeExprWithIDs(n.Body, tEnv, scope)
			}
			if err != nil {
				return nil, errorf(n.Pos, "in type alias %s: %v", n.Name, err)
			}
			alias := TypeAlias{Name: n.Name, Params: n.Params, ParamIDs: paramIDs, Body: body}
			res.TypeAliases[n.Name] = alias
			aliasKey := canonicalIn(modPrefix, n.Name)
			tEnv.aliases[aliasKey] = alias
			tEnv.declareBare(n.Name, aliasKey)

			// A record type alias doubles as a positional constructor, the
			// same as Elm: `type alias Point = { x : Int, y : Int }` also
			// introduces `Point : Int -> Int -> Point`, building the record
			// from its fields in declaration order. Registering it as a
			// named value (rather than desugaring to an anonymous lambda
			// before inference) is what keeps the good diagnostics: a
			// misapplied `Point` reports "the Nth argument to `Point`",
			// pointing at the offending argument, instead of a generic
			// "cannot unify" anchored at the whole binding. Each use the
			// checker resolves to it is rewritten into the record-building
			// lambda once the module is checked (desugarRecordCtors).
			//
			// Only an alias whose body is a record type written out is a
			// constructor, as in Elm: `type alias Spot = Point` names the
			// same record type and builds nothing, so `Spot` stays a type.
			if rec, ok := body.(TRecord); ok && rec.Tail == nil && declaresRecordCtor(n) {
				fieldTypes := make([]Type, len(rec.Order))
				for i, fname := range rec.Order {
					fieldTypes[i] = rec.Fields[fname]
				}
				ctorType := buildCtorType(fieldTypes, body)
				if len(paramIDs) > 0 {
					ctorType = TForall{Vars: paramIDs, Body: ctorType}
				}
				valueEnv.bindHere(n.Name, ctorType)
				res.ValueTypes[n.Name] = ctorType
			}

		case *ast.CustomTypeDecl:
			if reservedTypeNames[n.Name] {
				return nil, errorf(n.Pos, "the name `%s` is reserved for a built-in type; rename your type (for example, `My%s`)", n.Name, n.Name)
			}
			ct := CustomType{
				Name:         n.Name,
				Params:       n.Params,
				Constructors: map[string]CustomCtor{},
			}
			// The result type all constructors share: TCon{Name, [TVar(p1), TVar(p2), ...]}
			paramVars := make([]Type, len(n.Params))
			paramVarIDs := make(map[string]int, len(n.Params))
			for i, p := range n.Params {
				v := FreshVar()
				paramVars[i] = v
				paramVarIDs[p] = v.ID
			}
			// The canonical name IS the identity (ADR 0027). Two modules that
			// both declare `Color` used to produce one TCon{"Color"}, which
			// unified with itself across the boundary and let a `case` the
			// checker had proven total fall through at runtime.
			ctKey := canonicalIn(modPrefix, n.Name)
			resultType := TCon{Name: ctKey, Args: paramVars}

			// Register the type itself in the env so its own ctors can reference it.
			tEnv.customs[ctKey] = ct
			tEnv.declareBare(n.Name, ctKey)
			tEnv.paramScopes = append(tEnv.paramScopes, paramVarIDs)

			for _, c := range n.Constructors {
				if owner, ok := bareBuiltinCtors[c.Name]; ok {
					return nil, errorf(c.Pos, "the name `%s` is reserved for a built-in constructor (from %s); rename it", c.Name, owner)
				}
				ctorArgs := make([]Type, len(c.Args))
				for i, argExpr := range c.Args {
					at, err := convertTypeExprWithIDs(argExpr, tEnv, paramVarIDs)
					if err != nil {
						return nil, errorf(c.Pos, "in constructor %s: %v", c.Name, err)
					}
					ctorArgs[i] = at
				}
				ct.Constructors[c.Name] = CustomCtor{Args: ctorArgs, Result: resultType}
				ct.CtorOrder = append(ct.CtorOrder, c.Name)

				// Register constructor in value env.
				// Type: forall <params>. arg1 -> arg2 -> ... -> Result
				ctorType := buildCtorType(ctorArgs, resultType)
				if len(n.Params) > 0 {
					ids := make([]int, 0, len(paramVarIDs))
					for _, id := range paramVarIDs {
						ids = append(ids, id)
					}
					ctorType = TForall{Vars: ids, Body: ctorType}
				}
				valueEnv.bindHere(c.Name, ctorType)
				// Also expose the ctor in res.ValueTypes so the
				// project loader can register a qualified
				// `Module.Ctor` form for downstream imports
				// (`import M exposing (T(..))` and module-qualified
				// references both rely on this).
				res.ValueTypes[c.Name] = ctorType
			}

			tEnv.paramScopes = tEnv.paramScopes[:len(tEnv.paramScopes)-1]
			tEnv.customs[ctKey] = ct
			res.CustomTypes[n.Name] = ct
			// Make the custom-type registration visible at the value-env
			// level too: exhaustiveness checking in inferCase reads it by
			// the TCon's name, which is now the canonical one.
			valueEnv.RegisterCustom(ctKey, ct)
		}
	}

	// --- Pass 2: annotations as polymorphic schemes ---
	// In annotations, every named type var should refer to the SAME fresh
	// var across the whole type (so `Box a -> a` ties the two `a`s together)
	// AND those vars are universally quantified (an annotation `id : a -> a`
	// declares a polymorphic value). We collect names, assign one ID each,
	// convert the body, and wrap in TForall.
	annotations := map[string]Type{}
	annotationBodies := map[string]Type{}
	annotationVars := map[string][]int{}
	// The name the SOURCE gave each variable, by id: a diagnostic about an
	// annotation should quote the annotation, and the checker's own numbering
	// means nothing to the person who wrote `a`.
	annotationVarNames := map[int]string{}
	for _, d := range mod.Decls {
		if a, ok := d.(*ast.AnnotationDecl); ok {
			scope := buildAnnotationScope(a.Type)
			t, err := convertTypeExprWithIDs(a.Type, tEnv, scope)
			if err != nil {
				return nil, errorf(a.Pos, "in annotation %s: %v", a.Name, err)
			}
			t = stampConstrainedVarNames(t, scope)
			ids := make([]int, 0, len(scope))
			for varName, id := range scope {
				ids = append(ids, id)
				annotationVarNames[id] = varName
			}
			sort.Ints(ids)
			annotationBodies[a.Name] = t
			annotationVars[a.Name] = ids
			if len(ids) > 0 {
				annotations[a.Name] = TForall{Vars: ids, Body: t}
			} else {
				annotations[a.Name] = t
			}
		}
	}
	// Pre-bind every value name (even those without annotation) to a fresh var
	// so that recursive references resolve.
	//
	// For annotated values, bind the SCHEME (TForall) so recursive references
	// instantiate it (giving polymorphism). For unannotated values, bind a
	// fresh var that will be unified during inference.
	placeholders := map[string]int{}
	for _, d := range mod.Decls {
		if v, ok := d.(*ast.ValueDecl); ok {
			if t, has := annotations[v.Name]; has {
				valueEnv.bindHere(v.Name, t)
			} else {
				fv := FreshVar()
				placeholders[v.Name] = fv.ID
				valueEnv.bindHere(v.Name, fv)
			}
		}
	}

	// --- Pass 3: infer each value decl ---
	s := NewSubst()
	s.linted = lintedEntityDefines(mod)
	// Enable per-expression type recording so the shape lint
	// (boundary-shape checks downstream of typecheck) can look up
	// the inferred type of non-literal record values like
	// `body = input.body`. The map is extracted into the
	// CheckResult below.
	s.EnableExprTracking()
	// An entity's definition before its uses, so its row is settled before a
	// read of it is inferred (entity_row.go).
	for _, d := range entityDefinitionsFirst(mod, annotationBodies) {
		v, ok := d.(*ast.ValueDecl)
		if !ok {
			continue
		}
		// If params, build a lambda equivalent.
		body := v.Body
		if len(v.Params) > 0 {
			body = &ast.ELambda{Pos: v.Pos, Params: v.Params, Body: body}
		}
		// Bidirectional coercion for typed paths: when the annotation
		// is `Path r` and the body is a bare String literal, parse the
		// literal at compile time, derive the params row from the
		// `{name:Type}` segments, and unify against the annotation's
		// row. The runtime keeps the value as a String (no AST rewrite
		// needed): page builders + linkTo / Nav.pushTo re-parse it
		// when they need the segments.
		//
		// Only applies when an annotation is present. Without one we
		// can't know the expected type, so a bare String literal stays
		// String, the user must declare `notesDetail : Path { id : Int }`.
		if annotBody, has := annotationBodies[v.Name]; has {
			if str, ok := body.(*ast.EString); ok {
				if pathRow, isPath := pathRowOfAnnot(s.Apply(annotBody)); isPath {
					row, err := elaboratePathLiteral(str.Value, tEnv)
					if err != nil {
						return nil, errorf(str.Pos, "%s: %v", v.Name, err)
					}
					if err := Unify(pathRow, row, s); err != nil {
						return nil, errorf(str.Pos, "%s: path %q does not match annotation: %v", v.Name, str.Value, err)
					}
					continue
				}
			}
		}
		tInferred, err := Infer(body, valueEnv, s)
		if err != nil {
			return nil, err
		}
		// If annotation, unify with the annotation BODY (instantiated).
		// We use the body, not the TForall, because TForall isn't directly
		// unifiable. The body's vars are the named ones, fresh per-decl.
		if annot, has := annotationBodies[v.Name]; has {
			if err := Unify(tInferred, annot, s); err != nil {
				return nil, errorf(v.Pos, "%s: %v", v.Name, err)
			}
			// THE ANNOTATION'S TYPE VARIABLES HAVE TO SURVIVE THE BODY.
			//
			// Unify is happy to solve `a := Int` when the annotation says `a`
			// and the body only works on Int -- and the scheme stored for
			// callers in pass 4 still QUANTIFIES over `a`, so Instantiate hands
			// every call site a fresh variable and the Int is forgotten. That
			// made `bogus : a -> Int` over a body of `x + 1` check clean, and
			// `bogus "not a number"` check clean after it, and then die at run
			// time inside the addition. A signature is a promise the compiler
			// is supposed to hold the body to; this is where it was not.
			if err := annotationStaysGeneral(v.Name, annotationVars[v.Name], annotationVarNames, s); err != nil {
				return nil, errorf(v.Pos, "%v", err)
			}
			// Service.declare's path literal carries typed `{name:Type}`
			// params that must name fields of the request type. Validate
			// them here, where the annotation has fixed req/resp.
			if err := validateServicePath(v, s.Apply(annot), tEnv, s); err != nil {
				return nil, err
			}
		} else {
			// No annotation: unify with the placeholder so recursive references resolve.
			if existing, ok := valueEnv.Lookup(v.Name); ok {
				if err := Unify(existing, tInferred, s); err != nil {
					return nil, errorf(v.Pos, "%s: %v", v.Name, err)
				}
			}
		}
		// Each entity this declaration defines gets the row its columns
		// describe, before the declarations that read it (entity_row.go).
		if err := s.solveEntityRows(0); err != nil {
			return nil, err
		}
	}
	// An entity whose columns are still unknown has no row to give.
	if err := s.pendingEntityRows(); err != nil {
		return nil, err
	}

	// The check above sees each annotation right after its own body, while a
	// value with no annotation is a placeholder variable until its own turn
	// comes: in `f : a -> String` / `f x = g x`, an unannotated
	// `g y = String.fromInt y` declared below fixes `a` to Int after that
	// check has passed, and callers would be handed `forall a`. This one runs
	// once every body has been inferred, so the answer does not depend on
	// which of the two is written first (ADR 0015).
	for _, d := range mod.Decls {
		v, ok := d.(*ast.ValueDecl)
		if !ok {
			continue
		}
		if _, has := annotationBodies[v.Name]; !has {
			continue
		}
		if err := annotationStaysGeneral(v.Name, annotationVars[v.Name], annotationVarNames, s); err != nil {
			return nil, errorf(v.Pos, "%v", err)
		}
	}

	// --- Pass 4: generalize and store ---
	for _, d := range mod.Decls {
		v, ok := d.(*ast.ValueDecl)
		if !ok {
			continue
		}
		if _, has := annotations[v.Name]; has {
			// The annotation's scheme, over its variables as the finished
			// substitution has them. A declaration checked later can have
			// unified an annotation's variable with one of its own
			// (`f : a -> a` / `f x = g x`, with `g` below), and the applied
			// body then names that one: quantify what the body says, or the
			// scheme quantifies a variable that does not occur in it and
			// leaves the real one free for every importer to share.
			body := s.Apply(annotationBodies[v.Name])
			ids := make([]int, 0, len(annotationVars[v.Name]))
			for _, id := range annotationVars[v.Name] {
				if rv, ok := s.Apply(TVar{ID: id}).(TVar); ok {
					ids = append(ids, rv.ID)
				}
			}
			if len(ids) > 0 {
				res.ValueTypes[v.Name] = TForall{Vars: ids, Body: body}
			} else {
				res.ValueTypes[v.Name] = body
			}
		} else {
			t, _ := valueEnv.Lookup(v.Name)
			t = s.Apply(t)
			t = Generalize(BaseEnv(), t, s)
			res.ValueTypes[v.Name] = t
		}
	}

	// A `Service` whose request or response type is still open is not a
	// contract: the two sides of the wire would instantiate it separately.
	// Asked here because it reads the FINAL type of each value, which Pass 4
	// has just settled. See servicecontract.go.
	if err := checkServiceContracts(mod, res.ValueTypes, CtorsFromEnv(valueEnv)); err != nil {
		return nil, err
	}

	// Reject illegal dependency cycles (non-function values that
	// reference themselves directly or transitively). The runtime would
	// otherwise eagerly evaluate them and hit a placeholder, producing
	// a confusing error like "+: unsupported types".
	if err := checkValueCycles(mod); err != nil {
		return nil, err
	}

	// With cycles ruled out, put the value declarations in an order the
	// runtimes can evaluate straight through. Source order stops being
	// load-bearing: a value may read a value declared below it.
	orderValueDecls(mod)

	// Snapshot the post-substitution expression types so consumers
	// (shape lint, future LSP hover) get concrete shapes instead of
	// raw type variables. The substitution `s` would otherwise be
	// dropped when this function returns.
	res.ExprTypes = s.ExtractExprTypes()

	// Elaboration: an integer literal whose `number` variable resolved to
	// Decimal becomes a Decimal at runtime. This is where the compiler
	// stops keeping what it learned to itself: types are erased at the
	// runtime boundary, so a decision the checker made has to be written
	// back into the tree to survive. Doing it on the node means the
	// serializer carries it to the JS and Swift runtimes for free.
	// A decode whose result type the guard cannot check is the same hole the
	// contract check refuses, at a different port: `JSON.decode` typed to a
	// `Shape` reduces to "check nothing", so ANY document decodes and the
	// program holds something the renderer will try to draw. Measured before
	// this existed: `{"anything":1}` decoded to `Ok` at a `Result String Shape`.
	//
	// Asked here rather than in the shape lint because this is where the
	// decode's own result type is already in hand, one line below.
	//
	// The same pass refuses a decode whose type a definition around it is
	// polymorphic in, and the shapes stamped below close every record rest
	// nobody chooses: a value read from outside holds exactly the fields its
	// type names (decode_rows.go).
	sites := moduleWireSites(mod, s, res.ExprTypes, annotationVars, placeholders, res.ValueTypes)
	if err := checkDecodeTargets(sites, CtorsFromEnv(valueEnv)); err != nil {
		return nil, err
	}

	elaborate(res.ExprTypes, CtorsFromEnv(valueEnv), sites)
	elaborateModuleDicts(mod, s, res.ExprTypes, annotationVars, placeholders, res.ValueTypes)

	// A record alias's constructor is the lambda that builds the record, and
	// a `<-` binding is Task.andThen: the runtimes are handed exactly those.
	// Last, because the passes above read the tree as written.
	for _, d := range mod.Decls {
		if v, ok := d.(*ast.ValueDecl); ok {
			v.Body = desugarTaskBinds(desugarRecordCtors(v.Body, res.ExprTypes))
		}
	}

	// Everything the runtimes cannot re-derive is now written into the
	// tree. Mark it, so the evaluating and serializing sides can refuse a
	// module that never came through here.
	mod.MarkElaborated()

	return res, nil
}

// elaborate writes the checker's per-node decisions back onto the tree: an
// integer literal whose context typed it as Decimal, and the shape a wire
// boundary (JSON.decode, Service.call, Auth) expects at this occurrence.
// sites are those occurrences, each with the variables the definitions around
// it are polymorphic in (moduleWireSites): a record rest outside them is
// closed in the shape.
//
// A literal whose type is still a variable is left to the dictionary pass
// (numdict.go): it sits in a definition that is polymorphic over `number`, and
// which member it is depends on each use of that definition. So is a
// reference to List.sum or List.product, whose empty-list answer depends on
// the member the same way.
//
// Every caller of Infer has to elaborate before Eval sees the tree, or the
// type-checker and the runtime disagree: a disagreement that shows up as
// `+: expected Int` on `1 + 1.50`. The module checker calls this and the
// dictionary pass itself; a lone expression, as the REPL checks one, goes
// through ElaborateExpr, which does both.
func elaborate(exprTypes map[ast.Expr]Type, tags CtorLookup, sites []*wireSite) {
	for e, t := range exprTypes {
		if n, ok := e.(*ast.EInt); ok && isDecimalType(t) {
			n.AsDecimal = true
		}
	}
	for _, site := range sites {
		n := site.node
		switch site.builtin {
		case "JSON.decode":
			n.Wire = decodeShapeFor(site.typ, tags, site.owners)
		case "Service.call":
			n.Wire = responseShapeFor(site.typ, tags, site.owners)
		case "Auth.verifyCode":
			n.Wire = authUserShapeFor(site.typ, tags, site.owners, 1)
		case "Auth.me":
			n.Wire = authUserShapeFor(site.typ, tags, site.owners, 0)
		}
	}
}

// responseShapeFor reads the declared RESPONSE type off this occurrence of
// Service.call.
//
// A request body is checked before a handler sees it; a response was not
// checked at all, in either client, because the declared type never reached
// them — a built program carries no type information of any kind, and the
// Service value on the client side holds a verb and a path and nothing else.
// So both clients decoded whatever arrived and handed it to code that had
// been checked against something else. Measured in the browser: a constructor
// the type does not declare threw inside the live page's update and was then
// swallowed by the stale-message guard, leaving a frozen screen with no
// banner and no console line.
//
// The occurrence type is the instantiated arrow, and its first argument is
// `Service req resp`, so the response type is sitting right there.
func responseShapeFor(t Type, tags CtorLookup, quantified map[int]polyOwner) *ast.WireShape {
	arrow, ok := t.(TArrow)
	if !ok {
		return nil
	}
	svc, ok := StripForall(arrow.From).(TCon)
	if !ok || svc.Name != "Service" || len(svc.Args) != 2 {
		return nil
	}
	s := wireShapeAt(svc.Args[1], tags, quantified)
	if s.Kind == ast.WireAny {
		return nil
	}
	return &s
}

// authUserShapeFor reads the app's USER type off an occurrence of an auth
// call, so the record the sign-in endpoint answers with meets the same guard
// every other response does.
//
// It was the one wire port with no shape at all. `Auth.verifyCode` hands
// whatever the server sent straight into `Auth.SignedIn`, and the program then
// reads `user.email` off a value nothing had checked: on the browser a
// `{"nope":1}` became a record without the field and the failure surfaced as
// "Can't reach the server", which is a lie about a server that answered; on
// the phone a body that was not JSON became `()` and `SignedIn ()` reached
// user code typed as a user.
//
// skip is how many arguments come before the callback: verifyCode takes the
// request first, Auth.me takes only the callback.
func authUserShapeFor(t Type, tags CtorLookup, quantified map[int]polyOwner, skip int) *ast.WireShape {
	for i := 0; i < skip; i++ {
		arrow, ok := t.(TArrow)
		if !ok {
			return nil
		}
		t = arrow.To
	}
	arrow, ok := t.(TArrow)
	if !ok {
		return nil
	}
	callback, ok := StripForall(arrow.From).(TArrow)
	if !ok {
		return nil
	}
	res, ok := StripForall(callback.From).(TCon)
	if !ok || res.Name != "Result" || len(res.Args) != 2 {
		return nil
	}
	// Result _ (Auth.VerifyOutcome user) for verifyCode, Result _ (Maybe user)
	// for Auth.me: one argument either way, and it is the user.
	carrier, ok := StripForall(res.Args[1]).(TCon)
	if !ok || len(carrier.Args) != 1 {
		return nil
	}
	if carrier.Name != "Auth.VerifyOutcome" && carrier.Name != "Maybe" {
		return nil
	}
	s := wireShapeAt(carrier.Args[0], tags, quantified)
	if s.Kind == ast.WireAny {
		return nil
	}
	return &s
}

// decodeShapeFor reads the result type off this occurrence of JSON.decode.
//
// The reference's own type is the instantiated arrow, `String -> Result String
// a`, and `a` is whatever the call site pinned it to. A record type whose rest
// nobody chose reduces to a closed record, so the value keeps exactly the
// fields the type names. When nothing pinned `a` at all (a result nobody
// looked at, or one only handed to `JSON.encode`) the shape reduces to
// WireAny and there is nothing worth carrying, so the node stays bare and the
// runtimes decode without a type: no typed code reads inside that value.
func decodeShapeFor(t Type, tags CtorLookup, quantified map[int]polyOwner) *ast.WireShape {
	arrow, ok := t.(TArrow)
	if !ok {
		return nil
	}
	res, ok := arrow.To.(TCon)
	if !ok || res.Name != "Result" || len(res.Args) != 2 {
		return nil
	}
	s := wireShapeAt(res.Args[1], tags, quantified)
	if s.Kind == ast.WireAny {
		return nil
	}
	return &s
}

func isDecimalType(t Type) bool {
	con, ok := t.(TCon)
	return ok && con.Name == TDecimal.Name && len(con.Args) == 0
}

// --- Type name environment for resolving type expressions ---

// A type is identified by `Module.Name`, and the bare name is an explicit
// alias for it: the same shape the VALUE namespace has always had (ADR 0027).
//
// `aliases` and `customs` are keyed CANONICALLY: `Frontend.Global.Model`, not
// `Model`. Builtins have no user module and keep their bare key (`Device`), or
// their own dotted one when they already carry a qualifier (`Service.Error`).
//
// `bare` is the only way an unqualified name resolves, and it is built per
// module from that module's own declarations plus its `exposing` imports:
// never from a shared pool. When two candidates claim one bare name the entry
// keeps BOTH: having an ambiguity in scope is fine, referencing it is not, and
// the error at the use site can name them. That distinction is what makes this
// change non-breaking: see the ADR for the measurement.
type typeNameEnv struct {
	aliases map[string]TypeAlias
	customs map[string]CustomType
	bare    map[string][]string // bare name -> canonical keys claiming it
	// paramScopes: stack of currently-in-scope type parameter names -> var IDs
	paramScopes []map[string]int
}

func newTypeNameEnv() *typeNameEnv {
	e := &typeNameEnv{
		aliases: builtinTypeAliases(),
		customs: map[string]CustomType{},
		bare:    map[string][]string{},
	}
	for name := range e.aliases {
		e.bindBare(name, name)
	}
	return e
}

// bindBare records that `bare` may resolve to `canonical`. Re-binding the same
// canonical is a no-op, so importing a module twice (or naming a type in an
// `exposing` list that is also visible whole) never manufactures ambiguity.
func (e *typeNameEnv) bindBare(bare, canonical string) {
	for _, c := range e.bare[bare] {
		if c == canonical {
			return
		}
	}
	e.bare[bare] = append(e.bare[bare], canonical)
}

// declareBare binds a name the module declares ITSELF, which shadows every
// import of that name rather than competing with it.
//
// Ordinary lexical scoping, and here it is load-bearing: the framework's own
// idiom gives each page a `Model` and a `Msg`, and a page that reads shared
// state imports a module that has them too. Treating those as rival candidates
// would make `Msg` ambiguous inside the page that declared it, which is absurd
// : the nearest binding is obviously the one meant. Elm rejects the clash
// instead, but Elm pages do not import each other's modules the way
// Page.withShared makes normal (ADR 0026).
func (e *typeNameEnv) declareBare(bare, canonical string) {
	e.bare[bare] = []string{canonical}
}

// known reports whether a canonical key names a type this module can see.
func (e *typeNameEnv) known(canonical string) bool {
	if _, ok := e.aliases[canonical]; ok {
		return true
	}
	_, ok := e.customs[canonical]
	return ok
}

// resolveTypeName maps a written type name to its canonical key.
//
// Qualified (`A.T`): resolves to `A.T` or fails. It never falls back to the
// bare name, which is the whole defect this closes: the qualifier used to be
// discarded, so `A.T` could land on B's `T`, and a typo'd `A.Tpyo` became an
// opaque type instead of an error.
//
// Unqualified: only what this module declared or imported by name. `found` is
// false for anything else, and the caller falls through to the primitives and
// the opaque-TCon case that builtin nominal types (View, Page, Sub) rely on.
func (e *typeNameEnv) resolveTypeName(module []string, name string) (canonical string, found bool, err error) {
	if len(module) > 0 {
		full := strings.Join(module, ".") + "." + name
		if qualifiedBuiltinTypes[full] {
			return full, true, nil
		}
		if e.known(full) {
			return full, true, nil
		}
		return "", false, fmt.Errorf("`%s` has no type `%s`%s",
			strings.Join(module, "."), name, e.didYouMean(strings.Join(module, "."), name))
	}
	cands := e.bare[name]
	switch len(cands) {
	case 0:
		return "", false, nil
	case 1:
		// Returned even when the body is not registered yet: mutually
		// recursive types reference each other before both are built, and
		// the forward reference has to land on the SAME identity or the
		// two halves never unify.
		return cands[0], true, nil
	default:
		sorted := append([]string(nil), cands...)
		sort.Strings(sorted)
		return "", false, fmt.Errorf("`%s` is ambiguous here: it could be %s.\n"+
			"  Qualify it (write the module name), or import only one of them",
			name, humanList(sorted))
	}
}

// didYouMean lists what the module DOES offer, when it offers anything. The
// old behaviour turned a wrong qualified name into an opaque type, so the
// complaint surfaced wherever that type was first used instead of here.
func (e *typeNameEnv) didYouMean(module, _ string) string {
	prefix := module + "."
	var have []string
	for k := range e.aliases {
		if strings.HasPrefix(k, prefix) {
			have = append(have, strings.TrimPrefix(k, prefix))
		}
	}
	for k := range e.customs {
		if strings.HasPrefix(k, prefix) {
			have = append(have, strings.TrimPrefix(k, prefix))
		}
	}
	if len(have) == 0 {
		return ""
	}
	sort.Strings(have)
	return ". It has " + humanList(have)
}

// baseName is the tail of a canonical key: `Shared.User` -> `User`. Builtin
// names without a dot are their own tail.
func baseName(canonical string) string {
	if i := strings.LastIndex(canonical, "."); i >= 0 {
		return canonical[i+1:]
	}
	return canonical
}

// canonicalIn prefixes a locally-declared type name with its module. The
// synthetic `__entry` module has no name, so its types stay bare.
func canonicalIn(modPrefix, name string) string {
	if modPrefix == "" {
		return name
	}
	return modPrefix + "." + name
}

func humanList(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return "`" + xs[0] + "`"
	case 2:
		return "`" + xs[0] + "` or `" + xs[1] + "`"
	default:
		quoted := make([]string, len(xs))
		for i, x := range xs {
			quoted[i] = "`" + x + "`"
		}
		return strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
	}
}

// builtinTypeAliases seeds the framework-provided type aliases every module
// starts with. Currently just `Device` (docs/proposals/device.md) → the closed
// record `Device.watch` delivers, so an app can annotate `dev : Device` in its
// model without re-declaring the seven fields. Seeded as a type name only (not
// a positional constructor: apps receive the record from the runtime, they
// never build one). A user's own `type alias Device`, should they write one,
// simply overwrites this entry: harmless shadowing, no duplicate error.
func builtinTypeAliases() map[string]TypeAlias {
	return map[string]TypeAlias{
		"Device": {Name: "Device", Params: nil, ParamIDs: nil, Body: TDeviceRecord()},
	}
}

// lookupParam searches the param scope stack for a type variable matching name.
func (e *typeNameEnv) lookupParam(name string) (int, bool) {
	for i := len(e.paramScopes) - 1; i >= 0; i-- {
		if id, ok := e.paramScopes[i][name]; ok {
			return id, true
		}
	}
	return 0, false
}

// convertTypeExprWithIDs converts an AST type expression to a Type,
// using tEnv for looking up named types and an optional paramIDs map
// as a scope of named TVars (each TypeVar named `p` in the AST
// resolves to TVar{ID: paramIDs[p]}). Callers that need to track
// which TVar ID corresponds to which param name allocate the map
// themselves (alias declarations, custom-type declarations); callers
// without named params pass nil.
// qualifiedBuiltinTypes are stdlib types whose canonical name carries a
// dot. The parser splits a qualified upper name into Module + base name, so
// these would otherwise lose their qualifier and collide on the bare tail.
var qualifiedBuiltinTypes = map[string]bool{
	"Service.Error":       true,
	"Decimal.Rounding":    true,
	"Decimal.Division":    true,
	"Auth.RequestOutcome": true,
	"Auth.VerifyOutcome":  true,
	"Random.Generator":    true,
	"Random.Seed":         true,
	"Keyboard.Key":        true,
	"Gamepad.Button":      true,
	"Sound.Wave":          true,
	"App.Shared":          true,
}

func convertTypeExprWithIDs(te ast.TypeExpr, tEnv *typeNameEnv, paramIDs map[string]int) (Type, error) {
	if paramIDs != nil {
		tEnv.paramScopes = append(tEnv.paramScopes, paramIDs)
		defer func() { tEnv.paramScopes = tEnv.paramScopes[:len(tEnv.paramScopes)-1] }()
	}

	switch t := te.(type) {
	case *ast.TypeVar:
		if id, ok := tEnv.lookupParam(t.Name); ok {
			return TVar{ID: id}, nil
		}
		// Reached only from type DECLARATIONS (aliases and custom
		// types): annotations pre-collect every variable name into
		// the scope first (buildAnnotationScope), so an unbound name
		// here means the declaration uses a variable it never
		// declared. The silent FreshVar this used to produce hid
		// typos and the variable-vs-concrete-type confusion; Elm
		// rejects it ("unbound type variable") and so do we.
		return nil, fmt.Errorf("unbound type variable `%s`: declare it as a parameter of the type (e.g. `type T %s = ...`) or use a concrete type", t.Name, t.Name)

	case *ast.TypeCon:
		args := make([]Type, len(t.Args))
		for i, a := range t.Args {
			at, err := convertTypeExprWithIDs(a, tEnv, nil)
			if err != nil {
				return nil, err
			}
			args[i] = at
		}
		// A type is identified by its module (ADR 0027). resolveTypeName
		// turns what was written into the canonical key, or says why it
		// cannot: a qualified name the module does not export, or a bare
		// name two modules both claim.
		canonical, found, err := tEnv.resolveTypeName([]string(t.Module), t.Name)
		if err != nil {
			return nil, err
		}
		if found {
			// Stdlib types whose canonical name carries a dot
			// (Service.Error) are nominal under that whole name.
			if qualifiedBuiltinTypes[canonical] {
				return TCon{Name: canonical, Args: args}, nil
			}
			if ct, ok := tEnv.customs[canonical]; ok {
				// The canonical name IS the identity. Two modules that
				// both declare `Color` used to produce one TCon{"Color"}
				// and unify with each other, which let a `case` the
				// checker had proven total fall through at runtime.
				_ = ct
				return TCon{Name: canonical, Args: args}, nil
			}
		}
		// Resolve aliases (substitute params). ParamIDs[i] is the
		// TVar ID that occurrences of Params[i] were rewritten to
		// when the alias was registered, so we can map directly
		// without walking the body to discover IDs.
		if alias, ok := tEnv.aliases[canonical]; found && ok {
			if len(args) != len(alias.Params) {
				return nil, fmt.Errorf("type alias %s expects %d arguments, got %d", t.Name, len(alias.Params), len(args))
			}
			if len(alias.ParamIDs) == 0 {
				// Non-parametric alias: nothing to substitute,
				// just return the body as-is.
				return alias.Body, nil
			}
			subst := make(map[int]Type, len(alias.ParamIDs))
			for i, id := range alias.ParamIDs {
				subst[id] = args[i]
			}
			return substituteVars(alias.Body, subst), nil
		}
		// Built-in primitives
		switch t.Name {
		case "Int":
			return TInt, nil
		case "Decimal":
			return TDecimal, nil
		case "String":
			return TString, nil
		case "Bool":
			return TBool, nil
		case "Char":
			return TChar, nil
		}
		// Opaque nominal type. `canonical` when the scope knows the name
		// (a local type whose body has not been built yet), the written
		// name otherwise: builtin nominals like View / Page / Sub.
		if found {
			return TCon{Name: canonical, Args: args}, nil
		}
		return TCon{Name: t.Name, Args: args}, nil

	case *ast.TypeArrow:
		from, err := convertTypeExprWithIDs(t.From, tEnv, nil)
		if err != nil {
			return nil, err
		}
		to, err := convertTypeExprWithIDs(t.To, tEnv, nil)
		if err != nil {
			return nil, err
		}
		return TArrow{From: from, To: to}, nil

	case *ast.TypeRecord:
		fields := make(map[string]Type, len(t.Fields))
		order := make([]string, 0, len(t.Fields))
		for _, f := range t.Fields {
			ft, err := convertTypeExprWithIDs(f.Type, tEnv, nil)
			if err != nil {
				return nil, err
			}
			fields[f.Name] = ft
			order = append(order, f.Name)
		}
		var tail Type
		if t.Extends != "" {
			if id, ok := tEnv.lookupParam(t.Extends); ok {
				tail = TVar{ID: id}
			} else {
				// Same rule as the TypeVar case above: only
				// declarations can reach this unbound, and an unbound
				// extension row is a typo or an undeclared parameter.
				return nil, fmt.Errorf("unbound type variable `%s` in record extension: declare it as a parameter of the type", t.Extends)
			}
		}
		return TRecord{Fields: fields, Order: order, Tail: tail}, nil

	case *ast.TypeUnit:
		return TUnit{}, nil

	case *ast.TypeTuple:
		members := make([]Type, len(t.Members))
		for i, m := range t.Members {
			mt, err := convertTypeExprWithIDs(m, tEnv, nil)
			if err != nil {
				return nil, err
			}
			members[i] = mt
		}
		return TTuple{Members: members}, nil
	}
	return nil, fmt.Errorf("unsupported type expression: %T", te)
}

// buildAnnotationScope walks an AST type expression collecting every named
// type variable and assigning one fresh var ID per name. Used so that the
// same name (`a`) becomes the same TVar across an annotation.
func buildAnnotationScope(te ast.TypeExpr) map[string]int {
	scope := map[string]int{}
	collectTypeVarNames(te, scope)
	return scope
}

func collectTypeVarNames(te ast.TypeExpr, out map[string]int) {
	switch t := te.(type) {
	case *ast.TypeVar:
		if _, exists := out[t.Name]; !exists {
			out[t.Name] = FreshVar().ID
		}
	case *ast.TypeCon:
		for _, a := range t.Args {
			collectTypeVarNames(a, out)
		}
	case *ast.TypeArrow:
		collectTypeVarNames(t.From, out)
		collectTypeVarNames(t.To, out)
	case *ast.TypeRecord:
		if t.Extends != "" {
			if _, exists := out[t.Extends]; !exists {
				out[t.Extends] = FreshVar().ID
			}
		}
		for _, f := range t.Fields {
			collectTypeVarNames(f.Type, out)
		}
	case *ast.TypeTuple:
		for _, m := range t.Members {
			collectTypeVarNames(m, out)
		}
	}
}

// buildCtorType constructs a curried arrow type: arg1 -> arg2 -> ... -> result.
func buildCtorType(args []Type, result Type) Type {
	t := result
	for i := len(args) - 1; i >= 0; i-- {
		t = TArrow{From: args[i], To: t}
	}
	return t
}

// annotationStaysGeneral holds a declaration to the signature it was given.
//
// An annotation's named type variables are universally quantified: `id : a ->
// a` promises to work for EVERY a, and the scheme stored for callers says so.
// So after the body has been unified against the annotation, each of those
// variables must still be a variable -- if solving the body pinned one to a
// concrete type, the body is less general than the signature and every caller
// is about to be lied to.
//
// Two ways to break the promise, and both are caught here:
//
//	bogus : a -> Int      the body forces a := Int, so `a` is no longer "any a"
//	bogus x = x + 1
//
//	same : a -> b -> a    the body forces a and b to be the same variable,
//	same x y = x + y      so the two names in the signature are one type
//
// The second is why the images are compared against each other and not only
// against concreteness: collapsing two quantified variables into one is the
// same loss of generality, arriving by a different route.
//
// There is a third, quieter route, and it arrives by CONSTRAINT rather than
// by type:
//
//	sortAny : List a -> List a      the body needs `a` to be comparable, so
//	sortAny xs = List.sort xs       this does not work for every a either
//
// The variable is still a variable, so the two checks above pass it. The
// signature is a lie all the same, and it was a load-bearing one: the scheme
// stored for callers dropped the constraint, so `sortAny` accepted a list of
// records and handed the runtime something it cannot order. Mar can spell
// this — `List comparable -> List comparable` — so the fix is to say it.
func annotationStaysGeneral(name string, vars []int, names map[int]string, s *Subst) error {
	if len(vars) == 0 {
		return nil
	}
	show := func(id int) string {
		if n, ok := names[id]; ok {
			return n
		}
		return TVar{ID: id}.String()
	}
	seen := map[int]int{} // resolved var id -> the annotation var that got there first
	for _, id := range vars {
		resolved := s.Apply(TVar{ID: id})
		rv, stillVar := resolved.(TVar)
		if !stillVar {
			return fmt.Errorf("%s: the annotation says this works for any `%s`, but the body only works for `%s`. "+
				"Either narrow the annotation by writing `%s` where it says `%s`, or make the body work for every type",
				name, show(id), resolved, resolved, show(id))
		}
		if first, clash := seen[rv.ID]; clash && first != id {
			return fmt.Errorf("%s: the annotation gives `%s` and `%s` as two independent types, "+
				"but the body forces them to be the same one. Use one name for both in the annotation, "+
				"or keep them apart in the body",
				name, show(first), show(id))
		}
		seen[rv.ID] = id
	}
	// Constraints last, so that a body which both collapses two variables
	// AND constrains them reports the collapse: `same : a -> b -> a` over
	// `x + y` is more usefully described as two names forced into one than
	// as a missing `number`.
	for _, id := range vars {
		rv, stillVar := s.Apply(TVar{ID: id}).(TVar)
		if !stillVar {
			continue
		}
		declared, _ := constrainedVarKind(show(id))
		if rv.Constraint != KindAny && rv.Constraint != declared {
			return fmt.Errorf("%s: the annotation says this works for any `%s`, but the body needs `%s` to be %s. "+
				"Write `%s` where the annotation says `%s`, and the signature will be true",
				name, show(id), show(id), kindNoun(rv.Constraint), kindVarName(rv.Constraint), show(id))
		}
	}
	return nil
}

// constrainedVarNames are the type-variable names that mean more than "any
// type". They are Elm's, and they exist because some signatures cannot be
// written honestly without them: `List.sort : List comparable -> List
// comparable` is the truth about that function, and `List a -> List a` is
// not. A trailing number distinguishes several of the same kind, so
// `comparable` and `comparable2` are two different comparable variables.
//
// Without a spelling for this, an annotation could quietly promise more than
// its body delivers: `sortAny : List a -> List a` over a body that sorts was
// accepted, republished as `List a`, and let a caller hand it a list of
// records — which the runtime then could not order.
func constrainedVarKind(name string) (Kind, bool) {
	base := strings.TrimRight(name, "0123456789")
	switch base {
	case "comparable":
		return KindComparable, true
	case "number":
		return KindNumber, true
	case "appendable":
		return KindAppendable, true
	}
	return KindAny, false
}

// stampConstrainedVarNames gives the vars named `comparable` / `number` /
// `appendable` the Kind their name claims. convertTypeExpr builds every
// annotation variable unconstrained because it works from names and IDs
// alone; this puts the constraint back on afterwards, which keeps the
// knowledge in one place rather than threading a second map through the
// converter.
func stampConstrainedVarNames(t Type, scope map[string]int) Type {
	var m map[int]Type
	for name, id := range scope {
		if k, ok := constrainedVarKind(name); ok {
			if m == nil {
				m = map[int]Type{}
			}
			m[id] = TVar{ID: id, Constraint: k}
		}
	}
	if m == nil {
		return t
	}
	return substituteVars(t, m)
}

// kindNoun and kindVarName put a Kind into a sentence: what the body needs,
// and the name that says so in an annotation.
func kindNoun(k Kind) string {
	switch k {
	case KindComparable:
		return "comparable"
	case KindNumber:
		return "a number"
	case KindAppendable:
		return "appendable"
	}
	return "restricted"
}

func kindVarName(k Kind) string {
	switch k {
	case KindComparable:
		return "comparable"
	case KindNumber:
		return "number"
	case KindAppendable:
		return "appendable"
	}
	return "a"
}
