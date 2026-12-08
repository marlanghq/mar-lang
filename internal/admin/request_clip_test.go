package admin

import (
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"
)

// The log keeps a bounded copy of what a request sent. A 1 MB path stored
// whole, 200 entries deep, held hundreds of MB, and the sanitizer ran over
// every byte of it.
func TestTheRequestLogKeepsABoundedCopyOfThePath(t *testing.T) {
	log := NewRequestLogger(10)
	path := "/" + strings.Repeat("é", 300_000)
	method := strings.Repeat("G", 4096)
	log.Record(RequestLog{Method: method, Path: path})
	got := log.Snapshot()[0]
	if len(got.Path) > maxLoggedBytes+len("...") || len(got.Method) > maxLoggedBytes+len("...") {
		t.Fatalf("kept %d bytes of path and %d of method, want at most %d", len(got.Path), len(got.Method), maxLoggedBytes+3)
	}
	if !utf8.ValidString(got.Path) || !strings.HasSuffix(got.Path, "...") {
		t.Fatalf("the cut must fall between characters and show: %q", got.Path[len(got.Path)-8:])
	}
	if unsafe.StringData(got.Path) == unsafe.StringData(path) || unsafe.StringData(got.Method) == unsafe.StringData(method) {
		t.Fatal("the entry shares memory with the request, which keeps the whole request line alive")
	}

	log.Record(RequestLog{Method: "GET", Path: "/notes/7"})
	if got := log.Snapshot()[0]; got.Path != "/notes/7" || got.Method != "GET" {
		t.Fatalf("a short request is logged as sent: %+v", got)
	}
}
