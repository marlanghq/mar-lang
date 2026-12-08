package conformance

// RaiseCases are stdlib calls that leave the range of Int (ADR 0021). Each is
// one String value, `x = <Expr>`, in a module that starts with RaisePrelude,
// and every runtime must answer it the same way: the value it returns, or the
// sentence it RAISES, which is the sentence `+` and `*` raise for the same
// operands.
//
// They cannot ride in Source: a Mar error is not catchable, so a value that
// raises stops the module holding it. Each case is its own program instead.
//
// List.sum and List.product fold left from the first element, so the sentence
// names the running total and the element that took it out of range. `total`
// and `totalProduct` are polymorphic over `number`, so a call at Int reaches
// the folds through the `number` dictionary (ADR 0045) rather than directly.
//
// The `overApplied` cases pin the ORDER of an application that hands a
// function more arguments than it takes. `offsetFrom 1 big` calls
// `offsetFrom 1` the moment it has its one argument, and only then evaluates
// `big` for the function it returned. Both fail, so which sentence comes out
// says which ran first. Once at the top of an expression, and once in a
// function body's tail position, which each runtime evaluates on its own path.
var RaiseCases = []struct{ Name, Expr, Says string }{
	{"sumAtTheEdge", "String.fromInt (List.sum [ 9007199254740990, 1 ])", "9007199254740991"},
	{"sumPastTheEdge", "String.fromInt (List.sum [ 9007199254740991, 1 ])",
		"Int overflow: 9007199254740991 + 1 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"sumPastTheNegativeEdge", "String.fromInt (List.sum [ 0 - 9007199254740991, 0 - 1 ])",
		"Int overflow: -9007199254740991 + -1 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"sumOfMany", "String.fromInt (List.sum (List.map (\\n -> n * 1000000000) (List.range 1 10000)))",
		"Int overflow: 9003646000000000 + 4244000000000 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"productAtTheEdge", "String.fromInt (List.product [ 94906265, 94906265 ])", "9007199136250225"},
	{"productPastTheEdge", "String.fromInt (List.product [ 94906267, 94906267 ])",
		"Int overflow: 94906267 * 94906267 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"productPast64Bits", "String.fromInt (List.product [ 3037000500, 3037000500 ])",
		"Int overflow: 3037000500 * 3037000500 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"productOfMany", "String.fromInt (List.product (List.range 1 20))",
		"Int overflow: 6402373705728000 * 19 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"sumThroughADictionary", "String.fromInt (total [ 9007199254740991, 1 ])",
		"Int overflow: 9007199254740991 + 1 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"productThroughADictionary", "String.fromInt (totalProduct [ 94906267, 94906267 ])",
		"Int overflow: 94906267 * 94906267 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"operatorsAgree", "String.fromInt (94906267 * 94906267)",
		"Int overflow: 94906267 * 94906267 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"overApplied", "String.fromInt (offsetFrom 0 (0 - 5))", "9007199254740986"},
	{"overAppliedFailsInTheFirstCall", "String.fromInt (offsetFrom 1 (9007199254740991 * 2))",
		"Int overflow: 9007199254740991 + 1 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
	{"overAppliedInATailPosition", "String.fromInt (offsetFromInABody 1)",
		"Int overflow: 9007199254740991 + 1 is outside the range of Int (-9007199254740991 to 9007199254740991)"},
}

// RaisePrelude is the top of every RaiseCases program.
const RaisePrelude = `module Main exposing (..)


total : List number -> number
total xs =
    List.sum xs


totalProduct : List number -> number
totalProduct xs =
    List.product xs


offsetFrom : Int -> (Int -> Int)
offsetFrom a =
    let
        base =
            9007199254740991 + a
    in
    \b -> b + base


offsetFromInABody : Int -> Int
offsetFromInABody a =
    offsetFrom a (9007199254740991 * 2)
`

// RaiseEntry is the value each RaiseCases program is asked for.
const RaiseEntry = "Main.x"

// RaiseProgram is the module for one RaiseCases expression.
func RaiseProgram(expr string) string {
	return RaisePrelude + "\n\nx : String\nx =\n    " + expr + "\n"
}
