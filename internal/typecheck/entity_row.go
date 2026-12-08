package typecheck

import (
	"fmt"
	"strings"

	"mar/internal/ast"
)

// An entity's row type is the record every read of it hands back, and a read
// hands back one field per column, holding that column's value. So the row
// is a function of the columns: `{ id = Entity.serial, body = Entity.text
// Entity.notNull }` reads back `{ id : Int, body : String }`, closed.
//
// `Entity.define`'s signature cannot say it: its result is `Entity a` for any
// `a`, and the `columns` it takes is any `b`. Left at that, an entity whose
// row nothing declares would have the row its uses read: a read of a field
// no column holds would check clean and fail at run time, and an importer
// would get `forall a. Entity a`, free to read anything at all.
//
// So every reference to `Entity.define` carries one more fact, recorded
// where inference instantiates it (noteEntityDefine) and settled once its
// `columns` are known (solveEntityRows): its `a` is the record its `b`
// describes, one field per column, holding the `T` of that column's
// `Column T`. Recording it at the reference, not at a particular call shape,
// is what covers every way of writing the call: applied, piped with `|>` or
// `<|`, inside a `let`, or given a spec value declared elsewhere.
//
// A row the program writes down as a closed record (`notes : Entity Note`)
// is its own statement about the columns. Where the shape lint reads the
// entity, `notes = Entity.define { ... }`, the lint compares the two with a
// message for each way they can disagree (checkRowTypesAgainstSchemas).
// Anywhere else the lint sees no entity at all, so the row is compared here,
// by unifying it with the columns' record: a column the row leaves out would
// otherwise go out in every row a response carries. Every other row, a
// variable or a record with a rest, is unified with the columns' record the
// same way, so a use that reads any other field is a type error, and an
// annotation such as `Entity a` that claims more than the columns give is
// refused as more general than its body.

// entityRowSite is one reference to `Entity.define`: the `columns` its
// argument has and the row of the `Entity` it returns, as this reference
// instantiated them.
type entityRowSite struct {
	ref     ast.Expr
	columns Type
	row     Type
	settled bool
}

// entityDefineBuiltin is the internal name `Entity.define` resolves to.
const entityDefineBuiltin = "entityDefine"

// noteEntityDefine records a reference to `Entity.define`, whose type at this
// reference is t, so its row can be tied to its columns once they are known.
func (s *Subst) noteEntityDefine(e ast.Expr, builtin string, t Type) {
	if builtin != entityDefineBuiltin {
		return
	}
	arrow, ok := t.(TArrow)
	if !ok {
		return
	}
	spec, ok := arrow.From.(TRecord)
	if !ok || spec.Fields["columns"] == nil {
		return
	}
	entity, ok := arrow.To.(TCon)
	if !ok || entity.Name != "Entity" || len(entity.Args) != 1 {
		return
	}
	s.entityRows = append(s.entityRows, &entityRowSite{
		ref:     e,
		columns: spec.Fields["columns"],
		row:     entity.Args[0],
	})
}

// solveEntityRows settles every site from index `from` on whose answer is
// known: a closed row the shape lint reads is left to it, and any other row
// is unified with the record its columns describe once the columns are a
// closed record. A site whose columns are not known yet stays pending.
func (s *Subst) solveEntityRows(from int) error {
	for _, site := range s.entityRows[from:] {
		if site.settled {
			continue
		}
		if s.linted[site.ref] && isClosedRecord(site.row, s) {
			site.settled = true
			continue
		}
		columns, known := closedRecord(site.columns, s)
		if !known {
			continue
		}
		want, err := rowOfColumns(site, columns, s)
		if err != nil {
			return err
		}
		site.settled = true
		said := Pretty(s.Apply(site.row))
		if row, closed := closedRecord(site.row, s); closed {
			if why := rowAgainstColumns(row, want, s); len(why) > 0 {
				return errorfExpr(site.ref,
					"Entity.define: every row of this entity holds one field per column, %s, "+
						"and the program says it is an Entity %s.\n  %s",
					Pretty(s.Apply(want)), said, strings.Join(why, "\n  "))
			}
		}
		if err := Unify(site.row, want, s); err != nil {
			return errorfExpr(site.ref,
				"Entity.define: the columns make every row of this entity a %s, one field per "+
					"column, and the program says it is an Entity %s: %v",
				Pretty(s.Apply(want)), said, err)
		}
	}
	return nil
}

// rowAgainstColumns names each column a closed row has no field for, and each
// field it has no column for. A field whose type differs is left to Unify,
// which names both types.
func rowAgainstColumns(row, columns TRecord, s *Subst) []string {
	var why []string
	for _, name := range fieldOrder(columns) {
		if _, ok := row.Fields[name]; !ok {
			why = append(why, fmt.Sprintf(
				"The column `%s` has no field in the row type, so it goes out, unnamed, with "+
					"every row a response sends. Add `%s : %s` to the row type, or remove the column.",
				name, name, Pretty(s.Apply(columns.Fields[name]))))
		}
	}
	for _, name := range fieldOrder(row) {
		if _, ok := columns.Fields[name]; !ok {
			why = append(why, fmt.Sprintf(
				"The field `%s` has no column, so no row the database hands back holds it. "+
					"Add a `%s` column, or remove the field.",
				name, name))
		}
	}
	return why
}

// pendingEntityRows refuses a site whose row is still open once the whole
// module has been inferred: its columns are never known in this module, so
// nothing says which fields its rows hold.
func (s *Subst) pendingEntityRows() error {
	if err := s.solveEntityRows(0); err != nil {
		return err
	}
	for _, site := range s.entityRows {
		if !site.settled {
			return errorfExpr(site.ref,
				"Entity.define: the `columns` of this entity are not known here, so neither are "+
					"the fields its rows hold.\n"+
					"  Give Entity.define its columns record, written out or held by a value of this "+
					"module")
		}
	}
	return nil
}

// lintedEntityDefines returns the references to `Entity.define` the shape
// lint reads an entity from: the function of a top-level value whose body is
// `Entity.define` applied to a record written out (tryParseEntityDefine). The
// lint either registers that entity, and holds its row, its writes and its
// uniques to its columns, or refuses it.
func lintedEntityDefines(mod *ast.Module) map[ast.Expr]bool {
	out := map[ast.Expr]bool{}
	for _, d := range mod.Decls {
		v, ok := d.(*ast.ValueDecl)
		if !ok {
			continue
		}
		if _, ok := tryParseEntityDefine(v.Body, nil); ok {
			out[v.Body.(*ast.EApp).Fn] = true
		}
	}
	return out
}

// monomorphicInEntityRows drops from a `let` binding's scheme every variable
// a pending site mentions. Generalizing one would hand each use of the
// binding a fresh copy that the site, once settled, never reaches.
func (s *Subst) monomorphicInEntityRows(scheme Type) Type {
	f, ok := scheme.(TForall)
	if !ok {
		return scheme
	}
	held := map[int]bool{}
	for _, site := range s.entityRows {
		if site.settled {
			continue
		}
		for id := range s.FreeVars(site.row) {
			held[id] = true
		}
		for id := range s.FreeVars(site.columns) {
			held[id] = true
		}
	}
	if len(held) == 0 {
		return scheme
	}
	kept := make([]int, 0, len(f.Vars))
	for _, id := range f.Vars {
		if !held[id] {
			kept = append(kept, id)
		}
	}
	if len(kept) == 0 {
		return f.Body
	}
	return TForall{Vars: kept, Body: f.Body}
}

// rowOfColumns builds the closed record a columns record describes: one field
// per column, holding the `T` of its `Column T`. A field whose type is a
// variable is a column of a type not known yet. A field of any other type is
// not a column (the runtime refuses it when the entity is built), so the row
// leaves it out, as the shape lint's schema does.
func rowOfColumns(site *entityRowSite, columns TRecord, s *Subst) (TRecord, error) {
	row := TRecord{Fields: map[string]Type{}}
	for _, name := range fieldOrder(columns) {
		var value Type
		switch col := s.Apply(columns.Fields[name]).(type) {
		case TCon:
			if col.Name != "Column" || len(col.Args) != 1 {
				continue
			}
			value = col.Args[0]
		case TVar:
			value = FreshVar()
			if err := Unify(col, TColumn(value), s); err != nil {
				return TRecord{}, errorfExpr(site.ref, "Entity.define: column `%s`: %v", name, err)
			}
		default:
			continue
		}
		row.Fields[name] = value
		row.Order = append(row.Order, name)
	}
	return row, nil
}

// closedRecord resolves t to a record with every field gathered, and reports
// whether it is closed.
func closedRecord(t Type, s *Subst) (TRecord, bool) {
	rec, ok := s.Apply(t).(TRecord)
	if !ok {
		return TRecord{}, false
	}
	rec = flattenRow(rec, s)
	return rec, rec.Tail == nil
}

func isClosedRecord(t Type, s *Subst) bool {
	_, closed := closedRecord(t, s)
	return closed
}

// entityDefinitionsFirst returns the order a module's declarations are
// inferred in: every value with no annotation whose body names
// `Entity.define`, each after the unannotated values its body reads
// (transitively), then everything else in source order.
//
// Inferring a definition before its uses is the order dependencies give, and
// with it an entity's row is settled before any read of it is inferred, so a
// wrong field is reported at the read, wherever the entity is written. A
// value the definition reads comes before it, so its columns are known when
// it is settled. An annotated value needs no place in this order: every use
// of it reads its annotation.
func entityDefinitionsFirst(mod *ast.Module, annotated map[string]Type) []ast.Decl {
	byName := map[string]*ast.ValueDecl{}
	var entities []*ast.ValueDecl
	for _, d := range mod.Decls {
		v, ok := d.(*ast.ValueDecl)
		if !ok {
			continue
		}
		if _, dup := byName[v.Name]; !dup {
			byName[v.Name] = v
		}
		if _, has := annotated[v.Name]; !has && namesEntityDefine(v.Body) {
			entities = append(entities, v)
		}
	}
	if len(entities) == 0 {
		return mod.Decls
	}
	deps := buildValueGraph(mod).deps
	placed := map[ast.Decl]bool{}
	out := make([]ast.Decl, 0, len(mod.Decls))
	var place func(v *ast.ValueDecl)
	place = func(v *ast.ValueDecl) {
		if placed[v] {
			return
		}
		placed[v] = true
		for _, name := range deps[v.Name] {
			if dep, ok := byName[name]; ok {
				if _, has := annotated[name]; !has {
					place(dep)
				}
			}
		}
		out = append(out, v)
	}
	for _, v := range entities {
		place(v)
	}
	for _, d := range mod.Decls {
		if !placed[d] {
			out = append(out, d)
		}
	}
	return out
}

// namesEntityDefine reports whether e refers to `Entity.define` anywhere.
func namesEntityDefine(e ast.Expr) bool {
	switch n := e.(type) {
	case *ast.EQualified:
		return strings.Join(n.Module, ".") == "Entity" && n.Name == "define"
	case *ast.EVar:
		return n.Name == entityDefineBuiltin
	}
	found := false
	ast.EachChild(e, func(c ast.Expr) {
		if !found && c != nil {
			found = namesEntityDefine(c)
		}
	})
	return found
}
