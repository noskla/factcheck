package search

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStaanProviderSearch(t *testing.T) {
	var gotAuth, gotQ, gotCount, gotMarket string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/search/web" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		gotQ = r.URL.Query().Get("q")
		gotCount = r.URL.Query().Get("count")
		gotMarket = r.URL.Query().Get("market")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"search_id": "s1",
			"query": {"q": "test"},
			"web": {"results": [
				{"title": "A", "url": "https://a.example.org/1", "snippet": "snip A"},
				{"title": "B", "url": "https://b.example.org/2", "snippet": "snip B"},
				{"title": "no url", "url": "", "snippet": "skipped"}
			]}
		}`))
	}))
	defer server.Close()

	p, err := NewStaanProvider("staan-key-456", "en-gb")
	if err != nil {
		t.Fatal(err)
	}
	p.BaseURL = server.URL
	p.Client = server.Client()

	// The real Staan/Qwant API only accepts count=10 (any other value returns
	// HTTP 400), so the provider clamps to its single page size regardless of
	// the requested limit. Pass a non-10 limit to prove the clamp.
	cands, err := p.Search(context.Background(), "photoelectric effect", 25)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer staan-key-456" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotQ != "photoelectric effect" {
		t.Errorf("q = %q", gotQ)
	}
	if gotCount != "10" {
		t.Errorf("count = %q, want clamped page size 10", gotCount)
	}
	if gotMarket != "en-gb" {
		t.Errorf("market = %q", gotMarket)
	}
	// Empty-URL results are skipped.
	if len(cands) != 2 {
		t.Fatalf("got %d candidates, want 2", len(cands))
	}
	if cands[0].URL != "https://a.example.org/1" || cands[0].Title != "A" || cands[0].Snippet != "snip A" {
		t.Errorf("unexpected candidate: %+v", cands[0])
	}
}

func TestStaanProviderErrors(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		wantErr string
	}{
		{name: "rate limited", status: 429, wantErr: "transient HTTP 429"},
		{name: "server error", status: 503, wantErr: "transient HTTP 503"},
		{name: "unauthorized", status: 401, wantErr: "HTTP 401"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			p, _ := NewStaanProvider("key", "")
			p.BaseURL = server.URL
			p.Client = server.Client()
			_, err := p.Search(context.Background(), "q", 10)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestNewStaanProviderRequiresKey(t *testing.T) {
	if _, err := NewStaanProvider("", ""); err == nil {
		t.Fatal("empty API key must be rejected")
	}
}
