package analysis

import (
	"fmt"
	"strings"
	"testing"

	"factcheck/internal/fetcher"
)

func doc(status int, contentType, body string) *fetcher.Document {
	return &fetcher.Document{
		URL: "https://example.com/a", StatusCode: status,
		ContentType: contentType, Body: []byte(body),
		Header: map[string][]string{},
	}
}

// longArticle is well above the minProseRunes threshold of real prose.
var longArticle = `<html><head><title>Real News</title></head><body><article>` +
	strings.Repeat("This is a real article with substantial content about current events and verified facts. ", 12) +
	`</article></body></html>`

func TestClassifyPage(t *testing.T) {
	tests := []struct {
		name        string
		doc         *fetcher.Document
		wantReason  string // empty means success
		wantArticle bool
	}{
		{name: "valid article", doc: doc(200, "text/html", longArticle), wantArticle: true},
		{name: "404 unavailable", doc: doc(404, "text/html", "not found"), wantReason: ReasonUnavailable},
		{name: "410 unavailable", doc: doc(410, "text/html", "gone"), wantReason: ReasonUnavailable},
		{name: "500 unavailable", doc: doc(500, "text/html", "error"), wantReason: ReasonUnavailable},
		{name: "paywall signal", doc: doc(200, "text/html", `<html><body>paywall: subscription required to continue reading this article</body></html>`), wantReason: ReasonPaywall},
		{name: "login wall", doc: doc(200, "text/html", `<html><body>please log in to continue reading the full article</body></html>`), wantReason: ReasonPaywall},
		{name: "paywall meta tag", doc: doc(200, "text/html", `<html><head><meta name="citation_paywall" content="true"></head><body>`+strings.Repeat("article text ", 60)+`</body></html>`), wantReason: ReasonPaywall},
		// Regression: citation attributes describing a *referenced* source's
		// paywall must not flag the page itself (Wikipedia-style citations).
		{name: "citation attribute is not a page paywall", doc: doc(200, "text/html", `<html><body><article>`+strings.Repeat("Real article text. ", 40)+`<cite><span title="Paid subscription required"><a href="https://nature.com/x">Referenced title</a></span></cite></article></body></html>`), wantArticle: true},
		{name: "403 with paywall signal", doc: doc(403, "text/html", `<html><body>subscriber-only content</body></html>`), wantReason: ReasonPaywall},
		{name: "403 without paywall", doc: doc(403, "text/html", `<html><body>forbidden</body></html>`), wantReason: ReasonUnavailable},
		{name: "empty body unprocessable", doc: doc(200, "text/html", ``), wantReason: ReasonUnprocessable},
		// Boilerplate-only page (navigation) must be rejected, not analyzed.
		{name: "navigation boilerplate rejected", doc: doc(200, "text/html", `<html><body><nav>Audio Menu Login Support Topics Categories Multimedia</nav></body></html>`), wantReason: ReasonUnprocessable},
		{name: "too little text rejected", doc: doc(200, "text/html", `<html><body><article>hi</article></body></html>`), wantReason: ReasonUnprocessable},
		{name: "login page not article", doc: doc(200, "text/html", `<html><head><title>Login</title></head><body>`+strings.Repeat("sign in ", 60)+`</body></html>`), wantReason: ReasonNotAnArticle},
		{name: "pdf not article", doc: doc(200, "application/pdf", "%PDF-1.4 binary"), wantReason: ReasonNotAnArticle},
		// Declared page-type verification: a text-heavy feed must be
		// rejected even when its prose volume passes the thresholds.
		{name: "og:type website feed rejected despite prose", doc: doc(200, "text/html", `<html><head>`+
			`<meta property="og:type" content="website">`+
			`<script type="application/ld+json">{"@type":"WebSite","name":"Feed"}</script>`+
			`</head><body>`+strings.Repeat("User post text with substantial content. ", 40)+`</body></html>`), wantReason: ReasonNotAnArticle},
		{name: "og:type website attribute order variant rejected", doc: doc(200, "text/html", `<html><head>`+
			`<meta content="website" property="og:type">`+
			`</head><body>`+strings.Repeat("Feed entry text with substantial content. ", 40)+`</body></html>`), wantReason: ReasonNotAnArticle},
		{name: "JSON-LD ItemList rejected", doc: doc(200, "text/html", `<html><head>`+
			`<script type="application/ld+json">{"@type":"ItemList","itemListElement":[]}</script>`+
			`</head><body>`+strings.Repeat("Listing entry text with substantial content. ", 40)+`</body></html>`), wantReason: ReasonNotAnArticle},
		{name: "og:type article accepted", doc: doc(200, "text/html", `<html><head>`+
			`<meta property="og:type" content="article">`+
			`</head><body><article>`+strings.Repeat("Real article text with verified facts. ", 40)+`</article></body></html>`), wantArticle: true},
		// Regression: article-ish declarations win over og:type=website.
		// Wikipedia articles declare og:type=website next to JSON-LD Article.
		{name: "wikipedia-style og website plus JSON-LD Article accepted", doc: doc(200, "text/html", `<html><head>`+
			`<meta property="og:type" content="website">`+
			`<script type="application/ld+json">{"@type":"Article","headline":"Euronews"}</script>`+
			`</head><body>`+strings.Repeat("Encyclopedic article text with verified facts. ", 40)+`</body></html>`), wantArticle: true},
		{name: "og website plus JSON-LD NewsArticle accepted", doc: doc(200, "text/html", `<html><head>`+
			`<meta property="og:type" content="website">`+
			`<script type="application/ld+json">{"@type":"NewsArticle","headline":"Link"}</script>`+
			`</head><body>`+strings.Repeat("Link page text with substantial content. ", 40)+`</body></html>`), wantArticle: true},
		{name: "JSON-LD array type with Article accepted", doc: doc(200, "text/html", `<html><head>`+
			`<meta property="og:type" content="website">`+
			`<script type="application/ld+json">{"@type":["Article","NewsArticle"]}</script>`+
			`</head><body>`+strings.Repeat("Article text with verified facts. ", 40)+`</body></html>`), wantArticle: true},
		// Regression: publisher/person markup alone must not reject articles.
		{name: "Organization JSON-LD alone does not reject", doc: doc(200, "text/html", `<html><head>`+
			`<script type="application/ld+json">{"@type":"Organization","name":"Publisher"}</script>`+
			`</head><body><article>`+strings.Repeat("Real article text with verified facts. ", 40)+`</article></body></html>`), wantArticle: true},
		{name: "no declarations leaves heuristics in charge", doc: doc(200, "text/html", longArticle), wantArticle: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyPage(tt.doc)
			if got.Reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", got.Reason, tt.wantReason)
			}
			if got.IsArticle != tt.wantArticle {
				t.Fatalf("IsArticle = %v, want %v", got.IsArticle, tt.wantArticle)
			}
			if tt.wantReason != "" && got.IsArticle {
				t.Fatal("rejected pages must not be classified as articles")
			}
		})
	}
}

func TestRejectedPagesGetNoScores(t *testing.T) {
	for _, reason := range []string{ReasonPaywall, ReasonUnavailable, ReasonUnprocessable, ReasonNotAnArticle, ReasonInsufficientEvidence} {
		if msg := SafeMessage(reason); msg == "" {
			t.Fatalf("reason %q must have a safe public message", reason)
		}
	}
}

// TestClassifyEvidencePage ensures evidence sources are judged by readability
// and safety, not by whether they are articles.
func TestClassifyEvidencePage(t *testing.T) {
	prose := strings.Repeat("Readable reference text with verified facts. ", 20)
	tests := []struct {
		name       string
		doc        *fetcher.Document
		wantReason string // "" means usable as evidence
	}{
		{name: "company profile page is usable evidence", doc: doc(200, "text/html", `<html><head><meta property="og:type" content="website"><script type="application/ld+json">{"@type":"Organization"}</script></head><body>`+prose+`</body></html>`)},
		{name: "paywalled source rejected", doc: doc(200, "text/html", `<html><body>paywall: subscription required to continue `+prose+`</body></html>`), wantReason: ReasonPaywall},
		{name: "404 source unavailable", doc: doc(404, "text/html", "not found"), wantReason: ReasonUnavailable},
		{name: "empty source unprocessable", doc: doc(200, "text/html", ``), wantReason: ReasonUnprocessable},
		{name: "pdf source unprocessable", doc: doc(200, "application/pdf", "%PDF-1.4 binary"), wantReason: ReasonUnprocessable},
		{name: "too little text unprocessable", doc: doc(200, "text/html", `<html><body><p>hi</p></body></html>`), wantReason: ReasonUnprocessable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyEvidencePage(tt.doc)
			if got.Reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", got.Reason, tt.wantReason)
			}
			if tt.wantReason == "" && !got.IsArticle {
				t.Fatal("usable evidence must be marked usable")
			}
			if tt.wantReason != "" && got.Detail == "" {
				t.Fatal("rejected evidence must carry a technical detail")
			}
		})
	}
}

// TestEvidenceClassificationRelaxesArticleType ensures the article-type
// restriction applies to the submitted URL only, not to evidence sources.
func TestEvidenceClassificationRelaxesArticleType(t *testing.T) {
	// A link-dominated listing page: rejected as a submitted article, but
	// usable as an evidence source — information can be discovered anywhere.
	var b strings.Builder
	b.WriteString(`<html><head><title>Category</title></head><body><div>`)
	for i := 0; i < 60; i++ {
		b.WriteString(`<a href="/article/x">Some article headline text here</a> `)
	}
	b.WriteString(`</div><p>` + strings.Repeat("Readable context paragraph with facts. ", 20) + `</p></body></html>`)
	d := doc(200, "text/html", b.String())
	if got := ClassifyPage(d); got.Reason != ReasonNotAnArticle {
		t.Fatalf("ClassifyPage reason = %q, want %q (detail %q)", got.Reason, ReasonNotAnArticle, got.Detail)
	}
	if got := ClassifyEvidencePage(d); got.Reason != "" || !got.IsArticle {
		t.Fatalf("ClassifyEvidencePage should accept the page as evidence, got reason=%q detail=%q", got.Reason, got.Detail)
	}
}

// TestClassifyPageDetail ensures every rejection carries a safe technical
// explanation of the concrete signal, and approved articles carry none.
func TestClassifyPageDetail(t *testing.T) {
	tests := []struct {
		name       string
		doc        *fetcher.Document
		wantDetail string // substring; "" means detail must be empty
	}{
		{name: "404", doc: doc(404, "text/html", "not found"), wantDetail: "http_status=404"},
		{name: "503", doc: doc(503, "text/html", "error"), wantDetail: "http_status=503"},
		{name: "paywall text", doc: doc(200, "text/html", `<html><body>paywall: subscription required to continue reading</body></html>`), wantDetail: "paywall text signal"},
		{name: "paywall meta", doc: doc(200, "text/html", `<html><head><meta name="citation_paywall" content="true"></head><body>`+strings.Repeat("text ", 100)+`</body></html>`), wantDetail: "paywall marker"},
		{name: "declared feed", doc: doc(200, "text/html", `<html><head><meta property="og:type" content="website"><script type="application/ld+json">{"@type":"WebSite"}</script></head><body>`+strings.Repeat("post text ", 100)+`</body></html>`), wantDetail: "og:type=website"},
		{name: "login title", doc: doc(200, "text/html", `<html><head><title>Login</title></head><body>`+strings.Repeat("sign in ", 60)+`</body></html>`), wantDetail: "page title"},
		{name: "pdf", doc: doc(200, "application/pdf", "%PDF-1.4"), wantDetail: "content type"},
		{name: "too little prose", doc: doc(200, "text/html", `<html><body><article>hi</article></body></html>`), wantDetail: "below minimum 400"},
		{name: "empty body", doc: doc(200, "text/html", ``), wantDetail: "empty response body"},
		{name: "valid article has no detail", doc: doc(200, "text/html", longArticle), wantDetail: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyPage(tt.doc)
			if tt.wantDetail == "" {
				if got.Detail != "" {
					t.Fatalf("Detail = %q, want empty for approved article", got.Detail)
				}
				return
			}
			if got.Reason == "" {
				t.Fatal("expected a rejection")
			}
			if !strings.Contains(got.Detail, tt.wantDetail) {
				t.Fatalf("Detail = %q, want substring %q", got.Detail, tt.wantDetail)
			}
		})
	}
}

func TestExtractHTMLTextStripsBoilerplate(t *testing.T) {
	body := `<html><body><nav>navigation links</nav><header>header</header><article>` +
		strings.Repeat("Readable article text. ", 30) +
		`<script>var evil = "tracker";</script><figure><figcaption>image caption credit</figcaption></figure></article><footer>footer</footer></body></html>`
	text := extractHTMLText(body)
	for _, bad := range []string{"evil", "tracker", "navigation links", "image caption", "footer"} {
		if strings.Contains(text, bad) {
			t.Errorf("boilerplate %q leaked into extraction", bad)
		}
	}
	if !strings.Contains(text, "Readable article text.") {
		t.Error("article text missing from extraction")
	}
}

// TestClassifyPageListingPage ensures a link-dominated category page is
// rejected as not-an-article even when it has enough text.
func TestClassifyPageListingPage(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<html><head><title>Category</title></head><body><div>`)
	// Many links with little prose each: a listing page.
	for i := 0; i < 40; i++ {
		b.WriteString(`<a href="/article/` + string(rune('a'+i%26)) + `">Some article headline text here</a> `)
	}
	b.WriteString(`</div></body></html>`)
	got := ClassifyPage(doc(200, "text/html", b.String()))
	if got.IsArticle {
		t.Fatalf("link-dominated listing page must not be an article (reason=%q)", got.Reason)
	}
	if !strings.Contains(got.Detail, "link text ratio") {
		t.Fatalf("listing rejection must explain the measured ratio, got detail %q", got.Detail)
	}
}

// TestClassifyPageArticleDeclarationOverridesListingHeuristic is the
// regression test for the CTV News false positive: a real article declaring
// og:type=article + JSON-LD NewsArticle with thousands of runes of extracted
// prose was rejected as not_an_article because the SPA chrome's promo links
// pushed the raw-HTML link text ratio to 0.92 (over the 0.60 threshold).
// Explicit article declarations must override the link-ratio heuristic.
func TestClassifyPageArticleDeclarationOverridesListingHeuristic(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<html><head><title>Trump says he will meet Kim</title>`)
	b.WriteString(`<meta property="og:type" content="article">`)
	b.WriteString(`<script type="application/ld+json">{"@type":"NewsArticle","headline":"Trump says he will meet Kim","articleBody":"`)
	b.WriteString(strings.Repeat("Real article prose with verified facts about current events. ", 12))
	b.WriteString(`"}</script></head><body>`)
	// Promo-card chrome: many links whose text dominates the raw HTML,
	// like the related-article cards on SPA news sites.
	for i := 0; i < 40; i++ {
		b.WriteString(`<div class="promo"><a href="/world/article/x">Related headline text number `)
		b.WriteString(fmt.Sprint(i))
		b.WriteString(` with many more words</a></div>`)
	}
	b.WriteString(`</body></html>`)

	d := doc(200, "text/html", b.String())
	// Sanity: without the declaration the same chrome IS a listing.
	if listing, _ := listingSignal(d); !listing {
		t.Fatal("fixture must trip the link-ratio listing heuristic")
	}
	got := ClassifyPage(d)
	if !got.IsArticle {
		t.Fatalf("article-declared page with link-heavy chrome must be accepted, got reason=%q detail=%q",
			got.Reason, got.Detail)
	}
	if len([]rune(got.Text)) < minProseRunes {
		t.Fatalf("accepted article must carry its prose, got %d runes", len([]rune(got.Text)))
	}
}

func TestClassifyPageArticleDeclaredHeuristicGating(t *testing.T) {
	links := func() string {
		var b strings.Builder
		for i := 0; i < 40; i++ {
			b.WriteString(`<div><a href="/x">Related headline text with many words </a></div>`)
		}
		return b.String()
	}
	tests := []struct {
		name        string
		doc         *fetcher.Document
		wantReason  string
		wantArticle bool
	}{
		{
			// Article-declared but unreadable: the honest reason is
			// unprocessable (no prose), not not_an_article — the listing
			// heuristic must not fire on an explicit article declaration.
			name: "article-declared link-heavy page without prose is unprocessable",
			doc: doc(200, "text/html", `<html><head><meta property="og:type" content="article"></head><body>`+
				links()+`<article>hi</article></body></html>`),
			wantReason: ReasonUnprocessable,
		},
		{
			// Title heuristics are likewise overridden by an explicit
			// article declaration: real headlines can contain words like
			// "error" or "404".
			name: "article-declared page with error in headline accepted",
			doc: doc(200, "text/html", `<html><head><title>How to fix the 404 error in your browser</title>`+
				`<meta property="og:type" content="article"></head><body><article>`+
				strings.Repeat("Real article text with verified facts. ", 40)+
				`</article></body></html>`),
			wantArticle: true,
		},
		{
			// Without any declaration the same title still rejects.
			name: "undeclared page with error in title still rejected",
			doc: doc(200, "text/html", `<html><head><title>How to fix the 404 error</title></head><body>`+
				strings.Repeat("Real article text with verified facts. ", 40)+`</body></html>`),
			wantReason: ReasonNotAnArticle,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyPage(tt.doc)
			if got.Reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q (detail %q)", got.Reason, tt.wantReason, got.Detail)
			}
			if got.IsArticle != tt.wantArticle {
				t.Fatalf("IsArticle = %v, want %v", got.IsArticle, tt.wantArticle)
			}
		})
	}
}
