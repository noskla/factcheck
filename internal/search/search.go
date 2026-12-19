// Package search defines the Staan.AI provider interface. The adapter is
// replaceable; the pipeline only depends on this interface.
package search

import "context"

// Candidate is one normalized search result. Later per-source checks
// (reputation, SSRF, robots, TDM) still apply to every candidate.
type Candidate struct {
	URL     string
	Title   string
	Snippet string
}

// Provider is the replaceable Staan.AI adapter interface.
type Provider interface {
	Search(ctx context.Context, query string, limit int) ([]Candidate, error)
}
