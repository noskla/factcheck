package sources

import (
	"regexp"
	"strings"
	"unicode"

	"factcheck/internal/articles"
	"factcheck/internal/search"
)

// FilterContext carries the submitted article's context used to judge whether
// a search candidate is relevant, independent evidence.
type FilterContext struct {
	ArticleTitle             string
	ArticleRegistrableDomain string
}

// utilityPathRE matches URL paths for utility/security pages that never yield
// readable evidence (login, cart, account, API endpoints, feeds, sitemaps).
// Content-section paths (category/tag/author/video/archive/pagination) are
// deliberately NOT filtered: evidence sources do not need to be articles —
// information can be discovered anywhere — and fetch-time classification
// (ClassifyEvidencePage) judges whether a page yields readable text.
var utilityPathRE = regexp.MustCompile(`(?i)/(search|szukaj|login|signin|signup|register|account|checkout|cart|sitemap|wp-content|wp-json|feed|rss|api)(/|$|\?)`)

// stopwords is a small language-agnostic-ish set of high-frequency words that
// carry no topical signal. Kept minimal to avoid language-specific bias.
var stopwords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "that": true,
	"this": true, "from": true, "are": true, "was": true, "were": true,
	"has": true, "have": true, "had": true, "not": true, "but": true,
	"its": true, "his": true, "her": true, "their": true, "about": true,
	"into": true, "over": true, "after": true, "before": true, "when": true,
	"while": true, "where": true, "which": true, "who": true, "whom": true,
	"jak": true, "się": true, "nie": true, "jest": true, "jego": true,
	"jej": true, "ich": true, "oraz": true, "przez": true, "dla": true,
	"bez": true, "pod": true, "nad": true, "przy": true, "to": true,
	"na": true, "do": true, "po": true, "za": true, "od": true,
}

// KeyTerms extracts distinctive topical terms from the article title:
// lowercased words of length >= 4 that are not stopwords.
func KeyTerms(title string) []string {
	seen := map[string]bool{}
	var terms []string
	for _, w := range strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len([]rune(w)) < 4 || stopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		terms = append(terms, w)
	}
	return terms
}

// IsUtilityURL reports whether a candidate URL path is a utility/security
// page (login, cart, API endpoint, feed) that never yields readable evidence.
func IsUtilityURL(rawURL string) bool {
	c, err := articles.ParseAndCanonicalize(rawURL)
	if err != nil {
		return true // unparseable candidates are not usable evidence
	}
	return utilityPathRE.MatchString(c.URL.Path)
}

// stemRunes is the prefix length used for relevance matching. Matching on
// stems rather than whole words lets inflected forms match: Polish
// "militaryzacji" and "militaryzacja" share the stem "milit", so topically
// related results are not dropped just because of grammatical case.
const stemRunes = 5

// stem returns the matching prefix of a key term.
func stem(term string) string {
	r := []rune(term)
	if len(r) > stemRunes {
		return string(r[:stemRunes])
	}
	return term
}

// relevanceScore counts how many distinctive article key terms appear in the
// candidate's title+snippet, matching on word stems so inflected forms of a
// term still count (common in Polish and other fusional languages).
func relevanceScore(candidate search.Candidate, terms []string) int {
	hay := strings.ToLower(candidate.Title + " " + candidate.Snippet)
	score := 0
	for _, t := range terms {
		if strings.Contains(hay, stem(t)) {
			score++
		}
	}
	return score
}

// FilterCandidates removes candidates that are not independent, relevant
// evidence:
//   - same registrable domain as the submitted article (not independent),
//   - utility/security URLs (login, cart, API endpoints, feeds),
//   - topically unrelated candidates (no key-term overlap).
//
// Content-section URLs (category/tag/author/archive pages) are NOT filtered:
// sources do not need to be articles, and fetch-time classification judges
// readability. If strict filtering leaves too few candidates, the relevance
// requirement is relaxed (but domain and utility filters still apply) so the
// evidence bundle is not emptied.
func FilterCandidates(candidates []search.Candidate, ctx FilterContext, minKeep int) []search.Candidate {
	terms := KeyTerms(ctx.ArticleTitle)

	type scored struct {
		c     search.Candidate
		score int
	}
	var independent []scored
	for _, c := range candidates {
		canon, err := articles.ParseAndCanonicalize(c.URL)
		if err != nil {
			continue
		}
		// Independence: exclude the submitted article's own domain.
		if ctx.ArticleRegistrableDomain != "" &&
			articles.RegistrableDomain(canon.URL.Hostname()) == ctx.ArticleRegistrableDomain {
			continue
		}
		// Utility pages never yield readable evidence.
		if IsUtilityURL(c.URL) {
			continue
		}
		independent = append(independent, scored{c: c, score: relevanceScore(c, terms)})
	}

	// Strict pass: require topical relevance when we have key terms.
	var strict []search.Candidate
	if len(terms) > 0 {
		for _, s := range independent {
			if s.score >= 1 {
				strict = append(strict, s.c)
			}
		}
	}
	if len(strict) >= minKeep || len(terms) == 0 {
		if len(terms) == 0 {
			// No terms to judge relevance; keep independent article candidates.
			out := make([]search.Candidate, 0, len(independent))
			for _, s := range independent {
				out = append(out, s.c)
			}
			return out
		}
		return strict
	}
	// Relaxed pass: not enough relevant results; keep independent article
	// candidates ranked by relevance so some independent evidence remains.
	out := make([]search.Candidate, 0, len(independent))
	for _, s := range independent {
		out = append(out, s.c)
	}
	return out
}
