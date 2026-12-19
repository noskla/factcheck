package reputation

import (
	"context"
	"strings"
	"sync"
)

// FakeLookup is a deterministic LookupProvider for tests and local
// development. Hosts containing "unsafe" return unsafe; "unknown" returns
// unknown; everything else is safe.
type FakeLookup struct {
	Mu    sync.Mutex
	Calls int
	// ForceVerdict overrides host-based behavior when set.
	ForceVerdict Verdict
	// Err, when set, makes every lookup fail (exercises the error path).
	Err error
}

func (f *FakeLookup) Lookup(ctx context.Context, host string) (LookupResult, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Calls++
	if f.Err != nil {
		return LookupResult{Verdict: VerdictUnknown}, f.Err
	}
	if f.ForceVerdict != "" {
		return LookupResult{Verdict: f.ForceVerdict}, nil
	}
	switch {
	case strings.Contains(host, "unsafe"):
		return LookupResult{Verdict: VerdictUnsafe, Score: intPtr(90)}, nil
	case strings.Contains(host, "unknown"):
		return LookupResult{Verdict: VerdictUnknown}, nil
	default:
		return LookupResult{Verdict: VerdictSafe, Score: intPtr(10)}, nil
	}
}

// FakePublisher is a deterministic PublisherProvider.
type FakePublisher struct {
	Mu    sync.Mutex
	Calls int
}

func (f *FakePublisher) LookupPublisher(ctx context.Context, registrableDomain string) (PublisherLeaning, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Calls++
	return PublisherLeaning{
		Label:       "center",
		Rationale:   "Synthetic local-development assessment.",
		EvidenceURL: "https://reputation.example.org/" + registrableDomain,
		Provider:    "fake-publisher",
		Confidence:  "low",
	}, nil
}

func intPtr(i int) *int { return &i }
