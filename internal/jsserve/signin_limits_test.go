package jsserve

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mar/internal/auth"
	"mar/internal/ratelimit"
)

// requestCodeFrom posts /_auth/request-code for email as the client at addr.
// The test server's peer is loopback, a trusted proxy by default, so the
// X-Forwarded-For hop is the client, exactly as behind a platform proxy.
func requestCodeFrom(t *testing.T, server *httptest.Server, addr, email string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/_auth/request-code",
		bytes.NewReader(mustJSON(map[string]string{"email": email})))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", addr)
	var status int
	var body []byte
	_ = captureStdout(t, func() {
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		status = resp.StatusCode
	})
	return status, string(body)
}

// The reviewer's repro for S6 (docs/security-review-2026-12-03.md): a client
// over its own limit kept asking for codes for someone else. Every answer
// was 429 and no mail went out, yet each request spent one of the victim's
// three codes an hour, and the victim's own request was then refused for an
// hour. The client's limit is checked first, and an address is charged only
// for a code it is sent.
func TestAClientOverItsLimitCannotSpendSomeoneElsesCodes(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()

	const attacker = "203.0.113.9"
	for i := range 20 {
		if status, body := requestCodeFrom(t, server, attacker, fmt.Sprintf("filler%d@x.test", i)); status != 200 {
			t.Fatalf("filler %d: %d %s", i, status, body)
		}
	}
	for i := range 5 {
		if status, _ := requestCodeFrom(t, server, attacker, "victim@x.test"); status != http.StatusTooManyRequests {
			t.Fatalf("request %d for the victim from a client over its limit: %d, want 429", i+1, status)
		}
	}

	out := captureStdout(t, func() {
		resp, body := postJSONFrom(t, server, "198.51.100.7", "/_auth/request-code",
			map[string]string{"email": "victim@x.test"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("the victim's own request: %d %s", resp.StatusCode, body)
		}
	})
	if !strings.Contains(out, "victim@x.test") || codeRegex.FindString(out) == "" {
		t.Fatalf("no code was mailed to the victim: %q", out)
	}
}

// A request refused after the address's event was recorded gives it back.
// Here the mail cannot be sent: four failures, and the address still has all
// three of its codes for the hour. No code that nobody received is left in
// the table to be guessed at either.
func TestAFailedSendDoesNotSpendTheAddress(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()

	// No SMTP and no stdout sink: auth.Send refuses to deliver.
	SetAuthRuntime("test-secret", auth.SMTPConfig{})
	for i := range 4 {
		status, body := requestCodeFrom(t, server, "203.0.113.9", "carol@x.test")
		if status != http.StatusInternalServerError || !strings.Contains(body, "send_failed") {
			t.Fatalf("send %d: %d %s, want 500 send_failed", i+1, status, body)
		}
	}
	db, err := dbHandle()
	if err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(`SELECT COUNT(*) FROM _mar_auth_codes WHERE email = ?`, "carol@x.test").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d codes nobody received are still stored", left)
	}

	SetAuthRuntime("test-secret", auth.SMTPConfig{AllowStdoutSink: true})
	for i := range 3 {
		if status, body := requestCodeFrom(t, server, "203.0.113.9", "carol@x.test"); status != http.StatusOK {
			t.Fatalf("code %d of 3 once mail works: %d %s", i+1, status, body)
		}
	}
	if status, _ := requestCodeFrom(t, server, "203.0.113.9", "carol@x.test"); status != http.StatusTooManyRequests {
		t.Errorf("a fourth code in the hour: %d, want 429", status)
	}
}

// S2: the addresses of one IPv6 /64 belong to one client, which picks any of
// its 2^64 at will, so they share one budget.
func TestTheAddressesOfOneNetworkShareTheSignInLimit(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()

	allowed := 0
	for i := range 30 {
		addr := fmt.Sprintf("2001:db8:77:1::%x", i+1)
		if status, _ := requestCodeFrom(t, server, addr, fmt.Sprintf("user%d@x.test", i)); status == http.StatusOK {
			allowed++
		}
	}
	if allowed != 20 {
		t.Errorf("%d of 30 addresses in one /64 got a code, want 20", allowed)
	}
	// The next /64 is another client.
	if status, body := requestCodeFrom(t, server, "2001:db8:77:2::1", "next@x.test"); status != http.StatusOK {
		t.Errorf("a client in the next /64: %d %s", status, body)
	}
}

// An address too long for mail to be sent to is refused before it reaches a
// limit or the users table: a key as long as the request body, 10,000 times
// over, is what a full per-address limit would otherwise hold.
func TestAnAddressTooLongToMailIsRefused(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()

	long := strings.Repeat("a", 16_000) + "@x.test"
	status, body := requestCodeFrom(t, server, "203.0.113.20", long)
	if status != http.StatusBadRequest || !strings.Contains(body, "invalid_email") {
		t.Fatalf("a 16 KB address: %d %s, want 400 invalid_email", status, body)
	}
	db, err := dbHandle()
	if err != nil {
		t.Fatal(err)
	}
	var codes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM _mar_auth_codes`).Scan(&codes); err != nil {
		t.Fatal(err)
	}
	if codes != 0 {
		t.Errorf("%d codes stored for an address no mail can reach", codes)
	}
	// The users table is created with its first row.
	var users int
	_ = db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users)
	if users != 0 {
		t.Errorf("%d user rows created for an address no mail can reach", users)
	}
}

// The admin sign-in limit and the gateway count the same way.
func TestTheAdminAndGatewayLimitsCountByNetwork(t *testing.T) {
	t.Run("admin", func(t *testing.T) {
		server, cleanup := adminTestServer(t, []string{"admin@x.com"})
		defer cleanup()
		allowed := 0
		for i := range 25 {
			resp, _ := postJSONFrom(t, server, fmt.Sprintf("2001:db8:88:1:%x::1", i+1),
				"/_mar/admin/auth/request-code", map[string]string{"email": "stranger@x.com"})
			if resp.StatusCode == http.StatusOK {
				allowed++
			}
		}
		if allowed != 20 {
			t.Errorf("%d of 25 addresses in one /64 allowed, want 20", allowed)
		}
	})
	t.Run("gateway", func(t *testing.T) {
		withInstalledLimiter(t, ratelimit.New(ratelimit.Policy{Rate: 0.001, Burst: 1}))
		ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
		hit := func(remote, xff string) int {
			req := httptest.NewRequest(http.MethodGet, "/api/x", nil)
			req.RemoteAddr = remote
			if xff != "" {
				req.Header.Set("X-Forwarded-For", xff)
			}
			rr := httptest.NewRecorder()
			rateLimit(ok)(rr, req)
			return rr.Code
		}
		if code := hit("[2001:db8:99:1::1]:443", ""); code != 200 {
			t.Fatalf("first request: %d", code)
		}
		if code := hit("[2001:db8:99:1::2]:443", ""); code != http.StatusTooManyRequests {
			t.Errorf("another address in the same /64: %d, want 429", code)
		}
		if code := hit("[2001:db8:99:2::1]:443", ""); code != 200 {
			t.Errorf("the next /64: %d, want 200", code)
		}
		// An IPv4 client reached through an IPv4-mapped address is the same
		// client as its plain address.
		if code := hit("10.0.0.1:443", "192.0.2.10"); code != 200 {
			t.Fatalf("first IPv4 request: %d", code)
		}
		if code := hit("10.0.0.1:443", "::ffff:192.0.2.10"); code != http.StatusTooManyRequests {
			t.Errorf("the same IPv4 client, mapped: %d, want 429", code)
		}
	})
}

// postJSONFrom is postJSON as the client at addr (see requestCodeFrom).
func postJSONFrom(t *testing.T, server *httptest.Server, addr, path string, body any) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, server.URL+path, bytes.NewReader(mustJSON(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", addr)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, b
}
