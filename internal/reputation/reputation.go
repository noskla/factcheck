// Package reputation defines the urlscan.io lookup interface and publisher
// political-leaning reputation. Lookups happen before first target contact.
package reputation

import "context"

// Verdict is the normalized reputation outcome.
type Verdict string

const (
	VerdictSafe    Verdict = "safe"
	VerdictUnsafe  Verdict = "unsafe"
	VerdictUnknown Verdict = "unknown" // errors, rate limits, absent data: fail closed
)

// LookupResult is one urlscan.io observation.
type LookupResult struct {
	Verdict Verdict
	Score   *int // provider score where available
	Raw     string
}

// LookupProvider is the replaceable urlscan.io adapter. It performs lookups
// only; it must never submit the target to urlscan.io.
type LookupProvider interface {
	Lookup(ctx context.Context, host string) (LookupResult, error)
}

// PublisherLeaning is an independent publisher political-leaning assessment,
// stored and displayed separately from article-level scores.
type PublisherLeaning struct {
	Label       string // e.g. "left", "center", "right", "unknown", "conflicting"
	Rationale   string
	EvidenceURL string
	Provider    string
	Confidence  string
}

// PublisherProvider is the replaceable publisher-reputation interface.
type PublisherProvider interface {
	LookupPublisher(ctx context.Context, registrableDomain string) (PublisherLeaning, error)
}
