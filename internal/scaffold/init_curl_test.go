package scaffold

import (
	"regexp"
	"strings"
	"testing"
)

// Every curl line a new project shows that writes (a body, or a method other
// than GET) says the body is JSON. The server refuses a write that does not
// (refuseUnsafeWrite in internal/jsserve), and `curl -d` alone sends a form,
// so the first command a new user copies would get 415 json_required.
func TestTheScaffoldsCurlLinesSayJSON(t *testing.T) {
	writes := regexp.MustCompile(`\s(-d|--data\S*|-X\s*(POST|PUT|PATCH|DELETE))\b`)
	kinds := map[string]map[string]string{
		"fullstack":      fullstackFiles("app"),
		"fullstack-auth": fullstackAuthFiles("app"),
		"frontend":       frontendFiles("app"),
		"backend":        backendFiles("app"),
		"minimum":        minimumFiles("app"),
	}
	seen := 0
	for kind, files := range kinds {
		for path, content := range files {
			for i, line := range strings.Split(content, "\n") {
				if !strings.Contains(line, "curl ") || !writes.MatchString(line) {
					continue
				}
				seen++
				if !strings.Contains(line, "Content-Type: application/json") {
					t.Errorf("%s %s:%d writes without saying it is JSON:\n%s", kind, path, i+1, line)
				}
			}
		}
	}
	if seen == 0 {
		t.Fatal("no curl line that writes: the test is looking at nothing")
	}
}
