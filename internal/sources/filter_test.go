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

func TestIsNonArticleURL(t *testing.T) {
	cases := map[string]bool{
		"https://oko.press/kategoria/multimedia": true,
		"https://oko.press/audio":                true,
		"https://oko.press/15procent":            false, // article-like slug
		"https://example.com/tag/politics":       true,
		"https://example.com/author/jane":        true,
		"https://example.com/news/real-article":  false,
		"https://example.com/category/news":      true,
		"https://example.com/search?q=x":         true,
		"https://example.com/page/2":             true,
	}
	for url, want := range cases {
		if got := IsNonArticleURL(url); got != want {
			t.Errorf("IsNonArticleURL(%q) = %v, want %v", url, got, want)
		}
	}
}

func TestFilterCandidatesExcludesSameDomainAndNonArticles(t *testing.T) {
	ctx := FilterContext{
		ArticleTitle:             "Grzegorz Braun list of sins",
		ArticleRegistrableDomain: "oko.press",
	}
	candidates := []search.Candidate{
		{URL: "https://oko.press/kategoria/multimedia", Title: "Multimedia", Snippet: "Grzegorz Braun"},       // same domain + non-article
		{URL: "https://oko.press/audio", Title: "Audio", Snippet: "Grzegorz Braun"},                           // same domain + non-article
		{URL: "https://oko.press/inne-artykul", Title: "Inny", Snippet: "Grzegorz Braun"},                     // same domain (article) - excluded for independence
		{URL: "https://tvn24.pl/braun-grzegorz", Title: "Grzegorz Braun", Snippet: "Braun w sejmie"},          // relevant, independent, article
		{URL: "https://wikipedia.org/wiki/Grzegorz_Braun", Title: "Grzegorz Braun", Snippet: "Braun polityk"}, // relevant, independent
		{URL: "https://example.com/unrelated", Title: "Cooking recipes", Snippet: "How to bake bread"},        // unrelated
	}
	got := FilterCandidates(candidates, ctx, 1)
	for _, c := range got {
		if c.URL == "https://oko.press/kategoria/multimedia" || c.URL == "https://oko.press/audio" {
			t.Errorf("same-domain non-article %q must be excluded", c.URL)
		}
		if c.URL == "https://oko.press/inne-artykul" {
			t.Errorf("same-domain article %q must be excluded (independence)", c.URL)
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
