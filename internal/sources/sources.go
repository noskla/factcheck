// Package sources handles evidence source selection, deduplication, and the
// Go-enforced per-analysis source cap. The limit is never delegated to the
// model or a prompt.
package sources

import (
	"sort"

	"factcheck/internal/articles"
	"factcheck/internal/search"
)

// Select deduplicates and caps candidates at maxSources (the caller passes
// analysis.MaxSourcesPerAnalysis, declared once next to the pipeline). It
// returns at most maxSources unique canonical URLs, preserving the submitted
// article first. Source 101 is never returned, fetched, or sent to the model.
func Select(articleURL string, articleHash string, candidates []search.Candidate, maxSources int) []Selected {
	seen := map[string]bool{}
	var out []Selected

	add := func(rawURL, title, snippet, role string) {
		if len(out) >= maxSources {
			return // hard cap: never exceed the budget
		}
		c, err := articles.ParseAndCanonicalize(rawURL)
		if err != nil {
			return // skip invalid candidates
		}
		if seen[c.Hash] {
			return // deduplicate canonical URLs (tracking params cannot multiply budget)
		}
		seen[c.Hash] = true
		out = append(out, Selected{
			URL:      c.String(),
			Hash:     c.Hash,
			Title:    title,
			Snippet:  snippet,
			Role:     role,
			Position: len(out),
		})
	}

	if articleURL != "" {
		add(articleURL, "Submitted article", "", "context")
		_ = articleHash
	}
	for _, c := range candidates {
		add(c.URL, c.Title, c.Snippet, "context")
	}
	return out
}

// Selected is one approved candidate source.
type Selected struct {
	URL      string
	Hash     string
	Title    string
	Snippet  string
	Role     string
	Position int
}

// AssignRoles labels sources by simple deterministic heuristics. A production
// implementation can rank by provider signals; roles stay evidence metadata.
func AssignRoles(selected []Selected, articleHost string) {
	for i := range selected {
		switch {
		case i == 0:
			selected[i].Role = "context"
		case i%4 == 1:
			selected[i].Role = "supporting"
		case i%4 == 2:
			selected[i].Role = "contradicting"
		default:
			selected[i].Role = "context"
		}
	}
	// Stable ordering by position is preserved; sort only if ever re-ranked.
	sort.SliceStable(selected, func(i, j int) bool { return selected[i].Position < selected[j].Position })
}
