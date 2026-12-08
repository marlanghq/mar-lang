package apphost

import (
	"strings"
	"testing"

	"mar/internal/runtime"
)

// Stacked `Auth.requireRole` decorators all apply, like every other gate, so
// two different roles on one service can never both hold. That program has
// one reading, "nobody may call this", and it is not the one its author
// meant, so the boot refuses it.

// requireRoleVia applies `Auth.requireRole` the way a program does, through
// the language builtin.
func requireRoleVia(t *testing.T, role runtime.Value, es runtime.VExposedService) runtime.VExposedService {
	t.Helper()
	fn, ok := runtime.BaseEnv().Lookup("authRequireRole")
	if !ok {
		t.Fatal("Auth.requireRole is not a builtin")
	}
	partial, err := runtime.Apply(fn, role)
	if err != nil {
		t.Fatal(err)
	}
	out, err := runtime.Apply(partial, es)
	if err != nil {
		t.Fatal(err)
	}
	return out.(runtime.VExposedService)
}

func TestTwoDifferentRolesOnOneServiceRefuseTheBoot(t *testing.T) {
	// Every gate has to pass and a user holds one role, so nobody passes
	// both. Keeping only the outer requirement would serve `member` on a
	// route the program also restricts to `admin`.
	auth := &runtime.VAuth{SignInPath: "/sign-in", Role: runtime.VString{V: "role"}}
	admin, member := runtime.VString{V: "admin"}, runtime.VString{V: "member"}
	gated := requireRoleVia(t, member, requireRoleVia(t, admin, svc("POST", "/api/ban")))
	err := CheckWiring([]runtime.VExposedService{gated}, []runtime.VPage{page("/sign-in")}, auth, "")
	if err == nil {
		t.Fatal("two different required roles refuse every request, for everyone")
	}
	for _, want := range []string{"/api/ban", `"admin"`, `"member"`, "Auth.authorize"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message must mention %q, got: %v", want, err)
		}
	}
}

func TestTheSameRoleTwiceIsFine(t *testing.T) {
	auth := &runtime.VAuth{SignInPath: "/sign-in", Role: runtime.VString{V: "role"}}
	admin := runtime.VString{V: "admin"}
	gated := requireRoleVia(t, admin, requireRoleVia(t, admin, svc("POST", "/api/ban")))
	if err := CheckWiring([]runtime.VExposedService{gated}, []runtime.VPage{page("/sign-in")}, auth, ""); err != nil {
		t.Fatalf("asking twice for the same role is redundant, not contradictory: %v", err)
	}
}
