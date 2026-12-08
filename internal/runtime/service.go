package runtime

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"mar/internal/ast"
)

// VService is the typed RPC contract. `Service.declare VERB "path"`
// produces one with no handler; `Service.implement` and `Auth.protect`
// produce VExposedService values whose embedded Service has Handler set
// (and RequiresUser flagged in the auth case).
//
// Verb / Path are the HTTP verb and URL pattern the contract was
// declared with. The server mounts the service there; the browser's
// Service.call hits the same verb and path. The path may carry typed
// `{name:Type}` params (parsed with the same machinery as frontend
// routes), which the handler receives merged into its request.
//
// OriginModule / OriginName are stamped by the project loader (see
// internal/project/project.go) when the contract is bound at the top
// level. They identify the contract for diagnostics; the URL comes from
// Path, not from the binding name.
type VService struct {
	Handler      Value // nil on a bare contract; set by implement/protect
	Verb         string
	Path         string
	OriginModule string
	OriginName   string

	// RequiresUser is set by Auth.protect. When true, the dispatcher
	// validates the session cookie and currying-applies the loaded User
	// as the second positional argument before invoking the handler. A
	// missing/expired session returns 401 without touching the handler.
	RequiresUser bool

	// Authorization gates, added by the Auth.requireRole / Auth.authorize /
	// Auth.requireOwner decorators (see docs/auth.md section 6.3). Every
	// decorator adds a gate and none replaces another, so stacked
	// decorators all apply and the handler runs only when every gate
	// passes. Both lists are empty on a service nothing decorated.
	//
	// RequireRoles holds, per Auth.requireRole, a value the user's role
	// must equal. The dispatcher fetches the user's role via
	// CurrentAuth().Role and compares structurally with equalValues.
	// Mismatch → 403.
	//
	// ResourceGates holds one gate per Auth.authorize / Auth.requireOwner,
	// in the order the decorators were applied.
	RequireRoles  []Value
	ResourceGates []ResourceGate

	// InputShape is the declared request type, reduced to what checking a
	// decoded JSON value needs. It is stamped by the project loader (which
	// can see both the checker's types and this package) rather than derived
	// here, because types are erased at this boundary: see wire.go and
	// ADR 0016. Nil means "not stamped", and then nothing is checked: the
	// admin panel and the tests build services by hand.
	InputShape *WireShape
}

// ResourceGate is one Auth.authorize or Auth.requireOwner.
//
// Load is `input -> User -> Task (Maybe resource)`. The dispatcher runs
// it before invoking the handler. Nothing → 404; Just resource → fed to
// Policy.
//
// Policy is `input -> User -> resource -> Bool`. False → 403.
type ResourceGate struct {
	Load   Value
	Policy Value
}

// HasGates reports whether any authorization decorator was applied.
func (s VService) HasGates() bool {
	return len(s.RequireRoles) > 0 || len(s.ResourceGates) > 0
}

// withRoleGate and withResourceGate return the service with one more gate.
// The result gets a slice of its own: one service value may be decorated in
// two ways (`base |> Auth.authorize a p` and `base |> Auth.requireOwner b s`
// side by side), and appending into a backing array the two share would let
// the second decoration overwrite the gate the first one added.
func (s VService) withRoleGate(role Value) VService {
	s.RequireRoles = append(slices.Clip(s.RequireRoles), role)
	return s
}

func (s VService) withResourceGate(g ResourceGate) VService {
	s.ResourceGates = append(slices.Clip(s.ResourceGates), g)
	return s
}

func (VService) isValue() {}
func (s VService) Display() string {
	if s.OriginName != "" {
		return "<service:" + s.OriginName + ">"
	}
	return "<service>"
}

// VExposedService is the type-erased form. Lists of services with
// different Req/Resp share this type.
type VExposedService struct {
	Service VService
}

func (VExposedService) isValue() {}
func (e VExposedService) Display() string {
	return "<exposed:" + e.Service.OriginName + ">"
}

// serviceBuiltins exposes the contract / implement / call surface.
//
//	Service.declare   : Method -> String -> Service req resp
//	Service.implement : Service req resp -> (req -> Effect resp) -> ExposedService
//	Service.call      : Service req resp -> req -> (Result Service.Error resp -> msg) -> Cmd msg
//
// Service.declare records the verb and path on the contract. Service.call
// on the Go side errors out: the server dispatches locally; the JS
// runtime re-implements call with fetch.
func serviceBuiltins() map[string]Value {
	return map[string]Value{
		"serviceDeclare": nativeFn(2, func(args []Value) (Value, error) {
			verb, ok := args[0].(VCtor)
			if !ok {
				return nil, fmt.Errorf("Service.declare: expected an HTTP method (got %T)", args[0])
			}
			path, ok := args[1].(VString)
			if !ok {
				return nil, fmt.Errorf("Service.declare: expected a path String (got %T)", args[1])
			}
			return VService{Verb: verb.Tag, Path: path.V}, nil
		}),

		"serviceImplement": nativeFn(2, func(args []Value) (Value, error) {
			contract, ok := args[0].(VService)
			if !ok {
				return nil, fmt.Errorf("Service.implement: expected Service contract (got %T)", args[0])
			}
			handler := args[1]
			contract.Handler = handler
			return VExposedService{Service: contract}, nil
		}),

		// Arity 3, matching `Service.call`'s type and the browser runtime.
		// It was 4, so applying it the way a program has to — service,
		// request, message constructor — left a partially applied FUNCTION
		// sitting where the type says `Cmd msg`, and the message below (the
		// whole reason this stub exists) could never be reached.
		"serviceCall": nativeFn(3, func(args []Value) (Value, error) {
			return VEffect{
				Tag: "serviceCall",
				Run: func() (Value, error) {
					return nil, fmt.Errorf("Service.call is only available in the browser runtime")
				},
			}, nil
		}),
	}
}

// ExposedServiceToRoute turns a service-list element (VExposedService)
// into the internal Route record the dispatcher consumes: the declared
// verb and path pattern, plus a handler that reconstructs the typed
// request from the URL path params, the query string (GET / DELETE) or
// the JSON body (POST / PUT / PATCH), calls the user's handler, and
// JSON-encodes the result.
//
// Errors at any stage become 4xx/5xx without crashing the server.
//
// When the service was created via `Auth.protect`, the wrapped handler
// additionally pulls the current User from the dispatcher's per-request
// context (set up by jsserve before calling Apply) and curries it in as
// the second argument. A missing/expired session short-circuits with 401
// before any user code runs.
func ExposedServiceToRoute(es VExposedService) Value {
	svc := es.Service
	// Defense in depth (security-audit-2026-07-15.md #1): any authorization
	// gate is meaningless without an authenticated user, so treat the
	// presence of a role/resource/policy gate as implying RequiresUser. Even
	// if a decorator ever forgot to set it, a gated service can never serve
	// public through this path.
	if svc.HasGates() {
		svc.RequiresUser = true
	}
	wrapped := VFn{
		Arity: 1,
		Native: func(args []Value) (Value, error) {
			req, ok := args[0].(VRecord)
			if !ok {
				return nil, fmt.Errorf("Service handler: request is not a record")
			}
			return VEffect{
				Tag: "serviceHandler",
				Run: func() (Value, error) {
					// A protected service answers a caller with no session
					// 401 before it decodes or checks any of the request,
					// whose body the server has only received. A 422
					// names the fields of the declared request type, or the
					// path pattern, so answering one to a caller who has
					// not signed in hands out the shape of every protected
					// endpoint to anyone who can reach it. Whether the
					// request is well formed is none of an unauthenticated
					// caller's business.
					var userVal Value
					if svc.RequiresUser {
						user, ok := req.Fields["__user"]
						if !ok || isNoneCtor(user) {
							return makeResp(401, "not authenticated"), nil
						}
						justUser, ok := user.(VCtor)
						if !ok || justUser.Tag != "Just" || len(justUser.Args) != 1 {
							return makeResp(401, "not authenticated"), nil
						}
						userVal = justUser.Args[0]
					}
					reqPath := stringField(req, "path")
					query := stringField(req, "query")
					body := stringField(req, "body")
					input, err := assembleServiceInput(svc, reqPath, query, body)
					if errors.Is(err, errPathNotMatched) {
						return makeResp(404, "not found"), nil
					}
					if err != nil {
						return makeResp(422, fmt.Sprintf("invalid request: %v", err)), nil
					}
					// The one value in the program the type system did not
					// produce. Everything downstream was checked assuming it
					// is a `req`, so it has to be made one here or the
					// mismatch surfaces as a 500 from inside a builtin.
					if svc.InputShape != nil {
						// A body with nothing to assemble arrives as VUnit;
						// against a record that is the `{}` it came from.
						input = EmptyBodyAsRecord(input, *svc.InputShape)
						if err := CheckWire(input, *svc.InputShape); err != nil {
							return makeResp(422, fmt.Sprintf("invalid request: %v", err)), nil
						}
						// Accepting a value means producing the value that
						// was accepted: a JSON 3 for a Decimal field is
						// legal, and has to reach the handler as a Decimal.
						input = CoerceWire(input, *svc.InputShape)
					}
					handler := svc.Handler
					if svc.RequiresUser {
						// Role gates (Auth.requireRole) run first, wherever
						// they were written: they need no I/O, and a refusal
						// says nothing about which rows exist, so a caller
						// without the role cannot probe ids by telling a 404
						// from a 403. Every one must pass. Mismatch → 403.
						for _, role := range svc.RequireRoles {
							if resp, ok := checkRoleGate(role, userVal); !ok {
								return resp, nil
							}
						}

						// Resource gates (Auth.authorize / Auth.requireOwner),
						// in the order the decorators were written. Each runs
						// its own loader once, even when two gates share a
						// loader: Nothing → 404, policy False → 403. The first
						// refusal is the answer, and the gates after it do
						// not run.
						for _, gate := range svc.ResourceGates {
							if resp, ok := checkABACGate(gate.Load, gate.Policy, input, userVal); !ok {
								return resp, nil
							}
						}

						// Curry: handler(input)(user).
						partial, err := Apply(handler, input)
						if err != nil {
							return serverErrorResponse(err), nil
						}
						eff, err := Apply(partial, userVal)
						if err != nil {
							return serverErrorResponse(err), nil
						}
						return runHandlerEffect(eff)
					}
					eff, err := Apply(handler, input)
					if err != nil {
						return serverErrorResponse(err), nil
					}
					return runHandlerEffect(eff)
				},
			}, nil
		},
	}
	return VRecord{
		Fields: map[string]Value{
			"method":       VString{V: svc.Verb},
			"path":         VString{V: svc.Path},
			"handler":      wrapped,
			"requiresUser": VBool{V: svc.RequiresUser},
		},
		Order: []string{"method", "path", "handler", "requiresUser"},
	}
}

// stringField reads a String field off a request record, "" when absent.
func stringField(rec VRecord, name string) string {
	if s, ok := rec.Fields[name].(VString); ok {
		return s.V
	}
	return ""
}

// payloadName says where the duplicate came from, so the 422 tells the
// caller which half of their request to edit rather than making them guess.
func payloadName(verb string) string {
	if ast.BodilessVerb(verb) {
		return "query string"
	}
	return "request body"
}

// errPathNotMatched is a request path the service's own pattern does not
// match. The dispatcher only hands a service a path that MatchPath accepted,
// with the same MatchURL, so this is a route asked about a URL that is not
// one of its own, and the answer to that is "not found", as for any URL no
// route matches. A 422 is for a route that matched and whose query or body
// does not decode.
var errPathNotMatched = errors.New("the path does not match the service's pattern")

// assembleServiceInput reconstructs a service handler's typed request
// value from the wire. reqPath is the path still percent-encoded, as
// MatchURL reads it. Typed `{name:Type}` path params come from the URL
// path; the remaining fields come from the query string (`q` JSON param,
// for GET / DELETE) or the JSON body (POST / PUT / PATCH). An empty result
// is Unit, so a `Service () resp` handler receives `()`.
func assembleServiceInput(svc VService, reqPath, query, body string) (Value, error) {
	fields := map[string]Value{}
	order := []string{}
	// Names the URL itself supplied. A path segment is the one part of a
	// request the SERVER matched on: routing chose this handler because the
	// URL had this shape. Everything else in the request is whatever the
	// caller decided to send. See ADR 0032.
	fromPath := map[string]bool{}
	merge := func(v Value) {
		rec, ok := v.(VRecord)
		if !ok {
			return
		}
		for _, k := range rec.Order {
			if _, seen := fields[k]; !seen {
				order = append(order, k)
			}
			fields[k] = rec.Fields[k]
		}
	}

	// mergeBody is the query/body pass. It refuses to write over a name the
	// path already supplied, rather than letting the last writer win — which
	// used to be the caller, so `PUT /notes/1` with `{"id":2}` in the body
	// read and wrote note 2 while every log recorded note 1.
	//
	// It rejects instead of ignoring, because no Mar client can produce this
	// collision: both buildServiceRequest implementations spend the value on
	// the URL and drop it from the payload (internal/jsserve/runtime.js and
	// internal/iosbundle/template/Sources/MarBuiltins.swift). A request that
	// carries the name twice was hand-made, so saying so is more useful than
	// silently picking a winner — and it keeps the invariant total: if a
	// request was accepted, the URL is the only place the resource was named.
	mergeBody := func(v Value) error {
		rec, ok := v.(VRecord)
		if !ok {
			merge(v)
			return nil
		}
		for _, k := range rec.Order {
			if fromPath[k] {
				return fmt.Errorf("%q is a path parameter and is already in the URL; remove it from the %s", k, payloadName(svc.Verb))
			}
		}
		merge(v)
		return nil
	}

	if strings.Contains(svc.Path, "{") {
		vpath, err := ParsePathPattern(svc.Path)
		if err != nil {
			return nil, err
		}
		matched := vpath.MatchURL(reqPath)
		if matched == nil {
			return nil, errPathNotMatched
		}
		merge(matched)
		if rec, ok := matched.(VRecord); ok {
			for _, k := range rec.Order {
				fromPath[k] = true
			}
		}
	}

	if ast.BodilessVerb(svc.Verb) {
		// The request is a record or (), so `q` carries the record's
		// fields as one JSON object (typecheck refuses any other request
		// type on these verbs).
		q, err := queryValue(query)
		if err != nil {
			return nil, err
		}
		if q != "" {
			// Read against the declared type, here and for a body: what the
			// type does not declare is checked to be JSON and never built
			// (readJSON), so a sender cannot make the server hold what it
			// is about to drop.
			v, err := decodeJSONAs(q, svc.InputShape)
			if err != nil {
				return nil, err
			}
			if _, ok := v.(VRecord); !ok {
				return nil, fmt.Errorf("the `q` query parameter should be an object of the request's fields")
			}
			if err := mergeBody(v); err != nil {
				return nil, err
			}
		}
	} else {
		trimmed := strings.TrimSpace(body)
		if trimmed != "" && trimmed != "null" {
			v, err := decodeJSONAs(body, svc.InputShape)
			if err != nil {
				return nil, err
			}
			_, isRecord := v.(VRecord)
			switch {
			case isRecord:
				if err := mergeBody(v); err != nil {
					return nil, err
				}
			case len(order) == 0:
				// A body that is not a record, with no path params, is the
				// request value itself.
				return v, nil
			default:
				// Path params make the request a record, whose other fields
				// the body has to carry.
				return nil, fmt.Errorf("the request body should be an object of the request's fields")
			}
		}
	}

	if len(order) == 0 {
		return VUnit{}, nil
	}
	return VRecord{Fields: fields, Order: order}, nil
}

// queryValue pulls the single `q` parameter (a JSON blob of the non-path
// request fields) out of a raw query string. A query that does not parse is
// an error, not an empty one.
func queryValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	vals, err := url.ParseQuery(raw)
	if err != nil {
		return "", fmt.Errorf("the query string does not parse: %v", err)
	}
	return vals.Get("q"), nil
}

// makeResp builds a Response record { status, body }. Every place a
// response is constructed goes through it.
func makeResp(status int, body string) Value {
	return VRecord{
		Fields: map[string]Value{
			"status": VInt{V: int64(status)},
			"body":   VString{V: body},
		},
		Order: []string{"status", "body"},
	}
}

// serverErrorResponse maps a handler-side failure to a 500 Response
// without leaking server internals. A user-authored Effect.fail value
// carries an intentional app-level message and is surfaced as-is; any
// other error is logged server-side and the client gets a generic body,
// so SQL text, Go type names, and file paths never reach the wire.
func serverErrorResponse(err error) Value {
	if ee, ok := err.(effectError); ok {
		if s, ok := ee.value.(VString); ok {
			return makeResp(500, s.V)
		}
		return makeResp(500, ee.value.Display())
	}
	fmt.Fprintf(os.Stderr, "[mar] handler error: %v\n", err)
	return makeResp(500, "internal server error")
}

// checkRoleGate applies the registered role getter (from Auth.config)
// to the loaded user, then compares the result against the required
// role with structural equality. Returns (response, false) on
// rejection or misconfiguration; (nil, true) when the gate passes.
func checkRoleGate(required, user Value) (Value, bool) {
	cfg := CurrentAuth()
	if cfg == nil || cfg.Role == nil {
		return makeResp(500, "Auth.requireRole used but Auth.config has no `role` field"), false
	}
	userRole, err := Apply(cfg.Role, user)
	if err != nil {
		return serverErrorResponse(fmt.Errorf("role getter failed: %w", err)), false
	}
	if !equalValues(userRole, required) {
		return makeResp(403, "forbidden"), false
	}
	return nil, true
}

// checkABACGate runs the resource loader and policy. On Nothing the
// resource didn't exist (404). On Just resource, applies the policy;
// False rejects (403). True or no policy attached passes through.
func checkABACGate(loader, policy Value, input, user Value) (Value, bool) {
	loaderPartial, err := Apply(loader, input)
	if err != nil {
		return serverErrorResponse(fmt.Errorf("authorize loader failed: %w", err)), false
	}
	loadEff, err := Apply(loaderPartial, user)
	if err != nil {
		return serverErrorResponse(fmt.Errorf("authorize loader failed: %w", err)), false
	}
	veff, ok := loadEff.(VEffect)
	if !ok {
		return makeResp(500, "authorize loader did not return an Effect"), false
	}
	loaded, err := veff.Run()
	if err != nil {
		return serverErrorResponse(fmt.Errorf("authorize loader failed: %w", err)), false
	}
	maybeCtor, ok := loaded.(VCtor)
	if !ok {
		return makeResp(500, "authorize loader did not return a Maybe"), false
	}
	if maybeCtor.Tag == "Nothing" {
		return makeResp(404, "not found"), false
	}
	if maybeCtor.Tag != "Just" || len(maybeCtor.Args) != 1 {
		return makeResp(500, "authorize loader returned malformed Maybe"), false
	}
	resource := maybeCtor.Args[0]
	if policy == nil {
		return nil, true
	}
	// policy(input)(user)(resource)
	p1, err := Apply(policy, input)
	if err != nil {
		return serverErrorResponse(fmt.Errorf("authorize policy failed: %w", err)), false
	}
	p2, err := Apply(p1, user)
	if err != nil {
		return serverErrorResponse(fmt.Errorf("authorize policy failed: %w", err)), false
	}
	verdict, err := Apply(p2, resource)
	if err != nil {
		return serverErrorResponse(fmt.Errorf("authorize policy failed: %w", err)), false
	}
	pass, ok := verdict.(VBool)
	if !ok {
		return makeResp(500, "authorize policy did not return a Bool"), false
	}
	if !pass.V {
		return makeResp(403, "forbidden"), false
	}
	return nil, true
}

// runHandlerEffect runs the Effect returned by a Service handler and
// shapes a Response from its result. Pulled out so both the auth and
// non-auth paths share it.
func runHandlerEffect(eff Value) (Value, error) {
	veff, ok := eff.(VEffect)
	if !ok {
		return serverErrorResponse(fmt.Errorf("Service handler did not produce an Effect (got %T)", eff)), nil
	}
	out, err := veff.Run()
	if err != nil {
		return serverErrorResponse(err), nil
	}
	body, err := encodeValue(out)
	if err != nil {
		return serverErrorResponse(err), nil
	}
	return makeResp(200, body), nil
}

// isNoneCtor returns true if v is the Maybe constructor Nothing. Used
// by the auth wrapper to detect "no user attached" without importing
// the Maybe type from elsewhere.
func isNoneCtor(v Value) bool {
	c, ok := v.(VCtor)
	return ok && c.Tag == "Nothing"
}
