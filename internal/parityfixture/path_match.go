package parityfixture

import (
	"strings"
)

// A URL is matched against a route pattern in three places: the server picks
// the service a request goes to (runtime.MatchURL), and the browser
// (matchPathPattern in runtime.js) and the phone (MarPath.match) pick the page
// a URL shows. A typed segment that does not decode is not a match, and the
// next route is tried, as with Elm's Url.Parser. The three have to agree on
// which segments decode, or one URL is a different route on each.
//
// internal/runtime holds the server to PathMatchCases, internal/jsserve the
// browser's router, internal/iosbundle the phone's matcher.

// PathMatchCase is one URL, as it travels (percent-encoded), against one
// pattern.
type PathMatchCase struct {
	Pattern string
	URL     string
	// Params is what the match reads, in the pattern's order, written by
	// PathParamText and joined by ";". "" for a pattern with no params.
	Params string
	// NoMatch is set when the URL is not one the pattern names.
	NoMatch bool
	Why     string
}

// PathParamText writes one matched param the way the cases spell it:
// `id=I5` for an Int, `name=S[a b]` for a String.
func PathParamText(name, kind, value string) string {
	if kind == "Int" {
		return name + "=I" + value
	}
	return name + "=S[" + value + "]"
}

// PathParams splits a pattern into its `{name:Type}` params, in order.
func PathParams(pattern string) (names, types []string) {
	for _, seg := range strings.Split(pattern, "/") {
		if !strings.HasPrefix(seg, "{") || !strings.HasSuffix(seg, "}") {
			continue
		}
		name, ty, _ := strings.Cut(seg[1:len(seg)-1], ":")
		names = append(names, name)
		types = append(types, ty)
	}
	return names, types
}

// PathMatchCases are the URLs all three runtimes are held to.
var PathMatchCases = []PathMatchCase{
	{Pattern: "/issues/{id:Int}", URL: "/issues/5", Params: "id=I5",
		Why: "an ordinary id"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/my-open", NoMatch: true,
		Why: "a word is not an Int, so the route after this one gets the URL"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/search", NoMatch: true,
		Why: "the other literal next to the Int route in examples/bigapp"},
	{Pattern: "/issues/my-open", URL: "/issues/my-open", Params: "",
		Why: "the literal route takes it"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/-3", Params: "id=I-3",
		Why: "a sign is part of an Int"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/+5", Params: "id=I5",
		Why: "a plus sign too, as Elm's String.toInt reads it"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/05", Params: "id=I5",
		Why: "a leading zero is still the number"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/-0", Params: "id=I0",
		Why: "minus zero is zero"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/%35", Params: "id=I5",
		Why: "a percent-encoded digit is decoded before it is read"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/9007199254740991", Params: "id=I9007199254740991",
		Why: "the largest Int"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/9007199254740992", NoMatch: true,
		Why: "one past the largest Int is not an Int"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/+", NoMatch: true,
		Why: "a sign with no digits"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/1_000", NoMatch: true,
		Why: "no digit separators"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/0x10", NoMatch: true,
		Why: "no other bases"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/%205", NoMatch: true,
		Why: "no spaces"},
	{Pattern: "/issues/{id:Int}", URL: "/issues/5/comments", NoMatch: true,
		Why: "one segment more than the pattern"},
	{Pattern: "/issues/{id:Int}/comments", URL: "/issues/7/comments", Params: "id=I7",
		Why: "a param between literals"},
	{Pattern: "/files/{name:String}", URL: "/files/a%2Fb", Params: "name=S[a/b]",
		Why: "a slash in a value is one segment: the path is split before it is decoded"},
	{Pattern: "/files/{name:String}", URL: "/files/a%20b", Params: "name=S[a b]",
		Why: "a space"},
	{Pattern: "/files/{name:String}", URL: "/files/%C3%A7", Params: "name=S[ç]",
		Why: "UTF-8"},
	{Pattern: "/files/{name:String}", URL: "/files/%FF", Params: "name=S[%FF]",
		Why: "bytes that are not UTF-8 are kept as they came"},
	{Pattern: "/files/{name:String}", URL: "/files/a/b", NoMatch: true,
		Why: "an unencoded slash is two segments"},
	{Pattern: "/files/{name:String}/{n:Int}", URL: "/files/x/2", Params: "name=S[x];n=I2",
		Why: "two params, in the pattern's order"},
	{Pattern: "/café", URL: "/caf%C3%A9", Params: "",
		Why: "a literal is compared with the decoded segment: this is the URL a browser shows for /café"},
	{Pattern: "/café", URL: "/café", Params: "",
		Why: "and with the same text unencoded, the path the phone carries"},
	{Pattern: "/café/{id:Int}", URL: "/caf%C3%A9/5", Params: "id=I5",
		Why: "a literal next to a param is compared the same way"},
	{Pattern: "/a/b", URL: "/a%2Fb", NoMatch: true,
		Why: "a slash decoded from %2F is inside one segment, so it is not the two segments of a literal path"},
	{Pattern: "/caf%C3%A9", URL: "/caf%C3%A9", NoMatch: true,
		Why: "a literal is text: written percent-encoded, it names the text with the percent signs in it"},
	{Pattern: "/100%", URL: "/100%", Params: "",
		Why: "a segment that does not decode is compared as it came"},
	{Pattern: "/a/\u0301", URL: "/a%2F%CC%81", NoMatch: true,
		Why: "a slash decoded from %2F stays inside its segment even when a combining mark follows it"},
	{Pattern: "/a/{s:String}", URL: "/a/\u0301", Params: "s=S[\u0301]",
		Why: "a path is cut at every slash, one followed by a combining mark too"},
}
