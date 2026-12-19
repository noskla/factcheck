package llm

import (
	"context"
	"fmt"
	"sync"
)

// FakeProvider is a deterministic Provider for tests and local development.
// It never contacts the real Mistral API. Configure Mode to exercise
// validation and retry paths.
type FakeProvider struct {
	Mu    sync.Mutex
	Calls int
	// Mode: "ok" (valid), "malformed" (invalid JSON), "badschema" (valid JSON,
	// invalid values), "flaky" (fail first N calls then succeed).
	Mode       string
	FlakyFails int
	LastBundle EvidenceBundle
}

func (f *FakeProvider) Analyze(ctx context.Context, bundle EvidenceBundle) ([]byte, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Calls++
	f.LastBundle = bundle
	switch f.Mode {
	case "malformed":
		return []byte("this is not json"), nil
	case "badschema":
		return []byte(`{"category":"Politics!","misinformation_level":150,"manipulation_level":-3,"bias":7,"extra":1}`), nil
	case "flaky":
		if f.Calls <= f.FlakyFails {
			return nil, fmt.Errorf("transient provider error (call %d)", f.Calls)
		}
	}
	// Deterministic valid result derived from the bundle hash so different
	// articles produce different (stable) scores.
	n := 0
	for _, c := range bundle.BundleHash {
		n += int(c)
	}
	mis := n % 101
	man := (n / 7) % 101
	bias := (n % 5) - 2
	return []byte(fmt.Sprintf(
		`{"category":"politics","misinformation_level":%d,"manipulation_level":%d,"bias":%d,"rationale":"Synthetic rationale for local development and tests."}`,
		mis, man, bias)), nil
}

// SummarizePublisher returns a deterministic grounded publisher summary for
// tests and local development. It never contacts the real Mistral API.
func (f *FakeProvider) SummarizePublisher(ctx context.Context, domain, evidenceText string) ([]byte, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Calls++
	switch f.Mode {
	case "malformed":
		return []byte("this is not json"), nil
	case "badschema":
		return []byte(`{"description":"x","leaning":"sideways","extra":1}`), nil
	}
	return []byte(fmt.Sprintf(
		`{"description":"Synthetic description of %s for local development and tests.","leaning":"center"}`,
		domain)), nil
}
