package jsserve

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mar/internal/admin"
	"mar/internal/auth"
	"mar/internal/runtime"
)

// Security audit 2026-07-15, finding #6.
//
// The hole: the admin panel mounts on any project with a session secret
// and a database: NO Auth.config required. An admin-only project could
// therefore boot with no SMTP at all, and every admin sign-in printed a
// valid one-time code to stdout, which in production is the log stream.
//
// guardMailSink turns that silent degradation into a refused boot.

func withAuthState(t *testing.T, secret string, cfg auth.SMTPConfig, dbPath string) {
	t.Helper()
	prevCfg, prevSecret := SMTP(), AuthSecret()
	prevDB := runtime.CurrentDBPath()
	t.Cleanup(func() {
		SetAuthRuntime(prevSecret, prevCfg)
		runtime.SetDBPath(prevDB)
	})
	SetAuthRuntime(secret, cfg)
	runtime.SetDBPath(dbPath)
}

// adminDatabase makes a database the way a binary's boot leaves it: the
// admin tables exist and _mar_admins holds exactly `admins`, the list
// mar.json gave. Returns its path.
func adminDatabase(t *testing.T, admins ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "guard.db")
	prevDB := runtime.CurrentDBPath()
	t.Cleanup(func() { runtime.SetDBPath(prevDB) })
	runtime.SetDBPath(path)
	db, err := runtime.OpenDB()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if _, _, err := admin.Boot(db, admins, time.Now().UnixMilli()); err != nil {
		t.Fatalf("admin boot: %v", err)
	}
	return path
}

// The motivating case: admin panel reachable (secret + db) with an admin
// to email, no SMTP, no dev sink: an admin-only Fly deploy with no `mail`
// block.
func TestGuardMailSinkRefusesAdminOnlyWithoutSMTP(t *testing.T) {
	withAuthState(t, "a-secret-long-enough-for-the-panel", auth.SMTPConfig{},
		adminDatabase(t, "ops@example.com"))

	err := guardMailSink()
	if err == nil {
		t.Fatal("expected a refusal: the admin panel would print sign-in codes to stdout")
	}
	if !strings.Contains(err.Error(), "admin panel") {
		t.Errorf("the message should name the surface that sends mail, got: %v", err)
	}
	if !strings.Contains(err.Error(), "mar dev") {
		t.Errorf("the message should point at the supported way to run without SMTP, got: %v", err)
	}
}

// `mar dev` opts into the sink, so the same configuration must boot.
func TestGuardMailSinkAllowsDevSink(t *testing.T) {
	withAuthState(t, "a-secret-long-enough-for-the-panel",
		auth.SMTPConfig{AllowStdoutSink: true}, adminDatabase(t, "ops@example.com"))

	if err := guardMailSink(); err != nil {
		t.Fatalf("mar dev must still boot without SMTP, got: %v", err)
	}
}

// Properly configured SMTP boots, obviously.
func TestGuardMailSinkAllowsCompleteSMTP(t *testing.T) {
	withAuthState(t, "a-secret-long-enough-for-the-panel",
		auth.SMTPConfig{Host: "smtp.example.com", Port: 587, Password: "hunter2"},
		adminDatabase(t, "ops@example.com"))

	if err := guardMailSink(); err != nil {
		t.Fatalf("complete SMTP must boot, got: %v", err)
	}
}

// Half-configured SMTP (host, no password) cannot authenticate against
// any provider, so Send would fall back to the sink. The guard has to
// treat it as unusable, not as "configured": otherwise this deploy
// boots and leaks. This is the case a naive `Host == ""` check misses.
func TestGuardMailSinkRefusesHostWithoutPassword(t *testing.T) {
	withAuthState(t, "a-secret-long-enough-for-the-panel",
		auth.SMTPConfig{Host: "smtp.example.com", Port: 587},
		adminDatabase(t, "ops@example.com"))

	if err := guardMailSink(); err == nil {
		t.Fatal("host without password cannot deliver; guard must refuse")
	}
}

// A project with nothing that sends mail is unaffected: no secret means
// neither user auth nor the admin panel mounts. A frontend-only game
// must not be dragged into an SMTP requirement it has no use for.
func TestGuardMailSinkIgnoresProjectsThatSendNoMail(t *testing.T) {
	withAuthState(t, "", auth.SMTPConfig{}, "")

	if err := guardMailSink(); err != nil {
		t.Fatalf("a project with no auth and no admin panel must boot, got: %v", err)
	}
}

// An app whose admin panel has no admin, and that never called Auth.config,
// has no code to email: request-code sends only to an address in
// _mar_admins, and that table is empty. docs/admin-panel.md 4.2: boot
// proceeds normally. This is what `mar init`'s backend scaffold is, built
// and run with no `mail` block, and it has to start.
func TestAnAppWithNoAdminsAndNoSignInBootsWithoutSMTP(t *testing.T) {
	withAuthState(t, "a-secret-long-enough-for-the-panel", auth.SMTPConfig{},
		adminDatabase(t))

	if err := guardMailSink(); err != nil {
		t.Fatalf("nothing in this app sends a code, so nothing needs SMTP: %v", err)
	}
	if _, err := newServerHandler(&LiveProgram{}, nil); err != nil {
		t.Fatalf("the server must build its routes: %v", err)
	}
}

// The other half of the pair. `guardMailSink` refuses a boot that COULD send
// codes with no SMTP behind it; `maybeVerifySMTP` refuses one whose SMTP is
// fully configured and does not answer. Between them, a deploy that can send
// codes either has working mail or does not start.
//
// The second had no test. Its wrapper is two lines, and the line that matters
// is the one that does NOT return early: once the config is complete, the
// connection is attempted, and a host that cannot be reached stops the deploy
// instead of failing on the first sign-in — hours later, for a user.
func TestSMTPThatDoesNotAnswerStopsTheBoot(t *testing.T) {
	t.Run("nothing configured is not an error", func(t *testing.T) {
		withAuthState(t, "s", auth.SMTPConfig{}, "")
		if err := maybeVerifySMTP(); err != nil {
			t.Fatalf("an app with no mail has nothing to verify: %v", err)
		}
	})

	t.Run("a complete config that cannot be reached", func(t *testing.T) {
		// Port 1 on loopback: reserved, and nothing listens there.
		withAuthState(t, "s", auth.SMTPConfig{
			Host:     "127.0.0.1",
			Port:     1,
			Username: "u",
			Password: "p",
		}, "")
		err := maybeVerifySMTP()
		if err == nil {
			t.Fatal("the deploy would start and fail on the first sign-in instead")
		}
		if !strings.Contains(strings.ToLower(err.Error()), "smtp") &&
			!strings.Contains(err.Error(), "127.0.0.1") {
			t.Fatalf("the error should say what could not be reached: %v", err)
		}
	})
}

// The SMTP connection check covers every surface that sends, not only user
// sign-in. An admin-only app (admins listed, no Auth.config) emails its
// admins their codes through the same SMTP, so a mail block that cannot
// connect stops its boot too. With no admin to email, the same unreachable
// block is never used, and the app starts.
func TestTheAdminPanelsSMTPIsCheckedAtBoot(t *testing.T) {
	unreachable := auth.SMTPConfig{
		Host:     "127.0.0.1",
		Port:     1, // reserved, and nothing listens there
		Username: "u",
		Password: "p",
	}

	t.Run("with an admin to email", func(t *testing.T) {
		withAuthState(t, "a-secret-long-enough-for-the-panel", unreachable,
			adminDatabase(t, "ops@example.com"))
		if _, err := newServerHandler(&LiveProgram{}, nil); err == nil {
			t.Fatal("the deploy would start and fail on the first admin sign-in instead")
		}
	})

	t.Run("with no admin", func(t *testing.T) {
		withAuthState(t, "a-secret-long-enough-for-the-panel", unreachable,
			adminDatabase(t))
		if _, err := newServerHandler(&LiveProgram{}, nil); err != nil {
			t.Fatalf("nothing sends mail, so nothing connects to the SMTP: %v", err)
		}
	})
}
