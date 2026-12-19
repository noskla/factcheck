package reputation

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUrlscanLookup(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		wantVerdict Verdict
	}{
		{
			name:        "no data is unknown not safe",
			body:        `{"results": [], "total": 0}`,
			wantVerdict: VerdictUnknown,
		},
		{
			name:        "clean history is safe",
			body:        `{"total": 1, "results": [{"page": {"domain": "example.com"}, "stats": {"malicious": 0, "suspicious": 0}, "verdicts": {"overall": {"malicious": false, "score": 0}}}]}`,
			wantVerdict: VerdictSafe,
		},
		{
			name:        "malicious verdict is unsafe",
			body:        `{"total": 1, "results": [{"page": {"domain": "evil.com"}, "stats": {"malicious": 2, "suspicious": 0}, "verdicts": {"overall": {"malicious": true, "score": 100}}}]}`,
			wantVerdict: VerdictUnsafe,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotKey, gotQuery string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotKey = r.Header.Get("API-Key")
				gotQuery = r.URL.Query().Get("q")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			p, err := NewUrlscanProvider("urlscan-key-789")
			if err != nil {
				t.Fatal(err)
			}
			p.BaseURL = server.URL
			p.Client = server.Client()

			res, err := p.Lookup(context.Background(), "example.com")
			if err != nil {
				t.Fatal(err)
			}
			if res.Verdict != tc.wantVerdict {
				t.Errorf("verdict = %q, want %q", res.Verdict, tc.wantVerdict)
			}
			// Lookup-only: GET search, never a submission (POST).
			if gotMethod != http.MethodGet {
				t.Errorf("method = %s, want GET (lookup only, never submit)", gotMethod)
			}
			if gotPath != "/api/v1/search/" {
				t.Errorf("path = %q", gotPath)
			}
			if gotKey != "urlscan-key-789" {
				t.Errorf("API-Key header = %q", gotKey)
			}
			if gotQuery != "domain:example.com" {
				t.Errorf("q = %q", gotQuery)
			}
		})
	}
}

func TestUrlscanErrorsAreUnknown(t *testing.T) {
	for _, status := range []int{429, 500, 401} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))
		p, _ := NewUrlscanProvider("key")
		p.BaseURL = server.URL
		p.Client = server.Client()
		res, err := p.Lookup(context.Background(), "example.com")
		server.Close()
		if res.Verdict != VerdictUnknown {
			t.Errorf("status %d: verdict = %q, want unknown (fail closed)", status, res.Verdict)
		}
		if err == nil {
			t.Errorf("status %d: expected an error", status)
		}
		if err != nil && strings.Contains(err.Error(), "key") {
			t.Errorf("error leaked key material: %v", err)
		}
	}
}

func TestDevFailOpenLookupReturnsUnknown(t *testing.T) {
	res, err := (DevFailOpenLookup{}).Lookup(context.Background(), "anything.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != VerdictUnknown {
		t.Fatalf("dev fail-open lookup must report unknown, got %q", res.Verdict)
	}
}

func TestUnknownPublisher(t *testing.T) {
	p, err := (UnknownPublisher{}).LookupPublisher(context.Background(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if p.Label != "unknown" {
		t.Fatalf("label = %q, want unknown (never invent reputation)", p.Label)
	}
}
