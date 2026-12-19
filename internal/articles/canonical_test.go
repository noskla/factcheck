package articles

import (
	"strings"
	"testing"
)

func TestParseAndCanonicalize(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string // expected canonical string
		wantErr error
	}{
		{name: "lowercase scheme and host", raw: "HTTPS://Example.COM/Path", want: "https://example.com/Path"},
		{name: "default https port removed", raw: "https://example.com:443/a", want: "https://example.com/a"},
		{name: "default http port removed", raw: "http://example.com:80/a", want: "http://example.com/a"},
		{name: "non-default port rejected", raw: "https://example.com:8443/a", wantErr: ErrInvalidPort},
		{name: "fragment dropped", raw: "https://example.com/a#section", want: "https://example.com/a"},
		{name: "tracking params removed", raw: "https://example.com/a?utm_source=x&id=1&fbclid=y", want: "https://example.com/a?id=1"},
		{name: "meaningful params kept and sorted", raw: "https://example.com/a?b=2&a=1", want: "https://example.com/a?a=1&b=2"},
		{name: "empty path normalized", raw: "https://example.com", want: "https://example.com/"},
		{name: "ftp scheme rejected", raw: "ftp://example.com/a", wantErr: ErrInvalidScheme},
		{name: "credentials rejected", raw: "https://user:pass@example.com/a", wantErr: ErrCredentialsInURL},
		{name: "localhost rejected", raw: "https://localhost/a", wantErr: ErrLocalSuffix},
		{name: "local suffix rejected", raw: "https://foo.local/a", wantErr: ErrLocalSuffix},
		{name: "internal suffix rejected", raw: "https://foo.internal/a", wantErr: ErrLocalSuffix},
		{name: "empty rejected", raw: "", wantErr: ErrInvalidURL},
		{name: "no scheme rejected", raw: "example.com/a", wantErr: ErrInvalidURL},
		{name: "javascript scheme rejected", raw: "javascript:alert(1)", wantErr: ErrInvalidURL},
		{name: "IDNA hostname normalized", raw: "https://münich.example/a", want: "https://xn--mnich-kva.example/a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseAndCanonicalize(tt.raw)
			if tt.wantErr != nil {
				if err == nil {
					t.Fatalf("expected error %v, got nil (canonical %q)", tt.wantErr, got.String())
				}
				if !errorsIs(err, tt.wantErr) {
					t.Fatalf("expected error %v, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.String() != tt.want {
				t.Fatalf("canonical mismatch:\n got: %s\nwant: %s", got.String(), tt.want)
			}
			if len(got.Hash) != 64 {
				t.Fatalf("expected 64-char SHA-256 hex hash, got %q", got.Hash)
			}
		})
	}
}

func TestCanonicalizationStableHash(t *testing.T) {
	a, err := ParseAndCanonicalize("https://example.com/a?utm_source=x&b=2&a=1#frag")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseAndCanonicalize("HTTPS://EXAMPLE.COM:443/a?a=1&b=2")
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash != b.Hash {
		t.Fatalf("equivalent URLs must share a cache key:\n%s %s\n%s %s", a.Hash, a.String(), b.Hash, b.String())
	}
}

func TestRegistrableDomain(t *testing.T) {
	cases := map[string]string{
		"example.com":       "example.com",
		"sub.example.com":   "example.com",
		"a.b.example.co.uk": "co.uk", // approximation documented in code
		"localhost":         "localhost",
		"192.0.2.1":         "192.0.2.1",
	}
	for in, want := range cases {
		if got := RegistrableDomain(in); got != want {
			t.Errorf("RegistrableDomain(%q) = %q, want %q", in, got, want)
		}
	}
}

func errorsIs(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

var _ = strings.TrimSpace
