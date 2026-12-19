package analysis

import (
	"context"
	"fmt"
	"testing"

	"factcheck/internal/fetcher"
	"factcheck/internal/llm"
	"factcheck/internal/search"
)

// --- fakes for ResearchPublisher deps ---

type fakeSearchProvider struct {
	candidates []search.Candidate
	err        error
}

func (f fakeSearchProvider) Search(ctx context.Context, q string, limit int) ([]search.Candidate, error) {
	return f.candidates, f.err
}

type fakePageFetcher struct {
	docs map[string]*fetcher.Document
	err  error
}

func (f fakePageFetcher) FetchGET(ctx context.Context, rawURL string) (*fetcher.Document, error) {
	if f.err != nil {
		return nil, f.err
	}
	if d, ok := f.docs[rawURL]; ok {
		return d, nil
	}
	return nil, fmt.Errorf("no doc for %s", rawURL)
}

func htmlDoc(url, body string) *fetcher.Document {
	return &fetcher.Document{URL: url, StatusCode: 200, ContentType: "text/html", Body: []byte(body)}
}

const publisherEvidenceHTML = `<html><head><title>United24</title></head><body><article>` +
	`<p>United24 is an official fundraising initiative of the Government of Ukraine.</p>` +
	`<p>It coordinates donations to support the country.</p>` +
	`</article></body></html>`

func TestPickPublisherEvidencePrefersWikipedia(t *testing.T) {
	cands := []search.Candidate{
		{URL: "https://united24media.com/articles/123", Title: "own article"},
		{URL: "https://united24media.com/about", Title: "about"},
		{URL: "https://en.wikipedia.org/wiki/United24", Title: "wiki"},
	}
	url, conf := pickPublisherEvidence("united24media.com", cands)
	if url != "https://en.wikipedia.org/wiki/United24" {
		t.Fatalf("expected Wikipedia, got %q", url)
	}
	if conf != "high" {
		t.Fatalf("confidence = %q", conf)
	}
}

func TestPickPublisherEvidenceSkipsOwnArticles(t *testing.T) {
	cands := []search.Candidate{
		{URL: "https://united24media.com/articles/123", Title: "own article"},
		{URL: "https://united24media.com/", Title: "home"},
	}
	if url, _ := pickPublisherEvidence("united24media.com", cands); url != "" {
		t.Fatalf("expected no evidence from own pages, got %q", url)
	}
}

func TestResearchPublisherGroundedResult(t *testing.T) {
	wikiURL := "https://en.wikipedia.org/wiki/United24"
	rp := NewResearchPublisher(
		fakeSearchProvider{candidates: []search.Candidate{{URL: wikiURL, Title: "wiki"}}},
		fakePageFetcher{docs: map[string]*fetcher.Document{wikiURL: htmlDoc(wikiURL, publisherEvidenceHTML)}},
		&llm.FakeProvider{Mode: "ok"},
	)
	got, err := rp.LookupPublisher(context.Background(), "united24media.com")
	if err != nil {
		t.Fatal(err)
	}
	if got.Label == "unknown" {
		t.Fatalf("expected a researched result, got unknown: %+v", got)
	}
	if got.EvidenceURL != wikiURL {
		t.Fatalf("evidence URL = %q", got.EvidenceURL)
	}
	if got.Rationale == "" {
		t.Fatal("expected a non-empty description")
	}
	if got.Provider != "research" {
		t.Fatalf("provider = %q", got.Provider)
	}
}

func TestResearchPublisherUnknownOnFailures(t *testing.T) {
	wikiURL := "https://en.wikipedia.org/wiki/United24"
	goodFetch := fakePageFetcher{docs: map[string]*fetcher.Document{wikiURL: htmlDoc(wikiURL, publisherEvidenceHTML)}}
	cases := map[string]*ResearchPublisher{
		"search error": NewResearchPublisher(
			fakeSearchProvider{err: fmt.Errorf("boom")}, goodFetch, &llm.FakeProvider{Mode: "ok"}),
		"no candidates": NewResearchPublisher(
			fakeSearchProvider{}, goodFetch, &llm.FakeProvider{Mode: "ok"}),
		"fetch error": NewResearchPublisher(
			fakeSearchProvider{candidates: []search.Candidate{{URL: wikiURL}}},
			fakePageFetcher{err: fmt.Errorf("boom")}, &llm.FakeProvider{Mode: "ok"}),
		"llm malformed": NewResearchPublisher(
			fakeSearchProvider{candidates: []search.Candidate{{URL: wikiURL}}},
			goodFetch, &llm.FakeProvider{Mode: "malformed"}),
		"nil deps": NewResearchPublisher(nil, nil, nil),
	}
	for name, rp := range cases {
		got, err := rp.LookupPublisher(context.Background(), "united24media.com")
		if err != nil {
			t.Fatalf("%s: expected nil error, got %v", name, err)
		}
		if got.Label != "unknown" {
			t.Fatalf("%s: expected unknown leaning, got %q", name, got.Label)
		}
	}
}
