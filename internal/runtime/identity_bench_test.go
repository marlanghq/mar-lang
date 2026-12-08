package runtime

import (
	"fmt"
	"path/filepath"
	"testing"
)

// BenchmarkSignInLookupAt200kUsers measures LookupUserID, which every
// request-code and verify-code runs, against a users table of 200,000 rows.
// The lookup holds the app's single database connection while it runs, so its
// cost is added to every other request waiting behind it.
//
//	go test ./internal/runtime -run '^$' -bench SignInLookup
func BenchmarkSignInLookupAt200kUsers(b *testing.B) {
	const users = 200_000
	path := filepath.Join(b.TempDir(), "bench.db")
	SetDBPath(path)
	b.Cleanup(func() { SetDBPath("") })
	cfg := VAuth{
		Entity: VEntity{Table: "users", Fields: []EntityField{
			{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
			{Name: "email", SQLType: "TEXT", NotNull: true},
		}},
		Identify: projects("email"),
	}
	ResetAuth()
	b.Cleanup(ResetAuth)
	if err := RegisterAuth(cfg); err != nil {
		b.Fatal(err)
	}
	if _, err := LookupUserID(cfg, "nobody@example.com"); err == nil {
		b.Fatal("the table starts empty")
	}
	db, err := getDB()
	if err != nil {
		b.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	insert, err := tx.Prepare(`INSERT INTO users (email) VALUES (?)`)
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < users; i++ {
		if _, err := insert.Exec(fmt.Sprintf("user%06d@example.com", i)); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n := (i * 7919) % users
		id, err := LookupUserID(cfg, fmt.Sprintf("User%06d@Example.com", n))
		if err != nil || id != int64(n+1) {
			b.Fatalf("user %d: got id %d (%v)", n, id, err)
		}
	}
}
