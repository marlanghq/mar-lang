package stdnames

// The natives List.sum and List.product read when a reference to them passes
// a `number` dictionary (ADR 0045): they take the dictionary, then the list.
// The checker writes one of these names on the reference as its
// implementation (ast.EQualified.Impl), and every runtime looks it up in the
// environment around the reference, where a program's own top-level
// definition of the same name would hide the builtin. A Mar identifier cannot
// begin with `$`, so no program can define either name.
const (
	ListSumWithDict     = "$listSumWith"
	ListProductWithDict = "$listProductWith"
)
