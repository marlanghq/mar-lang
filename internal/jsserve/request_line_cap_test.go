package jsserve

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

// A request line is read before any handler runs, so its size is bounded by
// the server, not by a route. One anonymous GET with a 1 MB path used to be
// read whole and handed to every layer, the request log included.
func TestTheServerRefusesARequestLineLongerThanItsHeaderCap(t *testing.T) {
	reached := false
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Close()
	base := "http://" + ln.Addr().String()

	resp, err := http.Get(base + "/" + strings.Repeat("a", 2*MaxHeaderBytes))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("a request line past the cap: status %d, want %d", resp.StatusCode, http.StatusRequestHeaderFieldsTooLarge)
	}
	if reached {
		t.Fatal("the handler ran for a request line past the cap")
	}

	resp, err = http.Get(base + "/" + strings.Repeat("a", MaxHeaderBytes/2))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a request line under the cap: status %d", resp.StatusCode)
	}
}
