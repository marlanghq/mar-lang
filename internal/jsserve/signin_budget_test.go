package jsserve

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mar/internal/auth"
	"mar/internal/runtime"
)

// signInDoor is one of the two sign-in doors, as these tests drive it.
type signInDoor struct {
	name        string
	email       string // an address that gets codes at this door
	requestCode string
	verifyCode  string
	codesTable  string
	sendFailed  string // request-code's error when the mail fails
	server      func(t *testing.T) (*httptest.Server, func())
	restart     func() // empties the door's limits kept in memory, as a restart does
}

var signInDoors = []signInDoor{
	{
		name:        "user",
		email:       "victim@x.test",
		requestCode: "/_auth/request-code",
		verifyCode:  "/_auth/verify-code",
		codesTable:  "_mar_auth_codes",
		sendFailed:  "send_failed",
		server:      authTestServer,
		restart: func() {
			ipLimiter = newNetworkLimiter()
		},
	},
	{
		name:        "admin",
		email:       "admin@x.test",
		requestCode: "/_mar/admin/auth/request-code",
		verifyCode:  "/_mar/admin/auth/verify-code",
		codesTable:  "_mar_admin_codes",
		sendFailed:  "send",
		server: func(t *testing.T) (*httptest.Server, func()) {
			return adminTestServer(t, []string{"admin@x.test"})
		},
		restart: func() {
			adminIPLimiter = newNetworkLimiter()
		},
	},
}

// countRows runs a COUNT(*) query on the app's database.
func countRows(t *testing.T, query string, args ...any) int {
	t.Helper()
	db, err := runtime.OpenDB()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An address is sent at most auth.CodesPerHour codes an hour, however many
// networks ask, and the count survives a restart, which empties every limit
// kept in memory. At the user door the rest are refused with 429. At the
// admin door they are answered as a stranger is, 200 with no mail, so the
// answer does not tell who is an admin.
func TestAnAddressCodeBudgetHoldsAcrossNetworksAndRestarts(t *testing.T) {
	for _, door := range signInDoors {
		t.Run(door.name, func(t *testing.T) {
			server, cleanup := door.server(t)
			defer cleanup()

			statuses := map[int]int{}
			out := captureStdout(t, func() {
				for i := range 30 {
					if i == 15 {
						door.restart()
					}
					resp, body := postJSONFrom(t, server, fmt.Sprintf("2001:db8:%x:1::1", i+1),
						door.requestCode, map[string]string{"email": door.email})
					if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusTooManyRequests {
						t.Fatalf("request %d: %d %s", i+1, resp.StatusCode, body)
					}
					statuses[resp.StatusCode]++
				}
			})
			mailed := len(codeRegex.FindAllString(out, -1))
			if mailed != auth.CodesPerHour {
				t.Errorf("30 networks got %d codes mailed to one address, want %d", mailed, auth.CodesPerHour)
			}
			if n := countRows(t, `SELECT COUNT(*) FROM `+door.codesTable); n != auth.CodesPerHour {
				t.Errorf("%d codes stored, want %d", n, auth.CodesPerHour)
			}
			switch door.name {
			case "user":
				if statuses[http.StatusTooManyRequests] != 30-auth.CodesPerHour {
					t.Errorf("answers %v: want %d refusals", statuses, 30-auth.CodesPerHour)
				}
			case "admin":
				if statuses[http.StatusOK] != 30 {
					t.Errorf("answers %v: want 200 every time", statuses)
				}
			}
		})
	}
}

// requestAndCapture asks for a code for email and returns it, read from the
// stdout sink.
func requestAndCapture(t *testing.T, server *httptest.Server, door signInDoor) string {
	t.Helper()
	out := captureStdout(t, func() {
		resp, body := postJSONFrom(t, server, "203.0.113.50", door.requestCode,
			map[string]string{"email": door.email})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request-code: %d %s", resp.StatusCode, body)
		}
	})
	return extractSinkCode(t, out)
}

// otherCode is a 6-digit code other than code.
func otherCode(code string, i int) string {
	c := fmt.Sprintf("%06d", i%1_000_000)
	if c == code {
		c = fmt.Sprintf("%06d", (i+1)%1_000_000)
	}
	return c
}

// Fifty wrong guesses sent at once are compared against the code
// auth.MaxCodeAttempts times, not fifty, and then the code takes no more:
// the right one is refused too.
func TestConcurrentGuessesGetFiveTries(t *testing.T) {
	for _, door := range signInDoors {
		t.Run(door.name, func(t *testing.T) {
			server, cleanup := door.server(t)
			defer cleanup()
			code := requestAndCapture(t, server, door)

			var wg sync.WaitGroup
			for i := range 50 {
				wg.Go(func() {
					resp, _ := postJSONFrom(t, server, "203.0.113.51", door.verifyCode,
						map[string]string{"email": door.email, "code": otherCode(code, i)})
					if resp.StatusCode != http.StatusUnauthorized {
						t.Errorf("wrong guess %d: %d, want 401", i, resp.StatusCode)
					}
				})
			}
			wg.Wait()
			if n := countRows(t, `SELECT attempts FROM `+door.codesTable); n != auth.MaxCodeAttempts {
				t.Errorf("50 concurrent guesses were compared %d times, want %d", n, auth.MaxCodeAttempts)
			}
			resp, body := postJSONFrom(t, server, "203.0.113.50", door.verifyCode,
				map[string]string{"email": door.email, "code": code})
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("the right code after its last guess: %d %s, want 401", resp.StatusCode, body)
			}
		})
	}
}

// holdingSMTP is an SMTP server that hands each message to the test and
// answers its DATA only with the reply the test sends back.
type holdingSMTP struct {
	port     int
	messages chan string
	replies  chan string
}

func startHoldingSMTP(t *testing.T) *holdingSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	h := &holdingSMTP{
		port:     ln.Addr().(*net.TCPAddr).Port,
		messages: make(chan string, 1),
		replies:  make(chan string, 1),
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go h.serve(conn)
		}
	}()
	return h
}

func (h *holdingSMTP) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	reply := func(line string) { _, _ = fmt.Fprintf(conn, "%s\r\n", line) }
	reply("220 test ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			reply("250 test")
		case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"),
			strings.HasPrefix(cmd, "RSET"), strings.HasPrefix(cmd, "NOOP"):
			reply("250 OK")
		case cmd == "DATA":
			reply("354 go ahead")
			var msg strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				msg.WriteString(l)
			}
			h.messages <- msg.String()
			reply(<-h.replies)
		case cmd == "QUIT":
			reply("221 bye")
			return
		default:
			reply("502 not here")
		}
	}
}

// A code is stored only once its mail has gone out. While the mail is on
// the way the code signs no one in, and if the mail fails it never will;
// the address is not charged for it either.
func TestACodeCountsOnlyOnceItsMailIsOut(t *testing.T) {
	for _, door := range signInDoors {
		for _, outcome := range []string{"sent", "failed"} {
			t.Run(door.name+"/"+outcome, func(t *testing.T) {
				server, cleanup := door.server(t)
				defer cleanup()
				smtp := startHoldingSMTP(t)
				SetAuthRuntime(AuthSecret(), auth.SMTPConfig{Host: "127.0.0.1", Port: smtp.port, Password: "x"})
				defer SetAuthRuntime(AuthSecret(), auth.SMTPConfig{AllowStdoutSink: true})

				type answer struct {
					status int
					body   string
				}
				answered := make(chan answer, 1)
				go func() {
					resp, body := postJSONFrom(t, server, "203.0.113.60", door.requestCode,
						map[string]string{"email": door.email})
					answered <- answer{resp.StatusCode, string(body)}
				}()
				var msg string
				select {
				case msg = <-smtp.messages:
				case <-time.After(10 * time.Second):
					t.Fatal("no mail reached the SMTP server")
				}
				_, mailBody, _ := strings.Cut(msg, "\r\n\r\n")
				code := codeRegex.FindString(mailBody)
				if code == "" {
					t.Fatalf("no code in the mail: %q", msg)
				}
				guess := func() int {
					resp, _ := postJSONFrom(t, server, "203.0.113.61", door.verifyCode,
						map[string]string{"email": door.email, "code": code})
					return resp.StatusCode
				}

				if status := guess(); status != http.StatusUnauthorized {
					t.Errorf("the code while its mail is on the way: %d, want 401", status)
				}
				if outcome == "sent" {
					smtp.replies <- "250 OK"
				} else {
					smtp.replies <- "451 try again later"
				}
				got := <-answered
				switch outcome {
				case "sent":
					if got.status != http.StatusOK {
						t.Fatalf("request-code: %d %s", got.status, got.body)
					}
					if status := guess(); status != http.StatusOK {
						t.Errorf("the code once its mail is out: %d, want 200", status)
					}
				case "failed":
					if got.status != http.StatusInternalServerError || !strings.Contains(got.body, door.sendFailed) {
						t.Fatalf("request-code: %d %s, want 500 %s", got.status, got.body, door.sendFailed)
					}
					if status := guess(); status != http.StatusUnauthorized {
						t.Errorf("the code of a mail that failed: %d, want 401", status)
					}
					if n := countRows(t, `SELECT COUNT(*) FROM `+door.codesTable); n != 0 {
						t.Errorf("%d codes stored for a mail that failed", n)
					}
					if n := countRows(t, `SELECT COUNT(*) FROM _mar_code_sends`); n != 0 {
						t.Errorf("the address was charged %d times for a mail that failed", n)
					}
				}
			})
		}
	}
}
