package runtime

import (
	"testing"
)

// Stacked authorization decorators all apply. `Auth.protect c h |>
// Auth.requireOwner load owner |> Auth.authorize load policy` is how an app
// says "the owner, and only while the policy allows it", and a request reaches
// the handler only when every gate passes.
//
// A decorator that wrote a single gate slot would let the outermost resource
// gate replace the ones before it. With requireOwner then authorize, another
// member reads any row by id (200 with someone else's row); in the other
// order the policy is the gate that disappears; and `mar check` and the boot
// say nothing either way.
//
// The order is defined: the session first (401, before the request is
// decoded or checked), then every role gate (403, no I/O), then every
// resource gate in the order written. A resource gate runs its own loader
// once, Nothing answers 404 and a refusing policy 403, and the first refusal
// is the answer.

// gatedProgram is an app reduced to what the gates read: three docs, two
// owners, one locked doc, and the same loader on every gate.
const gatedProgram = `module Docs exposing (..)


type Role
    = Member
    | Admin


type alias User =
    { id : Int, role : Role }


type alias Doc =
    { id : Int, ownerId : Int, locked : Bool }


docs : List Doc
docs =
    [ { id = 1, ownerId = 1, locked = False }
    , { id = 2, ownerId = 1, locked = True }
    , { id = 3, ownerId = 2, locked = False }
    ]


loadDoc : { id : Int } -> User -> Task (Maybe Doc)
loadDoc request _ =
    Task.succeed (List.head (List.filter (\d -> d.id == request.id) docs))


notLocked : { id : Int } -> User -> Doc -> Bool
notLocked _ _ doc =
    not doc.locked


readDoc : { id : Int } -> User -> Task String
readDoc _ _ =
    Task.succeed "read"


ownerThenPolicy : Service { id : Int } String
ownerThenPolicy =
    Service.declare GET "/owner-then-policy/{id:Int}"


policyThenOwner : Service { id : Int } String
policyThenOwner =
    Service.declare GET "/policy-then-owner/{id:Int}"


ownerRolePolicy : Service { id : Int } String
ownerRolePolicy =
    Service.declare GET "/owner-role-policy/{id:Int}"


ownerThenPolicyService =
    Auth.protect ownerThenPolicy readDoc
        |> Auth.requireOwner loadDoc (\d -> d.ownerId)
        |> Auth.authorize loadDoc notLocked


policyThenOwnerService =
    Auth.protect policyThenOwner readDoc
        |> Auth.authorize loadDoc notLocked
        |> Auth.requireOwner loadDoc (\d -> d.ownerId)


ownerRolePolicyService =
    Auth.protect ownerRolePolicy readDoc
        |> Auth.requireOwner loadDoc (\d -> d.ownerId)
        |> Auth.requireRole Admin
        |> Auth.authorize loadDoc notLocked


member : Role
member =
    Member


admin : Role
admin =
    Admin
`

// dispatchAt sends one request to a service at a concrete URL, the way the
// server does, and answers its status.
func dispatchAt(t *testing.T, es VExposedService, path string, user Value) int64 {
	t.Helper()
	route := ExposedServiceToRoute(es).(VRecord)
	handler := route.Fields["handler"].(VFn)
	req := VRecord{
		Fields: map[string]Value{"path": VString{V: path}, "__user": user},
		Order:  []string{"path", "__user"},
	}
	effV, err := handler.Native([]Value{req})
	if err != nil {
		t.Fatalf("handler call: %v", err)
	}
	out, err := effV.(VEffect).Run()
	if err != nil {
		t.Fatalf("effect run: %v", err)
	}
	return statusOf(t, out.(VRecord))
}

func TestStackedResourceGatesEachRefuseOnTheirOwn(t *testing.T) {
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(VAuth{Role: projects("role")}); err != nil {
		t.Fatal(err)
	}
	mod := checkAndLoad(t, gatedProgram)
	get := func(name string) Value {
		t.Helper()
		v, err := mod.Get(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return v
	}
	service := func(name string) VExposedService {
		t.Helper()
		es, ok := get(name).(VExposedService)
		if !ok {
			t.Fatalf("%s is %T, not a service", name, get(name))
		}
		return es
	}
	user := func(id int64, role Value) Value {
		return vJust(VRecord{
			Fields: map[string]Value{"id": VInt{V: id}, "role": role},
			Order:  []string{"id", "role"},
		})
	}
	alice := user(1, get("member"))
	bob := user(2, get("member"))
	aliceAdmin := user(1, get("admin"))

	cases := []struct {
		service, path, who string
		user               Value
		want               int64
	}{
		// requireOwner, then authorize. Bob reading Alice's doc is the IDOR.
		{"ownerThenPolicyService", "/owner-then-policy/1", "bob", bob, 403},
		{"ownerThenPolicyService", "/owner-then-policy/2", "alice, locked", alice, 403},
		{"ownerThenPolicyService", "/owner-then-policy/1", "alice", alice, 200},
		{"ownerThenPolicyService", "/owner-then-policy/99", "alice, no such doc", alice, 404},
		{"ownerThenPolicyService", "/owner-then-policy/1", "nobody", vNothing(), 401},

		// The other order: the policy is the gate that must not disappear.
		{"policyThenOwnerService", "/policy-then-owner/2", "alice, locked", alice, 403},
		{"policyThenOwnerService", "/policy-then-owner/1", "bob", bob, 403},
		{"policyThenOwnerService", "/policy-then-owner/1", "alice", alice, 200},
		{"policyThenOwnerService", "/policy-then-owner/99", "alice, no such doc", alice, 404},

		// A role gate between two resource gates. The role is checked before
		// any loader, so a member cannot tell an existing id from a missing one.
		{"ownerRolePolicyService", "/owner-role-policy/1", "alice, member", alice, 403},
		{"ownerRolePolicyService", "/owner-role-policy/99", "alice, member, no such doc", alice, 403},
		{"ownerRolePolicyService", "/owner-role-policy/1", "alice, admin", aliceAdmin, 200},
		{"ownerRolePolicyService", "/owner-role-policy/2", "alice, admin, locked", aliceAdmin, 403},
		{"ownerRolePolicyService", "/owner-role-policy/3", "alice, admin, bob's doc", aliceAdmin, 403},
		{"ownerRolePolicyService", "/owner-role-policy/99", "alice, admin, no such doc", aliceAdmin, 404},
	}
	for _, c := range cases {
		if got := dispatchAt(t, service(c.service), c.path, c.user); got != c.want {
			t.Errorf("%s %s as %s: status %d, want %d", c.service, c.path, c.who, got, c.want)
		}
	}
}

// A protected service answers a caller with no session 401 before it decodes
// or checks the request, so a request it cannot decode gets the same 401 as
// any other: a `q` that is not JSON, a path that does not match the pattern,
// an id sent in the URL and again in `q`. A 422 there would describe the
// endpoint to someone who has not signed in. Signed in, a `q` that does not
// decode is 422, and a path the pattern does not take is 404, as for any URL
// no route takes.
func TestARequestFromNobodyIsAnswered401BeforeItIsDecoded(t *testing.T) {
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(VAuth{Role: projects("role")}); err != nil {
		t.Fatal(err)
	}
	mod := checkAndLoad(t, gatedProgram)
	v, err := mod.Get("ownerThenPolicyService")
	if err != nil {
		t.Fatal(err)
	}
	member, err := mod.Get("member")
	if err != nil {
		t.Fatal(err)
	}
	handler := ExposedServiceToRoute(v.(VExposedService)).(VRecord).Fields["handler"].(VFn)
	alice := vJust(VRecord{
		Fields: map[string]Value{"id": VInt{V: 1}, "role": member},
		Order:  []string{"id", "role"},
	})
	for _, c := range []struct {
		what, path, query string
		signedIn          int64
	}{
		{"a q that is not JSON", "/owner-then-policy/1", "q=%7Bnot", 422},
		{"a path the pattern does not match", "/owner-then-policy/1.0", "", 404},
		{"the id in the URL and again in q", "/owner-then-policy/1", "q=%7B%22id%22%3A2%7D", 422},
	} {
		for _, who := range []struct {
			name string
			user Value
			want int64
		}{{"nobody", vNothing(), 401}, {"alice", alice, c.signedIn}} {
			req := VRecord{
				Fields: map[string]Value{"path": VString{V: c.path}, "query": VString{V: c.query}, "__user": who.user},
				Order:  []string{"path", "query", "__user"},
			}
			eff, err := handler.Native([]Value{req})
			if err != nil {
				t.Fatal(err)
			}
			out, err := eff.(VEffect).Run()
			if err != nil {
				t.Fatal(err)
			}
			if got := statusOf(t, out.(VRecord)); got != who.want {
				t.Errorf("%s, as %s: status %d, want %d", c.what, who.name, got, who.want)
			}
		}
	}
}

// countingLoader finds `found` (Nothing when it is nil) and counts its runs.
func countingLoader(runs *int, found Value) Value {
	return nativeFn(2, func([]Value) (Value, error) {
		return VEffect{Tag: "load", Run: func() (Value, error) {
			*runs++
			if found == nil {
				return vNothing(), nil
			}
			return vJust(found), nil
		}}, nil
	})
}

func allows(b bool) Value {
	return nativeFn(3, func([]Value) (Value, error) { return VBool{V: b}, nil })
}

func authorizeWith(t *testing.T, es VExposedService, loader, policy Value) VExposedService {
	t.Helper()
	out, err := makeAuthAuthorize([]Value{loader, policy, es})
	if err != nil {
		t.Fatal(err)
	}
	return out.(VExposedService)
}

func requireRoleOf(t *testing.T, es VExposedService, role string) VExposedService {
	t.Helper()
	out, err := makeAuthRequireRole([]Value{VString{V: role}, es})
	if err != nil {
		t.Fatal(err)
	}
	return out.(VExposedService)
}

var aRow = VRecord{Fields: map[string]Value{"x": VInt{V: 1}}, Order: []string{"x"}}

// answering is a protected service whose handler answers 200, so a request
// that gets past every gate says so.
func answering() VExposedService {
	es := stubExposed()
	es.Service.Handler = nativeFn(2, func([]Value) (Value, error) {
		return VEffect{Tag: "ok", Run: func() (Value, error) { return VString{V: "ok"}, nil }}, nil
	})
	return es
}

func TestEveryResourceGateRunsItsOwnLoaderOnce(t *testing.T) {
	// The same loader on two gates loads twice, once per gate: a loader is a
	// Task, and nothing tells two function values apart reliably enough to
	// share a result between gates.
	runs := 0
	loader := countingLoader(&runs, aRow)
	var handed []Value
	es := answering()
	es.Service.Handler = nativeFn(2, func(args []Value) (Value, error) {
		handed = args
		return VEffect{Tag: "ok", Run: func() (Value, error) { return VString{V: "ok"}, nil }}, nil
	})
	es = authorizeWith(t, es, loader, allows(true))
	es = authorizeWith(t, es, loader, allows(true))

	me := stubUser(7, "member", nil)
	resp := runDispatch(t, es, `{}`, vJust(me))
	if got := statusOf(t, resp); got != 200 {
		t.Fatalf("both gates pass: status %d (body %q)", got, bodyOf(t, resp))
	}
	if runs != 2 {
		t.Fatalf("the loader ran %d times, want once per gate (2)", runs)
	}
	// The handler gets the request and the user, never a gate's resource.
	if len(handed) != 2 || !equalValues(handed[1], me) {
		t.Fatalf("the handler got %v, want the request and the signed-in user", handed)
	}
}

func TestTheFirstGateToRefuseAnswers(t *testing.T) {
	cases := []struct {
		name               string
		firstFinds         Value
		firstAllows        bool
		secondFinds        Value
		want               int64
		wantFirst, wantSec int
	}{
		{"the first finds nothing", nil, true, aRow, 404, 1, 0},
		{"the first policy refuses", aRow, false, aRow, 403, 1, 0},
		{"the second finds nothing", aRow, true, nil, 404, 1, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			first, second := 0, 0
			es := answering()
			es = authorizeWith(t, es, countingLoader(&first, c.firstFinds), allows(c.firstAllows))
			es = authorizeWith(t, es, countingLoader(&second, c.secondFinds), allows(true))
			resp := runDispatch(t, es, `{}`, vJust(stubUser(1, "member", nil)))
			if got := statusOf(t, resp); got != c.want {
				t.Fatalf("status %d, want %d (body %q)", got, c.want, bodyOf(t, resp))
			}
			if first != c.wantFirst || second != c.wantSec {
				t.Fatalf("loaders ran %d and %d times, want %d and %d", first, second, c.wantFirst, c.wantSec)
			}
		})
	}
}

func TestNoLoaderRunsBeforeTheSessionAndTheRoles(t *testing.T) {
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(VAuth{Role: projects("role")}); err != nil {
		t.Fatal(err)
	}
	// Both spellings: the role written before the resource gates and after.
	for _, roleLast := range []bool{false, true} {
		runs := 0
		es := answering()
		if !roleLast {
			es = requireRoleOf(t, es, "admin")
		}
		es = authorizeWith(t, es, countingLoader(&runs, nil), allows(true))
		es = authorizeWith(t, es, countingLoader(&runs, nil), allows(true))
		if roleLast {
			es = requireRoleOf(t, es, "admin")
		}

		if got := statusOf(t, runDispatch(t, es, `{}`, vNothing())); got != 401 {
			t.Errorf("roleLast=%v, nobody signed in: status %d, want 401", roleLast, got)
		}
		if got := statusOf(t, runDispatch(t, es, `{}`, vJust(stubUser(1, "member", nil)))); got != 403 {
			t.Errorf("roleLast=%v, a member: status %d, want 403", roleLast, got)
		}
		if runs != 0 {
			t.Errorf("roleLast=%v: a loader ran %d times before the session and the role passed", roleLast, runs)
		}
		if got := statusOf(t, runDispatch(t, es, `{}`, vJust(stubUser(1, "admin", nil)))); got != 404 {
			t.Errorf("roleLast=%v, an admin: status %d, want the loader's 404", roleLast, got)
		}
	}
}

func TestEveryRoleGateHasToPass(t *testing.T) {
	// Two different roles can never both hold; the boot refuses that program
	// (CheckRoleGatesAgree), and the dispatcher refuses it too.
	ResetAuth()
	t.Cleanup(ResetAuth)
	if err := RegisterAuth(VAuth{Role: projects("role")}); err != nil {
		t.Fatal(err)
	}
	es := requireRoleOf(t, requireRoleOf(t, answering(), "admin"), "member")
	for _, role := range []string{"admin", "member"} {
		if got := statusOf(t, runDispatch(t, es, `{}`, vJust(stubUser(1, role, nil)))); got != 403 {
			t.Errorf("a %s: status %d, want 403", role, got)
		}
	}
}

func TestDecoratingOneServiceTwoWaysKeepsEachItsOwnGates(t *testing.T) {
	// A service value is decorated by copy, and two decorations of the same
	// base must not share where their gates are stored.
	base := answering()
	for range 3 {
		base = authorizeWith(t, base, countingLoader(new(int), aRow), allows(true))
	}
	refusing := authorizeWith(t, base, countingLoader(new(int), aRow), allows(false))
	_ = authorizeWith(t, base, countingLoader(new(int), aRow), allows(true))

	resp := runDispatch(t, refusing, `{}`, vJust(stubUser(1, "member", nil)))
	if got := statusOf(t, resp); got != 403 {
		t.Fatalf("the refusing branch answered %d: decorating the same base again replaced its gate", got)
	}
}
