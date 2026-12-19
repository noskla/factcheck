package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadEnvFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := `# comment
BLANK_LINE_TEST=value1
export EXPORTED_TEST="quoted value"
SINGLE_QUOTED='single'
EMPTY_VALUE=
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// Ensure clean slate.
	for _, k := range []string{"BLANK_LINE_TEST", "EXPORTED_TEST", "SINGLE_QUOTED", "EMPTY_VALUE"} {
		os.Unsetenv(k)
	}
	if err := LoadEnvFile(path); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("BLANK_LINE_TEST"); got != "value1" {
		t.Errorf("BLANK_LINE_TEST = %q", got)
	}
	if got := os.Getenv("EXPORTED_TEST"); got != "quoted value" {
		t.Errorf("EXPORTED_TEST = %q", got)
	}
	if got := os.Getenv("SINGLE_QUOTED"); got != "single" {
		t.Errorf("SINGLE_QUOTED = %q", got)
	}
	if _, set := os.LookupEnv("EMPTY_VALUE"); !set {
		t.Error("EMPTY_VALUE should be set (to empty)")
	}
}

func TestLoadEnvFileMissingIsNotError(t *testing.T) {
	if err := LoadEnvFile(filepath.Join(t.TempDir(), "nope.env")); err != nil {
		t.Fatalf("missing file must not error: %v", err)
	}
}

func TestLoadEnvFileExistingEnvWins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("PRECEDENCE_TEST=fromfile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PRECEDENCE_TEST", "fromenv")
	if err := LoadEnvFile(path); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("PRECEDENCE_TEST"); got != "fromenv" {
		t.Fatalf("existing env must win, got %q", got)
	}
}

func TestLoadEnvFileMalformed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("NO_EQUALS_SIGN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadEnvFile(path); err == nil {
		t.Fatal("malformed line must error")
	}
}
