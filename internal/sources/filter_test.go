package sources

import (
	"testing"

	"factcheck/internal/search"
)

func TestKeyTerms(t *testing.T) {
	terms := KeyTerms("Lista grzechów Grzegorza Brauna. Grzeszył mową, uczynkiem i siekieromłotem")
	joined := ""
	for _, t := range terms {
		joined += t + " "
	}
	for _, want := range []string{"grzechów", "grzegorza", "brauna", "grzeszył", "siekieromłotem"} {
		if !contains(terms, want) {
			t.Errorf("KeyTerms missing %q (got %v)", want, terms)
		}
	}
	// Stopwords and short words excluded.
	for _, bad := range []string{"i", "the", "and", "się"} {
		if contains(terms, bad) {
			t.Errorf("KeyTerms should exclude %q (got %v)", bad, terms)
		}
	}
	_ = joined
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestIsUtilityURL(t *testing.T) {
	cases := map[string]bool{
		// Utility/security pages are filtered.
		"https://example.com/search?q=x":      true,
		"https://example.com/login":           true,
		"https://example.com/cart":            true,
		"https://example.com/wp-json/wp/v2":   true,
		"https://example.com/feed":            true,
		"https://example.com/api/v1/articles": true,
		"https://example.com/sitemap.xml":     false, // ".xml" suffix, not a path segment
		"not-a-url":                           true,  // unparseable
		// Content-section pages are NOT filtered: sources need not be articles.
		"https://oko.press/kategoria/multimedia": false,
		"https://oko.press/audio":                false,
		"https://oko.press/15procent":            false, // article-like slug
		"https://example.com/tag/politics":       false,
		"https://example.com/author/jane":        false,
		"https://example.com/news/real-article":  false,
		"https://example.com/category/news":      false,
		"https://example.com/page/2":             false,
		"https://example.com/archive/2026":       false,
	}
	for url, want := range cases {
		if got := IsUtilityURL(url); got != want {
			t.Errorf("IsUtilityURL(%q) = %v, want %v", url, got, want)
		}
	}
}

func TestFilterCandidatesExcludesSameDomainAndUtility(t *testing.T) {
	ctx := FilterContext{
		ArticleTitle:             "Grzegorz Braun list of sins",
		ArticleRegistrableDomain: "oko.press",
	}
	candidates := []search.Candidate{
		{URL: "https://oko.press/kategoria/multimedia", Title: "Multimedia", Snippet: "Grzegorz Braun"},        // same domain - excluded for independence
		{URL: "https://oko.press/audio", Title: "Audio", Snippet: "Grzegorz Braun"},                            // same domain - excluded for independence
		{URL: "https://oko.press/inne-artykul", Title: "Inny", Snippet: "Grzegorz Braun"},                      // same domain (article) - excluded for independence
		{URL: "https://tvn24.pl/braun-grzegorz", Title: "Grzegorz Braun", Snippet: "Braun w sejmie"},           // relevant, independent, article
		{URL: "https://wikipedia.org/wiki/Grzegorz_Braun", Title: "Grzegorz Braun", Snippet: "Braun polityk"},  // relevant, independent
		{URL: "https://example.com/unrelated", Title: "Cooking recipes", Snippet: "How to bake bread"},         // unrelated
		{URL: "https://independent.example.org/category/news", Title: "Grzegorz Braun", Snippet: "Braun news"}, // content-section URL, independent, relevant
		{URL: "https://independent.example.org/login", Title: "Grzegorz Braun", Snippet: "Braun login"},        // utility URL - excluded
	}
	got := FilterCandidates(candidates, ctx, 1)
	for _, c := range got {
		if c.URL == "https://oko.press/kategoria/multimedia" || c.URL == "https://oko.press/audio" {
			t.Errorf("same-domain %q must be excluded", c.URL)
		}
		if c.URL == "https://oko.press/inne-artykul" {
			t.Errorf("same-domain article %q must be excluded (independence)", c.URL)
		}
		if c.URL == "https://independent.example.org/login" {
			t.Errorf("utility URL %q must be excluded", c.URL)
		}
	}
	// Relevant independent sources must be kept.
	kept := map[string]bool{}
	for _, c := range got {
		kept[c.URL] = true
	}
	if !kept["https://tvn24.pl/braun-grzegorz"] {
		t.Error("relevant independent source tvn24 must be kept")
	}
	if !kept["https://wikipedia.org/wiki/Grzegorz_Braun"] {
		t.Error("relevant independent source wikipedia must be kept")
	}
	// Content-section URLs from independent domains are kept: sources need
	// not be articles.
	if !kept["https://independent.example.org/category/news"] {
		t.Error("independent content-section URL must be kept (sources need not be articles)")
	}
	// Unrelated source should be dropped when enough relevant ones exist.
	if kept["https://example.com/unrelated"] {
		t.Error("topically unrelated source must be dropped when relevant ones exist")
	}
}

func TestFilterCandidatesRelaxesWhenTooFewRelevant(t *testing.T) {
	ctx := FilterContext{ArticleTitle: "Grzegorz Braun", ArticleRegistrableDomain: "oko.press"}
	candidates := []search.Candidate{
		{URL: "https://a.example.com/x", Title: "Unrelated A", Snippet: "nothing matching"},
		{URL: "https://b.example.com/y", Title: "Unrelated B", Snippet: "nothing matching"},
	}
	// minKeep=3 but only 2 independent candidates and none relevant: relaxed
	// pass keeps the independent article candidates rather than emptying.
	got := FilterCandidates(candidates, ctx, 3)
	if len(got) != 2 {
		t.Fatalf("relaxed pass should keep independent candidates, got %d", len(got))
	}
}

func TestRelevanceScoreMatchesInflectedForms(t *testing.T) {
	// Polish inflection: the article term "militaryzacja" (nominative) must
	// match a snippet containing "militaryzacji" (genitive). Whole-word
	// substring matching would miss this; stem matching must not.
	cand := search.Candidate{Title: "Raport", Snippet: "o militaryzacji granicy i pushbackach"}
	if got := relevanceScore(cand, []string{"militaryzacja"}); got != 1 {
		t.Fatalf("inflected form should match via stem, got score %d", got)
	}
	if got := relevanceScore(cand, []string{"granicy"}); got != 1 {
		t.Fatalf("inflected form granicy/granicą should match via stem, got score %d", got)
	}
	// Unrelated terms still score zero.
	if got := relevanceScore(cand, []string{"photosynthesis"}); got != 0 {
		t.Fatalf("unrelated term should score 0, got %d", got)
	}
}
