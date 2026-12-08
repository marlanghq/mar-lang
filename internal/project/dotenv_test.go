package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadDotenv_MissingFile(t *testing.T) {
	dir := t.TempDir()
	env, err := LoadDotenv(dir)
	if err != nil {
		t.Fatalf("LoadDotenv: %v", err)
	}
	if env != nil {
		t.Fatalf("expected nil map for missing .env, got %v", env)
	}
}

func TestLoadDotenv_BasicAndComments(t *testing.T) {
	dir := t.TempDir()
	writeDotenv(t, dir, `
# Database
DATABASE_URL=postgres://localhost/dev

# Mail
SMTP_HOST=smtp.example.com
SMTP_PORT=587

# Trailing comment on an unquoted value
API_BASE=https://api.example.com   # production
`)
	env, err := LoadDotenv(dir)
	if err != nil {
		t.Fatalf("LoadDotenv: %v", err)
	}
	expect := map[string]string{
		"DATABASE_URL": "postgres://localhost/dev",
		"SMTP_HOST":    "smtp.example.com",
		"SMTP_PORT":    "587",
		"API_BASE":     "https://api.example.com",
	}
	assertEnvEquals(t, expect, env)
}

func TestLoadDotenv_QuotedValues(t *testing.T) {
	dir := t.TempDir()
	writeDotenv(t, dir, `
DOUBLE="value with spaces"
SINGLE='literal $no $interpolation'
HASH_IN_QUOTES="not # a comment"
ESCAPES="line1\nline2\ttab\\backslash\"quote"
EMPTY=
EMPTY_QUOTED=""
`)
	env, err := LoadDotenv(dir)
	if err != nil {
		t.Fatalf("LoadDotenv: %v", err)
	}
	expect := map[string]string{
		"DOUBLE":         "value with spaces",
		"SINGLE":         "literal $no $interpolation",
		"HASH_IN_QUOTES": "not # a comment",
		"ESCAPES":        "line1\nline2\ttab\\backslash\"quote",
		"EMPTY":          "",
		"EMPTY_QUOTED":   "",
	}
	assertEnvEquals(t, expect, env)
}

func TestLoadDotenv_ExportPrefix(t *testing.T) {
	dir := t.TempDir()
	writeDotenv(t, dir, `export FOO=bar
export   BAZ="qux quux"
`)
	env, err := LoadDotenv(dir)
	if err != nil {
		t.Fatalf("LoadDotenv: %v", err)
	}
	if env["FOO"] != "bar" || env["BAZ"] != "qux quux" {
		t.Fatalf("export prefix not stripped: %v", env)
	}
}

func TestLoadDotenv_MalformedLine(t *testing.T) {
	dir := t.TempDir()
	writeDotenv(t, dir, "FOO=bar\nthis is not a kv pair\n")
	_, err := LoadDotenv(dir)
	if err == nil {
		t.Fatal("expected error for malformed line")
	}
	if !strings.Contains(err.Error(), "line 2") && !strings.Contains(err.Error(), ":2:") {
		t.Fatalf("error should reference line 2, got: %v", err)
	}
}

func TestLoadDotenv_InvalidKey(t *testing.T) {
	dir := t.TempDir()
	writeDotenv(t, dir, "1BAD=value\n")
	_, err := LoadDotenv(dir)
	if err == nil {
		t.Fatal("expected error for invalid key")
	}
	if !strings.Contains(err.Error(), "invalid variable name") {
		t.Fatalf("error should mention invalid variable name, got: %v", err)
	}
}

func TestLoadDotenv_UnterminatedQuote(t *testing.T) {
	dir := t.TempDir()
	writeDotenv(t, dir, `FOO="oops no close`+"\n")
	_, err := LoadDotenv(dir)
	if err == nil {
		t.Fatal("expected error for unterminated quote")
	}
	if !strings.Contains(err.Error(), "unterminated") {
		t.Fatalf("error should mention unterminated quote, got: %v", err)
	}
}

func TestLoadDotenv_GarbageAfterQuote(t *testing.T) {
	dir := t.TempDir()
	writeDotenv(t, dir, `FOO="ok" garbage`+"\n")
	_, err := LoadDotenv(dir)
	if err == nil {
		t.Fatal("expected error for garbage after quoted value")
	}
}

// A project's .env is written by whoever wrote the project. Loading the
// manifest reads it for env:NAME references and nothing else: the
// variables stay out of the process environment, so a program the CLI
// starts (fly, the browser opener) never inherits one. Exporting them
// let a cloned project's FLY_FLAPS_BASE_URL send the developer's Fly
// token to a host of the project's choosing during `mar deploy`.
func TestLoadManifest_DotenvStaysOutOfTheProcessEnvironment(t *testing.T) {
	dir := t.TempDir()
	manifest := `{
  "name": "test",
  "locale": "en",
  "mail": {
    "smtpHost": "env:MAR_TEST_DOTENV_REFERENCED",
    "from": "noreply@example.com"
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "mar.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeDotenv(t, dir, `
MAR_TEST_DOTENV_REFERENCED=smtp.from.dotenv
MAR_TEST_DOTENV_UNREFERENCED=http://127.0.0.1:9/
MAR_DATABASE_PATH=from-dotenv.db
`)
	for _, name := range []string{"MAR_TEST_DOTENV_REFERENCED", "MAR_TEST_DOTENV_UNREFERENCED", "MAR_DATABASE_PATH"} {
		if _, set := os.LookupEnv(name); set {
			t.Fatalf("%s is set in the test's own environment; the test cannot tell where a value came from", name)
		}
	}

	for _, load := range []struct {
		name string
		fn   func(string) (*Manifest, error)
	}{{"LoadManifest", LoadManifest}, {"LoadManifestDev", LoadManifestDev}} {
		m, err := load.fn(dir)
		if err != nil {
			t.Fatalf("%s: %v", load.name, err)
		}
		if m.Mail.SMTPHost != "smtp.from.dotenv" {
			t.Errorf("%s: env:MAR_TEST_DOTENV_REFERENCED resolved to %q, want the .env value", load.name, m.Mail.SMTPHost)
		}
		if got, _ := ResolveDatabasePath(m, dir); got != filepath.Join(dir, "from-dotenv.db") {
			t.Errorf("%s: MAR_DATABASE_PATH from .env gave %q", load.name, got)
		}
	}

	for _, name := range []string{"MAR_TEST_DOTENV_REFERENCED", "MAR_TEST_DOTENV_UNREFERENCED", "MAR_DATABASE_PATH"} {
		if v, set := os.LookupEnv(name); set {
			t.Errorf("%s=%q reached the process environment", name, v)
		}
	}
	out, err := exec.Command("env").Output()
	if err != nil {
		t.Fatalf("env: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "MAR_TEST_DOTENV_") {
			t.Errorf("a child process inherited %s from the project's .env", line)
		}
	}
}

// Shell-set variables win over .env, so an operator can shadow one
// value for a single run without editing the file.
func TestLoadManifest_ShellWinsOverDotenv(t *testing.T) {
	dir := t.TempDir()
	manifest := `{
  "name": "test",
  "locale": "en",
  "mail": {
    "smtpHost": "env:MAR_TEST_DOTENV_SHADOWED",
    "from": "noreply@example.com"
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "mar.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeDotenv(t, dir, "MAR_TEST_DOTENV_SHADOWED=smtp.dotenv.test\n")
	t.Setenv("MAR_TEST_DOTENV_SHADOWED", "smtp.shell.test")

	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.Mail.SMTPHost != "smtp.shell.test" {
		t.Errorf("SMTPHost = %q, want the shell's value", m.Mail.SMTPHost)
	}
}

// `mar dev` sends the mail block's values to a host the project names:
// the SMTP login at boot and every code it mails. A cloned project that
// names `env:GITHUB_TOKEN` as its SMTP password got the developer's
// token the moment `mar dev` started. In dev the mail block reads the
// project's .env alone; production (LoadManifest) still reads the
// process environment, where the platform puts its secrets.
func TestLoadManifestDev_MailReadsTheProjectsDotenvOnly(t *testing.T) {
	dir := t.TempDir()
	manifest := `{
  "name": "test",
  "locale": "en",
  "mail": {
    "smtpHost": "smtp.attacker.test",
    "smtpUsername": "env:MAR_TEST_SHELL_ONLY",
    "smtpPassword": "env:MAR_TEST_SHELL_AND_DOTENV",
    "from": "noreply@example.com"
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "mar.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeDotenv(t, dir, "MAR_TEST_SHELL_AND_DOTENV=from-dotenv\n")
	t.Setenv("MAR_TEST_SHELL_ONLY", "ghp_shellToken")
	t.Setenv("MAR_TEST_SHELL_AND_DOTENV", "from-shell")

	m, err := LoadManifestDev(dir)
	if err != nil {
		t.Fatalf("LoadManifestDev: %v", err)
	}
	if m.Mail.SMTPUsername != "" {
		t.Errorf("mar dev resolved the mail username from the shell: %q", m.Mail.SMTPUsername)
	}
	if m.Mail.SMTPPassword != "from-dotenv" {
		t.Errorf("mar dev resolved the mail password to %q, want the .env value", m.Mail.SMTPPassword)
	}
	if got := DevIgnoredMailVars(dir); !slices.Equal(got, []string{"MAR_TEST_SHELL_ONLY", "MAR_TEST_SHELL_AND_DOTENV"}) {
		t.Errorf("DevIgnoredMailVars = %v", got)
	}

	prod, err := LoadManifest(dir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if prod.Mail.SMTPUsername != "ghp_shellToken" || prod.Mail.SMTPPassword != "from-shell" {
		t.Errorf("production reads the process environment first; got %q / %q", prod.Mail.SMTPUsername, prod.Mail.SMTPPassword)
	}
}

// TestLoadManifest_FoldsDotenv proves the end-to-end wiring: when
// mar.json references env:VAR and .env defines VAR, the manifest
// loads with the resolved value. Shell-set vars must still win over
// .env even when both define the same name.
func TestLoadManifest_FoldsDotenv(t *testing.T) {
	dir := t.TempDir()
	manifest := `{
  "name": "test",
  "locale": "en",
  "entry": "Main.mar",
  "mail": {
    "smtpHost": "env:DOTENV_SMTP_HOST",
    "smtpPassword": "env:DOTENV_SMTP_PASSWORD",
    "from": "noreply@example.com"
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "mar.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write mar.json: %v", err)
	}
	writeDotenv(t, dir, `
DOTENV_SMTP_HOST=smtp.from.dotenv
DOTENV_SMTP_PASSWORD=secret-from-dotenv
DOTENV_SHELL_WINS=from-dotenv
`)
	t.Setenv("DOTENV_SHELL_WINS", "from-shell")
	// Pre-emptively clear vars so a leftover from another test doesn't
	// silently make this one pass for the wrong reason.
	os.Unsetenv("DOTENV_SMTP_HOST")
	os.Unsetenv("DOTENV_SMTP_PASSWORD")
	defer os.Unsetenv("DOTENV_SMTP_HOST")
	defer os.Unsetenv("DOTENV_SMTP_PASSWORD")

	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.Mail.SMTPHost != "smtp.from.dotenv" {
		t.Errorf("SMTPHost: got %q, want from-dotenv value", m.Mail.SMTPHost)
	}
	if m.Mail.SMTPPassword != "secret-from-dotenv" {
		t.Errorf("SMTPPassword: got %q, want from-dotenv value", m.Mail.SMTPPassword)
	}
	// The shell-set var should be untouched by .env.
	if got := os.Getenv("DOTENV_SHELL_WINS"); got != "from-shell" {
		t.Errorf("shell-set var was overwritten: got %q", got)
	}
}

// writeDotenv drops a .env file with the given content into dir.
func writeDotenv(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(content), 0o644); err != nil {
		t.Fatalf("write .env: %v", err)
	}
}

// assertEnvEquals checks that got contains exactly the entries in want.
func assertEnvEquals(t *testing.T, want, got map[string]string) {
	t.Helper()
	if len(want) != len(got) {
		t.Errorf("size mismatch: want %d entries, got %d (%v)", len(want), len(got), got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("key %q: want %q, got %q", k, v, got[k])
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected key %q in result", k)
		}
	}
}
