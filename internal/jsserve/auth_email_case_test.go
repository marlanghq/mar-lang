package jsserve

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"mar/internal/runtime"
)

// An app writes an address into its users table as it was typed (here, an
// invite for `Dana@Corp.com`), and sign-in folds what the person types. Signing
// in has to reach that row: on a miss the signup hook runs, and the invited
// account, with whatever role the invite gave it, can never be reached.
func TestAnInvitedAddressWithCapitalsSignsInToTheInvitedRow(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	client := server.Client()

	cfg := runtime.CurrentAuth()
	if _, err := runtime.LookupUserID(*cfg, "nobody@example.com"); err == nil {
		t.Fatal("the users table starts empty")
	}
	db, err := runtime.AuthDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (email) VALUES ('Dana@Corp.com')`); err != nil {
		t.Fatal(err)
	}

	for _, typed := range []string{"Dana@Corp.com", "dana@corp.com"} {
		out := captureStdout(t, func() {
			if resp, body := postJSON(t, client, server.URL+"/_auth/request-code",
				map[string]string{"email": typed}); resp.StatusCode != http.StatusOK {
				t.Fatalf("request-code %q: %d %s", typed, resp.StatusCode, body)
			}
		})
		resp, body := postJSON(t, client, server.URL+"/_auth/verify-code",
			map[string]any{"email": typed, "code": extractSinkCode(t, out)})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("verify-code %q: %d %s", typed, resp.StatusCode, body)
		}
		var user struct {
			ID    int    `json:"id"`
			Email string `json:"email"`
		}
		if err := json.Unmarshal(body, &user); err != nil {
			t.Fatalf("user JSON %s: %v", body, err)
		}
		if user.ID != 1 || user.Email != "Dana@Corp.com" {
			t.Errorf("%q signed in as %+v, want the invited row 1", typed, user)
		}
	}

	var rows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("signing in created a second account: %d rows", rows)
	}
}

// signInAs runs the two-step sign-in for an address and returns the id of the
// row it lands in.
func signInAs(t *testing.T, client *http.Client, url, typed string) int {
	t.Helper()
	out := captureStdout(t, func() {
		if resp, body := postJSON(t, client, url+"/_auth/request-code",
			map[string]string{"email": typed}); resp.StatusCode != http.StatusOK {
			t.Fatalf("request-code %q: %d %s", typed, resp.StatusCode, body)
		}
	})
	resp, body := postJSON(t, client, url+"/_auth/verify-code",
		map[string]any{"email": typed, "code": extractSinkCode(t, out)})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("verify-code %q: %d %s", typed, resp.StatusCode, body)
	}
	var user struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal(body, &user); err != nil {
		t.Fatalf("user JSON %s: %v", body, err)
	}
	return user.ID
}

// An older member changes their own address to a case variant of a newer
// member's, the way any "change email" form would write it. Sign-in folds
// case, so if the write went through, the newer member's next sign-in would
// land in the older member's row, where the older member still holds a
// session and reads whatever is entered. The database refuses the write, as
// it refuses an identical address, and the newer member keeps their own row.
func TestAnOlderAccountCannotCaptureANewerAccountsSignIn(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	client := server.Client()

	if id := signInAs(t, client, server.URL, "eve@x.test"); id != 1 {
		t.Fatalf("eve is row %d, want 1", id)
	}
	if id := signInAs(t, client, server.URL, "victim@x.test"); id != 2 {
		t.Fatalf("the victim is row %d, want 2", id)
	}

	db, err := runtime.AuthDB()
	if err != nil {
		t.Fatal(err)
	}
	for _, takeover := range []string{"victim@x.test", "Victim@x.test", "VICTIM@X.TEST "} {
		_, err := db.Exec(`UPDATE users SET email = ? WHERE id = 1`, takeover)
		if err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed") {
			t.Errorf("eve taking %q: want the unique refusal, got %v", takeover, err)
		}
	}

	if id := signInAs(t, client, server.URL, "victim@x.test"); id != 2 {
		t.Fatalf("the victim signed in to row %d, want their own row 2", id)
	}
}
