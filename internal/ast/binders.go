package ast

// PatternNames appends the names p binds. The type checker and the passes
// after it read binders from here, so they agree on what a pattern puts in
// scope.
func PatternNames(p Pattern, out []string) []string {
	switch q := p.(type) {
	case *PVar:
		out = append(out, q.Name)
	case *PCtor:
		for _, a := range q.Args {
			out = PatternNames(a, out)
		}
	case *PTuple:
		for _, m := range q.Members {
			out = PatternNames(m, out)
		}
	case *PRecord:
		out = append(out, q.Fields...)
	case *PList:
		for _, el := range q.Elements {
			out = PatternNames(el, out)
		}
	case *PCons:
		out = PatternNames(q.Head, out)
		out = PatternNames(q.Tail, out)
	}
	return out
}
