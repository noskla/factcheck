package search

import (
	"context"
	"fmt"
	"sync"
)

// FakeProvider is a deterministic search Provider for tests and local
// development. It returns synthetic candidates and never contacts Staan.AI.
type FakeProvider struct {
	Mu    sync.Mutex
	Calls int
	// Count controls how many candidates are returned (test the 100-cap with
	// values above 100).
	Count int
	// IncludeDuplicates adds canonical-duplicate URLs with tracking params.
	IncludeDuplicates bool
	// IncludeInvalid adds unparseable URLs that must be skipped.
	IncludeInvalid bool
}

func (f *FakeProvider) Search(ctx context.Context, query string, limit int) ([]Candidate, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Calls++
	n := f.Count
	if n == 0 {
		n = 5
	}
	if limit > 0 && n > limit {
		n = limit
	}
	out := make([]Candidate, 0, n+4)
	for i := 0; i < n; i++ {
		out = append(out, Candidate{
			URL:     fmt.Sprintf("https://evidence-%d.example.org/article/%d", i, i),
			Title:   fmt.Sprintf("Evidence source %d", i),
			Snippet: fmt.Sprintf("Synthetic snippet for source %d about %q.", i, query),
		})
	}
	if f.IncludeDuplicates {
		// Same canonical URL as source 0 with tracking params: must dedupe.
		out = append(out, Candidate{
			URL:   "https://evidence-0.example.org/article/0?utm_source=x&fbclid=y",
			Title: "Duplicate of source 0",
		})
		out = append(out, Candidate{
			URL:   "https://evidence-0.example.org/article/0",
			Title: "Exact duplicate of source 0",
		})
	}
	if f.IncludeInvalid {
		out = append(out, Candidate{URL: "not-a-url", Title: "invalid"})
		out = append(out, Candidate{URL: "ftp://evil.example.org/x", Title: "bad scheme"})
	}
	return out, nil
}
