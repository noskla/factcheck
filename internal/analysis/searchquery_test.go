package analysis

import (
	neturl "net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBuildSearchQueryDecodesEntities(t *testing.T) {
	q := buildSearchQuery("Cuban Parliament Warns of &#x22;Significant Loss&#x22; &amp; More", "body")
	if strings.Contains(q, "&#x22;") || strings.Contains(q, "&amp;") {
		t.Fatalf("query still contains HTML entities: %q", q)
	}
	if !strings.Contains(q, `"Significant Loss"`) {
		t.Fatalf("expected decoded quotes in query: %q", q)
	}
}

func TestBuildSearchQueryRespectsBudgets(t *testing.T) {
	longTitle := strings.Repeat("word ", 200)
	longText := strings.Repeat("lorem ipsum dolor sit amet ", 200)
	q := buildSearchQuery(longTitle, longText)
	if n := len(strings.Fields(q)); n > maxQueryWords {
		t.Fatalf("query has %d words, exceeds budget %d", n, maxQueryWords)
	}
	if n := len(neturl.QueryEscape(q)); n > maxQueryEncodedBytes {
		t.Fatalf("encoded query is %d bytes, exceeds budget %d", n, maxQueryEncodedBytes)
	}
}

func TestBuildSearchQueriesMultipleAngles(t *testing.T) {
	title := "Cuban Parliament Warns of Significant Loss"
	queries := buildSearchQueries(title, "Leading excerpt body. More detail follows here. ")
	if len(queries) != 5 {
		t.Fatalf("expected 5 search angles, got %d: %v", len(queries), queries)
	}
	seen := map[string]bool{}
	for _, q := range queries {
		if strings.TrimSpace(q) == "" || seen[q] {
			t.Fatalf("empty or duplicate query in %v", queries)
		}
		seen[q] = true
	}
	if queries[1] != title {
		t.Fatalf("title-only angle = %q, want %q", queries[1], title)
	}
	if queries[2] != "cuban parliament warns significant loss" {
		t.Fatalf("key-terms angle = %q", queries[2])
	}
	if queries[3] != "cuban parliament warns significant loss fact check" {
		t.Fatalf("fact-check angle = %q", queries[3])
	}
	if queries[4] != "Leading excerpt body." {
		t.Fatalf("leading-sentence angle = %q", queries[4])
	}
}

func TestBuildSearchQueriesEmpty(t *testing.T) {
	if q := buildSearchQueries("", ""); len(q) != 0 {
		t.Fatalf("expected no queries for empty input, got %v", q)
	}
}

func TestBuildSearchQueryTruncatesAtWordBoundary(t *testing.T) {
	// A title whose words would exceed the byte budget mid-word.
	title := strings.Repeat("supercalifragilisticexpialidocious ", 20)
	q := buildSearchQuery(title, "")
	if q != strings.TrimSpace(q) {
		t.Fatalf("query has leading/trailing space: %q", q)
	}
	// Must not end mid-word: last char should be a letter, and the query should
	// be a prefix of whole words from the title.
	if strings.HasSuffix(q, " ") {
		t.Fatalf("query ends with space (mid-word cut): %q", q)
	}
	for _, w := range strings.Fields(q) {
		if !strings.HasPrefix("supercalifragilisticexpialidocious", w) && w != "supercalifragilisticexpialidocious" {
			t.Fatalf("query contains partial word %q", w)
		}
	}
}

func TestBuildSearchQueryEmptyTitleFallsBackToText(t *testing.T) {
	q := buildSearchQuery("", "  Some   body\n\ttext  here ")
	if !strings.Contains(q, "Some body text here") {
		t.Fatalf("expected fallback to body text, got %q", q)
	}
	if strings.Contains(q, "  ") || strings.Contains(q, "\n") || strings.Contains(q, "\t") {
		t.Fatalf("whitespace not collapsed: %q", q)
	}
}

func TestBuildSearchQueryEmpty(t *testing.T) {
	if q := buildSearchQuery("", "   "); q != "" {
		t.Fatalf("expected empty query, got %q", q)
	}
}

func TestBuildSearchQueryValidUTF8(t *testing.T) {
	q := buildSearchQuery("Café naïve résumé", "unicode text")
	if !utf8.ValidString(q) {
		t.Fatalf("query is not valid UTF-8: %q", q)
	}
}

// Regression: the cubaheadlines article previously produced a ~417-byte query
// with undecoded entities that Staan rejected with HTTP 400.
func TestBuildSearchQueryCubaArticleWithinBudget(t *testing.T) {
	title := "Cuban Parliament Warns of &#x22;Significant Loss of Life&#x22; if U.S. Initiates Military Intervention on the Island"
	text := "The National Assembly of People's Power in Cuba issued a stern warning on Thursday about the severe consequences of a potential U.S. military operation against the island. They stated that such an action would lead to \"significant loss of Cuban and American lives,\" and reaffirmed the regime's readiness to respond with full force."
	q := buildSearchQuery(title, text)
	if n := len(neturl.QueryEscape(q)); n > maxQueryEncodedBytes {
		t.Fatalf("encoded query %d bytes exceeds budget %d: %q", n, maxQueryEncodedBytes, q)
	}
	if strings.Contains(q, "&#x22;") {
		t.Fatalf("query still contains entities: %q", q)
	}
	t.Logf("cuba query (%d bytes encoded, %d words): %q", len(neturl.QueryEscape(q)), len(strings.Fields(q)), q)
}
