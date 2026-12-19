package analysis

import (
	"context"
	"fmt"
	"strings"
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

// captureLLM records the evidence text it is given and returns a fixed,
// valid publisher summary.
type captureLLM struct {
	domain   string
	evidence string
	raw      string
}

func (c *captureLLM) Analyze(ctx context.Context, bundle llm.EvidenceBundle) ([]byte, error) {
	return nil, fmt.Errorf("unused in publisher tests")
}

func (c *captureLLM) SummarizePublisher(ctx context.Context, domain, evidenceText string) ([]byte, error) {
	c.domain = domain
	c.evidence = evidenceText
	if c.raw != "" {
		return []byte(c.raw), nil
	}
	return []byte(`{"description":"Owned by Alpac Capital, whose CEO advises PM Orban.","leaning":"right"}`), nil
}

func htmlDoc(url, body string) *fetcher.Document {
	return &fetcher.Document{URL: url, StatusCode: 200, ContentType: "text/html", Body: []byte(body)}
}

const publisherEvidenceHTML = `<html><head><title>United24</title></head><body><article>` +
	`<p>United24 is an official fundraising initiative of the Government of Ukraine.</p>` +
	`<p>It coordinates donations to support the country.</p>` +
	`</article></body></html>`

func TestRankPublisherEvidencePrefersWikipedia(t *testing.T) {
	cands := []search.Candidate{
		{URL: "https://united24media.com/articles/123", Title: "own article"},
		{URL: "https://united24media.com/about", Title: "about"},
		{URL: "https://en.wikipedia.org/wiki/United24", Title: "wiki"},
	}
	ranked := rankPublisherEvidence("united24media.com", cands, 3)
	if len(ranked) != 2 {
		t.Fatalf("ranked = %d sources, want 2 (own article excluded): %+v", len(ranked), ranked)
	}
	if ranked[0].URL != "https://en.wikipedia.org/wiki/United24" {
		t.Fatalf("expected Wikipedia first, got %q", ranked[0].URL)
	}
	if ranked[0].Confidence != "high" {
		t.Fatalf("confidence = %q", ranked[0].Confidence)
	}
	if ranked[1].URL != "https://united24media.com/about" {
		t.Fatalf("expected about page second, got %q", ranked[1].URL)
	}
}

func TestRankPublisherEvidenceSkipsOwnArticles(t *testing.T) {
	cands := []search.Candidate{
		{URL: "https://united24media.com/articles/123", Title: "own article"},
		{URL: "https://united24media.com/", Title: "home"},
	}
	if ranked := rankPublisherEvidence("united24media.com", cands, 3); len(ranked) != 0 {
		t.Fatalf("expected no evidence from own pages, got %+v", ranked)
	}
}

func TestRankPublisherEvidenceDistinctHosts(t *testing.T) {
	cands := []search.Candidate{
		{URL: "https://en.wikipedia.org/wiki/Euronews", Title: "wiki"},
		{URL: "https://en.wikipedia.org/wiki/Alpac_Capital", Title: "wiki 2"},
		{URL: "https://mediabiasfactcheck.com/euronews/", Title: "mbfc"},
		{URL: "https://www.allsides.com/media-bias/euronews", Title: "allsides"},
	}
	ranked := rankPublisherEvidence("euronews.com", cands, 3)
	if len(ranked) != 3 {
		t.Fatalf("ranked = %d, want 3 distinct hosts: %+v", len(ranked), ranked)
	}
	hosts := map[string]bool{}
	for _, s := range ranked {
		h := hostOf(s.URL)
		if hosts[h] {
			t.Fatalf("duplicate host %q in %+v", h, ranked)
		}
		hosts[h] = true
	}
	if ranked[0].Confidence != "high" || ranked[1].Confidence != "medium" {
		t.Fatalf("unexpected confidence order: %+v", ranked)
	}
}

func TestInvestigativeExcerptShortTextUnchanged(t *testing.T) {
	text := "United24 is a fundraising platform. It is owned by the government."
	if got := investigativeExcerpt(text, 12000); got != text {
		t.Fatalf("short text changed: %q", got)
	}
}

func TestInvestigativeExcerptKeepsDeepOwnershipPassages(t *testing.T) {
	// Lead filler without any investigative keyword, then a deep ownership
	// passage, then more filler: lead-only truncation would lose the passage.
	filler := strings.Repeat("The network broadcasts daily programmes from its studios. ", 200)
	deep := " The channel is owned by Alpac Capital, whose CEO is well established in the government of PM Viktor Orban and whose father advises him. "
	text := filler + deep + filler

	got := investigativeExcerpt(text, 3000)
	if !strings.Contains(got, "Alpac Capital") {
		t.Fatal("deep ownership passage lost by excerpting")
	}
	if !strings.Contains(got, "Viktor Orban") {
		t.Fatal("political-tie detail lost by excerpting")
	}
	if !strings.HasPrefix(got, filler[:100]) {
		t.Fatal("excerpt must keep the lead of the text")
	}
	if len(got) > 3000 {
		t.Fatalf("excerpt = %d bytes, exceeds budget 3000", len(got))
	}
	if !strings.Contains(got, "[...]") {
		t.Fatal("excerpted windows must be marked as excerpts")
	}
}

func TestInvestigativeExcerptNoKeywordsFallsBackToLead(t *testing.T) {
	text := strings.Repeat("a", 5000)
	got := investigativeExcerpt(text, 3000)
	if len(got) > 3000 {
		t.Fatalf("excerpt = %d bytes, exceeds budget 3000", len(got))
	}
	if got != text[:1000] {
		t.Fatal("keyword-free text should degrade to the lead third")
	}
}

func TestInvestigativeExcerptPrioritizesDensePassages(t *testing.T) {
	// A sparse early keyword hit must not crowd out a dense investigative
	// passage deeper in the text when the budget fits only one window.
	filler := strings.Repeat("The network broadcasts daily programmes from its studios. ", 60)
	early := " The owner made a statement. EARLY-TAIL-MARKER "
	dense := " Alpac Capital CEO advises the government minister; the party funded it; the bias was criticized; the oligarch owns a stake in it. LATE-TAIL-MARKER "
	text := filler + early + filler + dense + filler

	got := investigativeExcerpt(text, 2400)
	if !strings.Contains(got, "LATE-TAIL-MARKER") {
		t.Fatal("dense late passage must win the budget")
	}
	if strings.Contains(got, "EARLY-TAIL-MARKER") {
		t.Fatal("sparse early passage must not crowd out the dense one")
	}
	if len(got) > 2400 {
		t.Fatalf("excerpt = %d bytes, exceeds budget 2400", len(got))
	}
	if !strings.HasPrefix(got, filler[:100]) {
		t.Fatal("excerpt must keep the lead")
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

func TestResearchPublisherCombinesMultipleSources(t *testing.T) {
	wikiURL := "https://en.wikipedia.org/wiki/Euronews"
	mbfcURL := "https://mediabiasfactcheck.com/euronews/"
	wikiBody := `<html><head><title>Euronews</title></head><body><article>` +
		`<p>Euronews is a Pan-European television news network headquartered in Lyon, France.</p>` +
		`<p>It is majority-owned by Alpac Capital.</p>` +
		`</article></body></html>`
	mbfcBody := `<html><head><title>Euronews bias</title></head><body><article>` +
		`<p>Media Bias/Fact Check rates Euronews right-center based on ownership ties.</p>` +
		`</article></body></html>`
	llmSpy := &captureLLM{}
	rp := NewResearchPublisher(
		fakeSearchProvider{candidates: []search.Candidate{
			{URL: wikiURL, Title: "wiki"},
			{URL: mbfcURL, Title: "mbfc"},
		}},
		fakePageFetcher{docs: map[string]*fetcher.Document{
			wikiURL: htmlDoc(wikiURL, wikiBody),
			mbfcURL: htmlDoc(mbfcURL, mbfcBody),
		}},
		llmSpy,
	)
	got, err := rp.LookupPublisher(context.Background(), "euronews.com")
	if err != nil {
		t.Fatal(err)
	}
	if got.Label != "right" {
		t.Fatalf("leaning = %q, want right from the spy LLM", got.Label)
	}
	// Both independent sources must reach the model, labelled by URL.
	for _, want := range []string{"=== SOURCE: " + wikiURL + " ===", "=== SOURCE: " + mbfcURL + " ===", "Alpac Capital", "right-center"} {
		if !strings.Contains(llmSpy.evidence, want) {
			t.Fatalf("evidence missing %q:\n%s", want, llmSpy.evidence)
		}
	}
	// The primary (best-ranked, successfully fetched) source is stored.
	if got.EvidenceURL != wikiURL {
		t.Fatalf("evidence URL = %q, want primary %q", got.EvidenceURL, wikiURL)
	}
	if got.Confidence != "high" {
		t.Fatalf("confidence = %q, want high", got.Confidence)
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
