package parityfixture

import (
	"fmt"
	"strconv"
	"strings"
)

// A `{name:Type}` param of a service contract fills one segment of the path,
// and the URL a Service.call requests is that path resolved against the app's
// server. Both clients built the path by joining the segments, so a String
// param could stop being one segment:
//
//	owner = ""    /{owner}/{repo} became //evil.invalid, which fetch and
//	              URLSession resolve to http://evil.invalid/, another server
//	              (the phone sent its session Bearer along)
//	owner = ".."  /../evil.invalid, which the browser sends as /evil.invalid
//	              and the server redirects there: another service
//
// Neither value can reach the service as that param: the server redirects a
// path holding an empty or a dot segment to the path without it, and the
// browser removes dot segments before sending. So both clients refuse them,
// send nothing, and answer the call with
// `Err (Service.ServerError sentence)`; every other value is percent-encoded
// into its segment. internal/jsserve drives the browser's Service.call with a
// fake fetch and internal/iosbundle the phone's against a real server, both
// with ServicePathProgram, and both hold the answers to ServicePathCases.

// ServicePathPattern is the contract the cases call: a String param first,
// where an empty value does the most damage.
const ServicePathPattern = "/{owner:String}/{repo:String}"

// ServicePathRepo is the repo every case sends: a host name that resolves
// nowhere (.invalid is reserved for that), so a client that turns the path
// into `//evil.invalid` asks for a server that cannot exist.
const ServicePathRepo = "evil.invalid"

// ServicePathCase is one owner and what both clients do with it.
type ServicePathCase struct {
	Owner string
	// Path is the path requested from the app's own server, percent-encoded
	// as sent; "" when the call is refused.
	Path string
	// Refused is the sentence the call's ServerError carries when nothing is
	// sent; "" when the request goes out.
	Refused string
	Why     string
}

// ServicePathCases are the owners both clients are held to.
var ServicePathCases = []ServicePathCase{
	{Owner: "", Refused: "{owner} in the path cannot be empty",
		Why: "an empty first segment makes the path //evil.invalid, which names another server"},
	{Owner: ".", Refused: `{owner} in the path cannot be "."`,
		Why: "a . segment is dropped, by the browser or by the server's redirect, so the call would reach /evil.invalid"},
	{Owner: "..", Refused: `{owner} in the path cannot be ".."`,
		Why: "a .. segment takes the segment before it away, so the call would reach another path"},
	{Owner: "...", Path: "/.../evil.invalid",
		Why: "three dots are a name, not a dot segment"},
	{Owner: "a/b", Path: "/a%2Fb/evil.invalid",
		Why: "a slash in a value stays inside its segment"},
	{Owner: "%2e%2e", Path: "/%252e%252e/evil.invalid",
		Why: "an encoded dot segment is encoded again, so it stays a name"},
	{Owner: "ana", Path: "/ana/evil.invalid",
		Why: "an ordinary value"},
}

// ServicePathCall names the Cmd ServicePathProgram declares for case i.
func ServicePathCall(i int) string { return "path" + strconv.Itoa(i) }

// ServicePathProgram declares the contract and one Cmd per case
// (ServicePathCall). Each Cmd's Msg carries what came back as a String:
// "Ok <body>" for an answer, "ServerError <message>" for a ServerError, and
// Service.errorToString of any other failure. More declarations can be
// appended to it.
func ServicePathProgram() string {
	var b strings.Builder
	b.WriteString(`module Main exposing (..)


type Msg
    = Said String


answered : Result Service.Error String -> Msg
answered r =
    case r of
        Ok body ->
            Said ("Ok " ++ body)

        Err (Service.ServerError m) ->
            Said ("ServerError " ++ m)

        Err e ->
            Said (Service.errorToString e)


repos : Service { owner : String, repo : String } String
repos =
    Service.declare GET "` + ServicePathPattern + `"
`)
	for i, c := range ServicePathCases {
		fmt.Fprintf(&b, `

%s : Cmd Msg
%s =
    Service.call repos { owner = %s, repo = %s } answered
`, ServicePathCall(i), ServicePathCall(i), strconv.Quote(c.Owner), strconv.Quote(ServicePathRepo))
	}
	return b.String()
}
