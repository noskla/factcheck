package analysis

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateUTF8Safe(t *testing.T) {
	// Multi-byte runes straddling the byte cut must not produce invalid UTF-8
	// (PostgreSQL TEXT rejects invalid byte sequences).
	in := strings.Repeat("a", 499) + "€" + strings.Repeat("b", 100) // € is 3 bytes
	out := truncate(in, 500)
	if !utf8.ValidString(out) {
		t.Fatal("truncate produced invalid UTF-8")
	}
	if len(out) > 500 {
		t.Fatalf("truncate exceeded limit: %d bytes", len(out))
	}
	if !strings.HasPrefix(out, strings.Repeat("a", 499)) {
		t.Fatal("truncate lost content prefix")
	}
}

func TestTruncateStripsNullBytesAndInvalidUTF8(t *testing.T) {
	in := "hello\x00world" + string([]byte{0xff, 0xfe}) + "tail"
	out := truncate(in, 1000)
	if strings.Contains(out, "\x00") {
		t.Fatal("null byte survived sanitization")
	}
	if !utf8.ValidString(out) {
		t.Fatal("invalid UTF-8 survived sanitization")
	}
	if !strings.Contains(out, "hello") || !strings.Contains(out, "tail") {
		t.Fatalf("valid content lost: %q", out)
	}
}

func TestTruncateShortStringUnchanged(t *testing.T) {
	if got := truncate("short", 500); got != "short" {
		t.Fatalf("got %q", got)
	}
}
