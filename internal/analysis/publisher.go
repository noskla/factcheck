package analysis

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"factcheck/internal/llm"
	"factcheck/internal/reputation"
	"factcheck/internal/search"
)

// ResearchPublisher is a reputation.PublisherProvider that researches a
// domain's reputation online when the domain first appears. It searches the
// web from two angles (encyclopedic/about references and investigative
// ownership/funding/controversy angles), fetches the best independent
// evidence pages through the same SSRF-safe fetch boundary used for
// articles, and produces a grounded description + political leaning via the
// LLM.
//
// Grounding (PLAN.md §5.4): the model receives ONLY the fetched evidence
// text and is instructed to admit "unknown" rather than invent. The primary
// evidence URL is stored alongside the result. Any failure or absent
// evidence yields an "unknown" leaning — a research outage never fails the
// article analysis.
type ResearchPublisher struct {
	Search search.Provider
	Fetch  PageFetcher
	LLM    llm.Provider
	// MaxEvidenceBytes bounds the total evidence text sent to the model,
	// split across the fetched sources.
	MaxEvidenceBytes int
	// MaxSources bounds how many independent evidence pages are fetched.
	MaxSources int
}

// NewResearchPublisher builds a research-backed publisher provider from the
// same search, fetch, and LLM providers the pipeline uses.
func NewResearchPublisher(s search.Provider, f PageFetcher, l llm.Provider) *ResearchPublisher {
	return &ResearchPublisher{
		Search: s, Fetch: f, LLM: l,
		MaxEvidenceBytes: 60000,
		MaxSources:       3,
	}
}

// LookupPublisher researches the registrable domain and returns a grounded
// publisher assessment. It returns an "unknown" result (not an error) when
// evidence cannot be gathered, so callers can always persist a safe value.
func (r *ResearchPublisher) LookupPublisher(ctx context.Context, registrableDomain string) (reputation.PublisherLeaning, error) {
	unknown := reputation.PublisherLeaning{Label: "unknown", Provider: "research", Confidence: "low"}
	if r.Search == nil || r.Fetch == nil || r.LLM == nil || registrableDomain == "" {
		return unknown, nil
	}
	maxSources := r.MaxSources
	if maxSources <= 0 {
		maxSources = 3
	}
	maxBytes := r.MaxEvidenceBytes
	if maxBytes <= 0 {
		maxBytes = 60000
	}

	// 1. Find evidence about the publisher from two angles: encyclopedic and
	// about-style references, and investigative angles (ownership, funding,
	// bias ratings, controversies) that a generic "about" query misses.
	queries := []string{
		registrableDomain + " about wikipedia",
		registrableDomain + " ownership funding bias controversy",
	}
	seen := map[string]bool{}
	var candidates []search.Candidate
	for _, q := range queries {
		cs, err := r.Search.Search(ctx, q, 10)
		if err != nil {
			continue // a failed angle must not sink the other one
		}
		for _, c := range cs {
			k := strings.ToLower(strings.TrimSpace(c.URL))
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			candidates = append(candidates, c)
		}
	}
	if len(candidates) == 0 {
		return unknown, nil
	}

	// 2. Rank candidates and keep the best independent sources on distinct
	// hosts, so the research compares references instead of reading one page.
	selected := rankPublisherEvidence(registrableDomain, candidates, maxSources)
	if len(selected) == 0 {
		return unknown, nil
	}

	// 3. Fetch each source through the SSRF-safe boundary (same robots,
	// reputation, and content checks as any other fetched page) and build a
	// combined evidence text. Each source is excerpted investigatively: the
	// lead plus the passages about ownership, funding, political ties, and
	// controversies, wherever they appear in the page.
	perSource := maxBytes / len(selected)
	if perSource <= 0 {
		perSource = maxBytes
	}
	var evidence strings.Builder
	var fetched []evidenceSource
	for _, s := range selected {
		doc, err := r.Fetch.FetchGET(ctx, s.URL)
		if err != nil {
			continue
		}
		text := ExtractContent(doc).Text
		if strings.TrimSpace(text) == "" {
			continue
		}
		excerpt := investigativeExcerpt(text, perSource)
		if excerpt == "" {
			continue
		}
		fmt.Fprintf(&evidence, "=== SOURCE: %s ===\n%s\n\n", s.URL, excerpt)
		fetched = append(fetched, s)
	}
	if len(fetched) == 0 {
		return unknown, nil
	}

	// 4. Grounded investigation: the model sees only the fetched evidence.
	raw, err := r.LLM.SummarizePublisher(ctx, registrableDomain, evidence.String())
	if err != nil {
		return unknown, nil
	}
	summary, err := llm.ValidatePublisherSummary(raw)
	if err != nil {
		return unknown, nil
	}

	primary := fetched[0]
	return reputation.PublisherLeaning{
		Label:       summary.Leaning,
		Rationale:   summary.Description,
		EvidenceURL: primary.URL,
		Provider:    "research",
		Confidence:  primary.Confidence,
	}, nil
}

// evidenceSource is one ranked evidence page about a publisher.
type evidenceSource struct {
	URL        string
	Confidence string
	score      int
}

// rankPublisherEvidence scores candidates by authority, sorts best-first, and
// returns up to maxN sources on distinct hosts. It prefers independent
// references (Wikipedia, media-bias registries) over the publisher's own
// pages, and skips the publisher's article/home pages which say nothing
// about the publisher itself.
func rankPublisherEvidence(registrableDomain string, candidates []search.Candidate, maxN int) []evidenceSource {
	if maxN <= 0 {
		maxN = 3
	}
	scored := make([]evidenceSource, 0, len(candidates))
	for _, c := range candidates {
		u := strings.ToLower(strings.TrimSpace(c.URL))
		if u == "" {
			continue
		}
		score, conf := 0, "low"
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
			continue
		default:
			score, conf = 10, "low"
		}
		scored = append(scored, evidenceSource{URL: c.URL, Confidence: conf, score: score})
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].score > scored[j].score })

	out := make([]evidenceSource, 0, maxN)
	seenHosts := map[string]bool{}
	seenURLs := map[string]bool{}
	for _, s := range scored {
		if len(out) >= maxN {
			break
		}
		key := strings.ToLower(s.URL)
		if seenURLs[key] {
			continue
		}
		if h := strings.ToLower(hostOf(s.URL)); h != "" {
			if seenHosts[h] {
				continue
			}
			seenHosts[h] = true
		}
		seenURLs[key] = true
		out = append(out, s)
	}
	return out
}

// investigativeKeywords are lowercase stems marking passages likely to carry
// ownership, funding, political-tie, or controversy details about a
// publisher — the details a generic lead-only summary misses.
var investigativeKeywords = []string{
	"ownership", "owned by", "owner", "owns ",
	"funding", "funded", "funder",
	"government", "ministry", "minister",
	"political", "party", "parties",
	"oligarch", "billionaire",
	"propaganda", "controversy", "controversies", "criticism", "criticised", "criticized",
	"bias", "leaning",
	"affiliat", "donor", "sponsor",
	"subsidiary", "parent company",
	"chief executive", "ceo", "founder",
	"investor", "stake",
	"state-owned", "state owned", "public broadcaster",
}

// hitWindow is one merged cluster of keyword hits with its hit count as
// score. Dense clusters mark the most investigative passages of a page.
type hitWindow struct {
	start int
	end   int
	score int
}

// maxWindowBytes caps a merged window so a single dense cluster cannot
// consume the whole excerpt budget.
const maxWindowBytes = 2000

// investigativeExcerpt returns text unchanged when it fits maxBytes.
// Otherwise it keeps the lead (first third of the budget) plus the most
// investigative passages of the remaining text: keyword hits are merged into
// windows scored by hit density, and the highest-scoring windows win the
// budget regardless of where they appear in the page — so ownership and
// controversy sections deep in an article are not lost to lead-only
// truncation or to earlier, less relevant keyword hits. Selected windows are
// emitted in document order, separated by a "[...]" marker so the model knows
// the text is excerpted.
func investigativeExcerpt(text string, maxBytes int) string {
	text = sanitizeText(strings.TrimSpace(text))
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text
	}
	lead := cutBytes(text, maxBytes/3)
	rest := text[len(lead):]
	budget := maxBytes - len(lead)
	lower := strings.ToLower(rest)

	// Collect every keyword hit in the rest of the text.
	var hits []int
	for pos := 0; pos < len(rest); {
		idx := nextInvestigativeHit(lower, pos)
		if idx < 0 {
			break
		}
		hits = append(hits, idx)
		pos = idx + 1
	}

	// Merge hits into scored windows, best first.
	windows := mergeHitWindows(hits, len(rest))
	sort.SliceStable(windows, func(i, j int) bool {
		if windows[i].score != windows[j].score {
			return windows[i].score > windows[j].score
		}
		return windows[i].start < windows[j].start
	})

	// Select the best windows that fully fit the remaining budget.
	const marker = "\n[...]\n"
	var selected []hitWindow
	used := 0
	for _, w := range windows {
		if used+len(marker)+(w.end-w.start) > budget {
			continue // a smaller window further down may still fit
		}
		selected = append(selected, w)
		used += len(marker) + (w.end - w.start)
	}
	// Emit in document order so the model reads coherent passages.
	sort.Slice(selected, func(i, j int) bool { return selected[i].start < selected[j].start })

	var b strings.Builder
	b.WriteString(lead)
	for _, w := range selected {
		start, end := w.start, w.end
		// Align window boundaries to UTF-8 rune starts.
		for start > 0 && start < len(rest) && !utf8.RuneStart(rest[start]) {
			start--
		}
		for end > start && end < len(rest) && !utf8.RuneStart(rest[end]) {
			end--
		}
		b.WriteString(marker)
		b.WriteString(rest[start:end])
	}
	return b.String()
}

// mergeHitWindows clusters sorted hit offsets into windows of
// ±halfWindow bytes around each hit, merging overlapping windows and
// counting the hits in each cluster as its score.
func mergeHitWindows(hits []int, textLen int) []hitWindow {
	const halfWindow = 400
	var wins []hitWindow
	for _, h := range hits {
		start := h - halfWindow
		if start < 0 {
			start = 0
		}
		end := h + halfWindow
		if end > textLen {
			end = textLen
		}
		if len(wins) > 0 && start <= wins[len(wins)-1].end {
			w := &wins[len(wins)-1]
			if end > w.end {
				w.end = end
			}
			if w.end-w.start > maxWindowBytes {
				w.end = w.start + maxWindowBytes
			}
			w.score++
			continue
		}
		wins = append(wins, hitWindow{start: start, end: end, score: 1})
	}
	return wins
}

// nextInvestigativeHit returns the offset of the earliest keyword hit at or
// after from, or -1 when the rest of the text has none.
func nextInvestigativeHit(lower string, from int) int {
	best := -1
	for _, kw := range investigativeKeywords {
		i := strings.Index(lower[from:], kw)
		if i < 0 {
			continue
		}
		i += from
		if best < 0 || i < best {
			best = i
		}
	}
	return best
}

// cutBytes truncates s to at most n bytes without splitting a UTF-8 rune.
func cutBytes(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n <= 0 {
		return ""
	}
	cut := s[:n]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}
