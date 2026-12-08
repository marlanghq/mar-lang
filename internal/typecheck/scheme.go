package typecheck

import "mar/internal/ast"

// Generalize quantifies the free variables of t that are NOT free in env.
//
//	generalize(env, t) = forall (FV(t) - FV(env)). t
//
// This is the "let-generalization" step: when a let-bound expression has been
// inferred to have type t, the variables free in t that don't appear in the
// outer environment are made polymorphic.
func Generalize(env *TypeEnv, t Type, s *Subst) Type {
	t = s.Apply(t)
	tFree := s.FreeVars(t)
	if len(tFree) == 0 {
		// Nothing to quantify, whatever the environment holds: the common
		// case (`n = model.count + 1`), and the one where resolving every
		// variable in scope was pure cost. Same result as below: no
		// quantified variables means t itself.
		return t
	}
	envFree := envFreeVars(env, s)

	var qVars []int
	for id := range tFree {
		if !envFree[id] {
			qVars = append(qVars, id)
		}
	}
	if len(qVars) == 0 {
		return t
	}
	return TForall{Vars: qVars, Body: t}
}

// Instantiate strips a TForall and replaces each quantified variable
// with a fresh one. If t is not a TForall, it's returned as-is.
//
// Kind preservation: when a quantified var is Comparable (or any
// future restricted Kind), the fresh var that replaces it MUST carry
// the same Kind. The forall header stores only IDs (`[]int`), so we
// walk the body once to harvest each ID's Kind before generating
// replacements. Without this, instantiating `forall k:Comparable. Dict
// k v` would produce `Dict t999 v` with `t999` unconstrained, and
// the comparable check would never fire at the call site.
func Instantiate(t Type) Type {
	f, ok := t.(TForall)
	if !ok {
		return t
	}
	out, _ := instantiateScheme(f)
	return out
}

// instantiateScheme is Instantiate, also returning what each quantified
// variable was replaced with.
func instantiateScheme(f TForall) (Type, map[int]Type) {
	kinds := harvestKinds(f.Body, f.Vars)
	mapping := make(map[int]Type, len(f.Vars))
	for _, id := range f.Vars {
		mapping[id] = TVar{ID: int(atomicNextVarID()), Constraint: kinds[id]}
	}
	return substituteVars(f.Body, mapping), mapping
}

// schemeUse is what one name reference found in the environment, and, when
// that was a scheme, what its quantified variables became at this reference.
type schemeUse struct {
	raw     Type
	mapping map[int]Type
}

// instantiateRef is Instantiate for a name reference, recording the use when
// expression tracking is on (see Subst.refs).
func (s *Subst) instantiateRef(e ast.Expr, t Type) Type {
	f, ok := t.(TForall)
	if !ok {
		if s.refs != nil {
			if v, isVar := t.(TVar); isVar {
				s.refs[e] = schemeUse{raw: v}
			}
		}
		return t
	}
	out, mapping := instantiateScheme(f)
	if s.refs != nil {
		s.refs[e] = schemeUse{raw: f, mapping: mapping}
	}
	return out
}

// harvestKinds walks t looking for every TVar whose ID is in `ids`
// and records its Constraint. Returns a map[id]Kind suitable for
// constructing replacement TVars.
//
// Each quantified var should appear at least once in the body (else
// quantifying it was pointless), so the lookup is well-defined.
// Vars that don't appear default to KindAny: harmless, since they
// won't show up in the substituted result anyway.
func harvestKinds(t Type, ids []int) map[int]Kind {
	want := make(map[int]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	out := make(map[int]Kind, len(ids))
	var walk func(Type)
	walk = func(t Type) {
		switch v := t.(type) {
		case TVar:
			if want[v.ID] {
				// First wins; subsequent occurrences should match
				// because the same ID can't have two different
				// constraints in a well-formed scheme.
				if _, seen := out[v.ID]; !seen {
					out[v.ID] = v.Constraint
				}
			}
		case TCon:
			for _, a := range v.Args {
				walk(a)
			}
		case TArrow:
			walk(v.From)
			walk(v.To)
		case TRecord:
			for _, f := range v.Fields {
				walk(f)
			}
			if v.Tail != nil {
				walk(v.Tail)
			}
		case TTuple:
			for _, m := range v.Members {
				walk(m)
			}
		case TForall:
			walk(v.Body)
		}
	}
	walk(t)
	return out
}

func substituteVars(t Type, m map[int]Type) Type {
	switch v := t.(type) {
	case TVar:
		if r, ok := m[v.ID]; ok {
			return r
		}
		return v
	case TCon:
		if len(v.Args) == 0 {
			return v
		}
		args := make([]Type, len(v.Args))
		for i, a := range v.Args {
			args[i] = substituteVars(a, m)
		}
		return TCon{Name: v.Name, Args: args}
	case TArrow:
		return TArrow{From: substituteVars(v.From, m), To: substituteVars(v.To, m)}
	case TRecord:
		fields := make(map[string]Type, len(v.Fields))
		for n, f := range v.Fields {
			fields[n] = substituteVars(f, m)
		}
		var tail Type
		if v.Tail != nil {
			tail = substituteVars(v.Tail, m)
		}
		return TRecord{Fields: fields, Order: v.Order, Tail: tail}
	case TUnit:
		return v
	case TTuple:
		members := make([]Type, len(v.Members))
		for i, mem := range v.Members {
			members[i] = substituteVars(mem, m)
		}
		return TTuple{Members: members}
	case TForall:
		// Skip variables that are already quantified in the inner forall.
		inner := map[int]Type{}
		quant := map[int]bool{}
		for _, id := range v.Vars {
			quant[id] = true
		}
		for k, repl := range m {
			if !quant[k] {
				inner[k] = repl
			}
		}
		return TForall{Vars: v.Vars, Body: substituteVars(v.Body, inner), Dicts: v.Dicts, Poly: v.Poly}
	}
	return t
}

// envFreeVars is FV(env): every type variable still bound somewhere in
// scope, and therefore not this let's to quantify.
//
// It reads the set the environment carries (TypeEnv.free) rather than
// walking the frames. It used to read `env.bindings` — the frame it was
// handed — and a frame holds exactly one binding, so it saw one name and
// declared everything else generalizable. Two parameters were enough to
// push a binder out of view:
//
//	f x y = let g = x in ( g + y, g ++ "!" )
//
// `g` was quantified over `x`'s own type variable, so `g` could be a
// number in one component and appendable in the other, and the module
// checked clean while publishing `f : Bool -> Int -> (Int, String)`.
//
// The IDs are resolved through the substitution here rather than at
// bind time, because that is where the current answer lives: an ID
// recorded when the frame was built may since have been unified with a
// type made of other variables, and those are free in the environment
// too.
func envFreeVars(env *TypeEnv, s *Subst) map[int]bool {
	out := map[int]bool{}
	for id := range env.free {
		for r := range s.FreeVars(TVar{ID: id}) {
			out[r] = true
		}
	}
	return out
}
