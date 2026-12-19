package analysis

import (
	"encoding/json"
	"strings"
	"testing"

	"factcheck/internal/fetcher"
)

// nextStateJSON returns the __NEXT_DATA__ JSON payload modeling a Next.js /
// Apollo SPA article (content.blocks[].text), with a related article that has
// no blocks. Built with json.Marshal to guarantee validity.
func nextStateJSON() string {
	blocks := make([]map[string]any, 30)
	for i := range blocks {
		blocks[i] = map[string]any{
			"text": "To jest kolejna teza artykulu o Grzegorzu Braunie i jego dzialaniach politycznych w parlamencie.",
			"type": "unstyled",
		}
	}
	payload := map[string]any{
		"props": map[string]any{
			"pageProps": map[string]any{
				"apolloState": map[string]any{
					"content:abc": map[string]any{
						"title":      "Lista grzechow Grzegorza Brauna",
						"lead":       "Krotki lead artykulu.",
						"seo_fields": map[string]any{"slug": "lista-grzechow"},
						"content":    map[string]any{"blocks": blocks, "entityMap": map[string]any{}},
					},
					"content:related1": map[string]any{
						"title":   "Inny artykul",
						"lead":    "Powiazany lead bez blokow.",
						"content": map[string]any{"blocks": []any{}, "entityMap": map[string]any{}},
					},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// nextJSONFixture models a Next.js/Apollo SPA page where the article body
// lives in __NEXT_DATA__ and the visible HTML is only navigation — the
// oko.press failure mode.
func nextJSONFixture() string {
	return `<html><head><title>Lista grzechow</title></head><body>` +
		`<nav>Audio Menu Login Support Topics Categories Multimedia</nav>` +
		`<script id="__NEXT_DATA__" type="application/json">` + nextStateJSON() +
		`</script></body></html>`
}

func TestExtractContentStateJSON(t *testing.T) {
	doc := &fetcher.Document{
		URL: "https://oko.press/lista-grzechow", StatusCode: 200,
		ContentType: "text/html", Body: []byte(nextJSONFixture()),
		Header: map[string][]string{},
	}
	got := ExtractContent(doc)
	if got.Method != "state-json" {
		t.Fatalf("method = %q, want state-json (HTML is only nav)", got.Method)
	}
	if !strings.Contains(got.Title, "Grzegorza Brauna") {
		t.Errorf("title = %q, want article title", got.Title)
	}
	if len([]rune(got.Text)) < minProseRunes {
		t.Fatalf("text too short: %d chars", len([]rune(got.Text)))
	}
	if !strings.Contains(got.Text, "Grzegorzu Braunie") {
		t.Error("article body text missing")
	}
	// The related article (no blocks) must not dominate.
	if strings.Contains(got.Text, "Powiazany lead") {
		t.Error("related-article lead leaked into main article text")
	}
}

func TestExtractContentJSONLD(t *testing.T) {
	body := `<html><head>` +
		`<script type="application/ld+json">{"@context":"https://schema.org","@type":"NewsArticle","headline":"JSONLD Title","articleBody":"` +
		strings.Repeat("Full article body from structured data. ", 20) + `"}</script>` +
		`</head><body><nav>nav</nav></body></html>`
	doc := &fetcher.Document{StatusCode: 200, ContentType: "text/html", Body: []byte(body), Header: map[string][]string{}}
	got := ExtractContent(doc)
	if got.Method != "jsonld" {
		t.Fatalf("method = %q, want jsonld", got.Method)
	}
	if got.Title != "JSONLD Title" {
		t.Errorf("title = %q", got.Title)
	}
	if !strings.Contains(got.Text, "Full article body from structured data.") {
		t.Error("articleBody missing")
	}
}

func TestExtractContentPrefersLargerStateOverThinHTML(t *testing.T) {
	// HTML has some text (>= threshold) but the state JSON has the real,
	// larger article body. The larger structured body must win.
	thinHTML := `<html><head><title>t</title></head><body><article>` +
		strings.Repeat("caption credit photo. ", 40) +
		`</article><script id="__NEXT_DATA__" type="application/json">` + nextStateJSON() + `</script></body></html>`
	doc := &fetcher.Document{
		StatusCode: 200, ContentType: "text/html",
		Body:   []byte(thinHTML),
		Header: map[string][]string{},
	}
	got := ExtractContent(doc)
	// state-json body (~30 long blocks) exceeds the thin HTML captions.
	if got.Method != "state-json" {
		t.Fatalf("method = %q, want state-json to dominate thin HTML", got.Method)
	}
}

func TestExtractContentEmptyPage(t *testing.T) {
	doc := &fetcher.Document{StatusCode: 200, ContentType: "text/html", Body: []byte(`<html><body></body></html>`), Header: map[string][]string{}}
	got := ExtractContent(doc)
	if len([]rune(got.Text)) >= minProseRunes {
		t.Fatalf("empty page must not yield prose, got %d chars", len([]rune(got.Text)))
	}
}

func TestBuildSearchQueryUsesTitleAndContent(t *testing.T) {
	q := buildSearchQuery("Grzegorz Braun list of sins", "Leading paragraph about the topic. "+strings.Repeat("more ", 200))
	if !strings.Contains(q, "Grzegorz Braun list of sins") {
		t.Errorf("query must lead with the title, got %q", q)
	}
	if len(q) > 500 {
		t.Errorf("query too long: %d", len(q))
	}
}

func TestBuildSearchQueryEmptyTitle(t *testing.T) {
	q := buildSearchQuery("", strings.Repeat("content ", 100))
	if len(q) == 0 || len(q) > 500 {
		t.Errorf("query with empty title: len=%d", len(q))
	}
}
