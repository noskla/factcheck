package analysis

import (
	"context"
	"strings"

	"factcheck/internal/llm"
	"factcheck/internal/reputation"
	"factcheck/internal/search"
)

// ResearchPublisher is a reputation.PublisherProvider that researches a
// domain's reputation online when the domain first appears. It searches the
// web for evidence about the publisher (Wikipedia, media-bias registries, the
// site's about page), fetches the best evidence through the same SSRF-safe
// fetch boundary used for articles, and produces a grounded one-sentence
// description + political leaning via the LLM.
//
// Grounding (PLAN.md §5.4): the model receives ONLY the fetched evidence text
// and is instructed to admit "unknown" rather than invent. The evidence URL is
// stored alongside the result. Any failure or absent evidence yields an
// "unknown" leaning — a research outage never fails the article analysis.
type ResearchPublisher struct {
	Search search.Provider
	Fetch  PageFetcher
	LLM    llm.Provider
	// MaxEvidenceBytes bounds the evidence text sent to the model.
	MaxEvidenceBytes int
}

// NewResearchPublisher builds a research-backed publisher provider from the
// same search, fetch, and LLM providers the pipeline uses.
func NewResearchPublisher(s search.Provider, f PageFetcher, l llm.Provider) *ResearchPublisher {
	return &ResearchPublisher{Search: s, Fetch: f, LLM: l, MaxEvidenceBytes: 12000}
}

// LookupPublisher researches the registrable domain and returns a grounded
// publisher assessment. It returns an "unknown" result (not an error) when
// evidence cannot be gathered, so callers can always persist a safe value.
func (r *ResearchPublisher) LookupPublisher(ctx context.Context, registrableDomain string) (reputation.PublisherLeaning, error) {
	unknown := reputation.PublisherLeaning{Label: "unknown", Provider: "research", Confidence: "low"}
	if r.Search == nil || r.Fetch == nil || r.LLM == nil || registrableDomain == "" {
		return unknown, nil
	}

	// 1. Find evidence about the publisher. Bias the query toward encyclopedic
	// and about-style sources rather than the publisher's own articles.
	candidates, err := r.Search.Search(ctx, registrableDomain+" about wikipedia", 10)
	if err != nil || len(candidates) == 0 {
		return unknown, nil
	}

	// 2. Pick the best evidence source.
	url, confidence := pickPublisherEvidence(registrableDomain, candidates)
	if url == "" {
		return unknown, nil
	}

	// 3. Fetch and extract through the SSRF-safe boundary (same robots,
	// reputation, and content checks as any other fetched page).
	doc, err := r.Fetch.FetchGET(ctx, url)
	if err != nil {
		return unknown, nil
	}
	text := ExtractContent(doc).Text
	if strings.TrimSpace(text) == "" {
		return unknown, nil
	}
	maxBytes := r.MaxEvidenceBytes
	if maxBytes <= 0 {
		maxBytes = 12000
	}
	text = truncate(text, maxBytes)

	// 4. Grounded summarization: the model sees only this evidence text.
	raw, err := r.LLM.SummarizePublisher(ctx, registrableDomain, text)
	if err != nil {
		return unknown, nil
	}
	summary, err := llm.ValidatePublisherSummary(raw)
	if err != nil {
		return unknown, nil
	}

	return reputation.PublisherLeaning{
		Label:       summary.Leaning,
		Rationale:   summary.Description,
		EvidenceURL: url,
		Provider:    "research",
		Confidence:  confidence,
	}, nil
}

// pickPublisherEvidence chooses the most authoritative evidence candidate
// about the publisher and returns its URL plus a confidence level. It prefers
// independent references (Wikipedia, media-bias registries) over the
// publisher's own pages, and skips the publisher's article/home pages which
// say nothing about the publisher itself.
func pickPublisherEvidence(registrableDomain string, candidates []search.Candidate) (url, confidence string) {
	bestScore := -1
	for _, c := range candidates {
		u := strings.ToLower(c.URL)
		if u == "" {
			continue
		}
		score := 0
		conf := "low"
		switch {
		case strings.Contains(u, "wikipedia.org"):
			score, conf = 100, "high"
		case strings.Contains(u, "mediabiasfactcheck.com"),
			strings.Contains(u, "allsides.com"),
			strings.Contains(u, "adfontesmedia.com"):
			score, conf = 80, "medium"
		case strings.Contains(u, "/about"):
			// The publisher's own about page: useful but self-described.
			score, conf = 40, "low"
		case strings.Contains(u, registrableDomain):
			// The publisher's own article/home pages: not evidence about it.
			score = -1
		default:
			score, conf = 10, "low"
		}
		if score > bestScore {
			bestScore, url, confidence = score, c.URL, conf
		}
	}
	if bestScore < 0 {
		return "", "low"
	}
	return url, confidence
}
