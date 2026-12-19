package sources_test

import (
	"fmt"
	"testing"

	"factcheck/internal/analysis"
	"factcheck/internal/search"
	"factcheck/internal/sources"
)

func makeCandidates(n int) []search.Candidate {
	out := make([]search.Candidate, n)
	for i := range out {
		out[i] = search.Candidate{
			URL:   fmt.Sprintf("https://evidence-%d.example.org/a/%d", i, i),
			Title: fmt.Sprintf("source %d", i),
		}
	}
	return out
}

func TestSourceLimitBoundaries(t *testing.T) {
	const limit = analysis.MaxSourcesPerAnalysis // 100, declared once
	tests := []struct {
		name       string
		article    string
		candidates int
		want       int
	}{
		{name: "zero candidates, no article", article: "", candidates: 0, want: 0},
		{name: "one candidate", article: "", candidates: 1, want: 1},
		{name: "article only", article: "https://example.com/a", candidates: 0, want: 1},
		{name: "exactly 100 with article", article: "https://example.com/a", candidates: 99, want: 100},
		{name: "101 candidates capped at 100", article: "", candidates: 101, want: 100},
		{name: "article plus 100 candidates capped at 100", article: "https://example.com/a", candidates: 100, want: 100},
		{name: "article plus 150 candidates capped at 100", article: "https://example.com/a", candidates: 150, want: 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sources.Select(tt.article, "", makeCandidates(tt.candidates), limit)
			if len(got) != tt.want {
				t.Fatalf("Select returned %d sources, want %d", len(got), tt.want)
			}
		})
	}
}

func TestSource101NeverSelected(t *testing.T) {
	const limit = analysis.MaxSourcesPerAnalysis
	got := sources.Select("", "", makeCandidates(150), limit)
	if len(got) != limit {
		t.Fatalf("got %d, want exactly %d", len(got), limit)
	}
	// The 101st candidate (index 100) must not appear.
	for _, s := range got {
		if s.URL == "https://evidence-100.example.org/a/100" {
			t.Fatal("source 101 was selected; the cap must stop before it")
		}
	}
}

func TestDedupCanonicalURLs(t *testing.T) {
	const limit = analysis.MaxSourcesPerAnalysis
	candidates := []search.Candidate{
		{URL: "https://example.org/a"},
		{URL: "https://example.org/a?utm_source=x&fbclid=y"}, // same canonical URL
		{URL: "HTTPS://EXAMPLE.ORG:443/a#fragment"},          // same canonical URL
		{URL: "https://example.org/b"},
	}
	got := sources.Select("", "", candidates, limit)
	if len(got) != 2 {
		t.Fatalf("dedup: got %d sources, want 2 (tracking params and case must not multiply budget)", len(got))
	}
}

func TestInvalidCandidatesSkipped(t *testing.T) {
	const limit = analysis.MaxSourcesPerAnalysis
	candidates := []search.Candidate{
		{URL: "not-a-url"},
		{URL: "ftp://evil.example.org/x"},
		{URL: "https://user:pass@example.org/a"},
		{URL: "https://good.example.org/a"},
	}
	got := sources.Select("", "", candidates, limit)
	if len(got) != 1 || got[0].URL != "https://good.example.org/a" {
		t.Fatalf("invalid candidates must be skipped, got %+v", got)
	}
}

func TestArticleCountedFirst(t *testing.T) {
	const limit = analysis.MaxSourcesPerAnalysis
	got := sources.Select("https://example.com/submitted", "", makeCandidates(3), limit)
	if len(got) != 4 {
		t.Fatalf("got %d, want 4 (article + 3 candidates)", len(got))
	}
	if got[0].URL != "https://example.com/submitted" {
		t.Fatalf("submitted article must be first, got %q", got[0].URL)
	}
}
