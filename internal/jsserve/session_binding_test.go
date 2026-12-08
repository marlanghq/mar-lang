package jsserve

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"mar/internal/auth"
	"mar/internal/runtime"
)

// A session names a row by its id, and an id is not a user's for good. These
// change what the id points at after the session was minted, and the
// token minted before must stop answering for it.

// signInWithToken runs the two-step sign-in for an address and returns the
// row it lands in and the session token a native client would keep.
func signInWithToken(t *testing.T, client *http.Client, url, email string) (int, string) {
	t.Helper()
	out := captureStdout(t, func() {
		if resp, body := postJSON(t, client, url+"/_auth/request-code",
			map[string]string{"email": email}); resp.StatusCode != http.StatusOK {
			t.Fatalf("request-code %q: %d %s", email, resp.StatusCode, body)
		}
	})
	resp, body := postJSON(t, client, url+"/_auth/verify-code",
		map[string]any{"email": email, "code": extractSinkCode(t, out)})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("verify-code %q: %d %s", email, resp.StatusCode, body)
	}
	var user struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal(body, &user); err != nil {
		t.Fatalf("user JSON %s: %v", body, err)
	}
	tok := resp.Header.Get(bearerTokenHeader)
	if tok == "" {
		t.Fatal("verify-code sent no token")
	}
	return user.ID, tok
}

// whoamiAs is GET /_auth/whoami with a token, the answer trimmed.
func whoamiAs(t *testing.T, client *http.Client, url, tok string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url+"/_auth/whoami", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("whoami: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return strings.TrimSpace(string(body))
}

func sessionCount(t *testing.T) int {
	t.Helper()
	db, err := dbHandle()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM _mar_auth_sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The Auth entity moves to another table, which the migrator creates empty,
// so its ids count from 1. Alice's token named row 1 of `users`; row 1 of
// `members` is Bob.
func TestATokenDoesNotFollowItsIdIntoANewAuthTable(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	client := server.Client()

	id, alice := signInWithToken(t, client, server.URL, "alice@example.com")
	if id != 1 {
		t.Fatalf("alice is row %d, want 1", id)
	}
	if got := whoamiAs(t, client, server.URL, alice); !strings.Contains(got, `"alice@example.com"`) {
		t.Fatalf("alice's own token reads %s", got)
	}

	// What a reload of the edited program does: the configuration in force
	// is cleared and the edited one registered.
	moved := *runtime.CurrentAuth()
	moved.Entity.Table = "members"
	runtime.ResetAuth()
	if err := runtime.RegisterAuth(moved); err != nil {
		t.Fatal(err)
	}

	bobID, bob := signInWithToken(t, client, server.URL, "bob@example.com")
	if bobID != 1 {
		t.Fatalf("bob is row %d of members, want 1", bobID)
	}
	if got := whoamiAs(t, client, server.URL, alice); got != "null" {
		t.Errorf("alice's token, after the Auth table moved, reads %s; want null", got)
	}
	if got := whoamiAs(t, client, server.URL, bob); !strings.Contains(got, `"bob@example.com"`) {
		t.Errorf("bob's own token reads %s", got)
	}
	// Alice's session is gone, not just refused; Bob's stays.
	if n := sessionCount(t); n != 1 {
		t.Errorf("%d sessions left, want bob's alone", n)
	}
}

// Alice's row is deleted and another row takes its id, as it does after a
// table rebuild that resets the id counter.
func TestATokenDoesNotFollowItsIdToTheNextRowThatTakesIt(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	client := server.Client()

	id, alice := signInWithToken(t, client, server.URL, "alice@example.com")
	db, err := runtime.AuthDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM users WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (id, email) VALUES (?, 'bob@example.com')`, id); err != nil {
		t.Fatal(err)
	}
	if got := whoamiAs(t, client, server.URL, alice); got != "null" {
		t.Errorf("alice's token, after bob took row %d, reads %s; want null", id, got)
	}
	if n := sessionCount(t); n != 0 {
		t.Errorf("%d sessions left; the refused one is deleted", n)
	}
}

// The row keeps its id and the app changes its address. Sign-in compares
// addresses folded, so a change of case or surrounding spaces is the same
// address; any other change ends the sessions minted for the address it
// replaced.
func TestATokenEndsWhenItsRowsAddressChanges(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	client := server.Client()

	id, alice := signInWithToken(t, client, server.URL, "alice@example.com")
	db, err := runtime.AuthDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET email = ' Alice@Example.COM ' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if got := whoamiAs(t, client, server.URL, alice); !strings.Contains(got, `"id":1`) {
		t.Errorf("after a change of case, alice's token reads %s; want her row", got)
	}
	if _, err := db.Exec(`UPDATE users SET email = 'mallory@example.com' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if got := whoamiAs(t, client, server.URL, alice); got != "null" {
		t.Errorf("after the address changed, alice's token reads %s; want null", got)
	}
}

// A session that names no table or address, as one minted before sessions
// were bound, is never honored.
func TestASessionWithoutItsTableAndAddressIsNotHonored(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	client := server.Client()

	id, _ := signInWithToken(t, client, server.URL, "alice@example.com")
	db, err := dbHandle()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.Exec(
		`INSERT INTO _mar_auth_sessions (token_hash, user_id, expires_at, created_at, last_used_at) VALUES (?, ?, ?, ?, ?)`,
		auth.Hash(AuthSecret(), "unbound"), id, now+3600, now, now,
	); err != nil {
		t.Fatal(err)
	}
	if got := whoamiAs(t, client, server.URL, "unbound"); got != "null" {
		t.Errorf("an unbound session reads %s; want null", got)
	}
}
