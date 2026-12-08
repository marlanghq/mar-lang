package jsserve

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// postJSONWithKey is postJSONFrom from a client that keeps the sign-in key
// key ("" sends none).
func postJSONWithKey(t *testing.T, server *httptest.Server, addr, key, path string, body any) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, server.URL+path, bytes.NewReader(mustJSON(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", addr)
	if key != "" {
		req.Header.Set(SignInKeyHeader, key)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, b
}

// The owner of an address asks for a code from a client with a key.
// Someone who knows only the address sends wrong guesses, from network
// after network, with no key and with keys of their own. None of them
// reaches the owner's code, so none spends one of its guesses, and the code
// still signs its owner in. At both doors.
func TestOnlyTheClientThatAskedForACodeCanSpendIt(t *testing.T) {
	for _, door := range signInDoors {
		t.Run(door.name, func(t *testing.T) {
			server, cleanup := door.server(t)
			defer cleanup()

			const owner = "owner-key-0123456789abcdefghijklmnopqrstu"
			out := captureStdout(t, func() {
				resp, body := postJSONWithKey(t, server, "203.0.113.50", owner, door.requestCode,
					map[string]string{"email": door.email})
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("request-code: %d %s", resp.StatusCode, body)
				}
			})
			code := extractSinkCode(t, out)

			for i := range 20 {
				for _, key := range []string{"", fmt.Sprintf("attacker-key-%d", i)} {
					resp, body := postJSONWithKey(t, server, fmt.Sprintf("198.51.100.%d", i+1), key, door.verifyCode,
						map[string]string{"email": door.email, "code": otherCode(code, i)})
					if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "invalid_code") {
						t.Fatalf("a stranger's guess %d with key %q: %d %s, want 401 invalid_code", i, key, resp.StatusCode, body)
					}
				}
			}
			if n := countRows(t, `SELECT attempts FROM `+door.codesTable); n != 0 {
				t.Errorf("strangers' guesses took %d of the owner's guesses", n)
			}
			resp, body := postJSONWithKey(t, server, "203.0.113.50", owner, door.verifyCode,
				map[string]string{"email": door.email, "code": code})
			if resp.StatusCode != http.StatusOK {
				t.Errorf("the owner's right code: %d %s, want 200", resp.StatusCode, body)
			}
		})
	}
}
