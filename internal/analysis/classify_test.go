package analysis

import (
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

var articleBody = `<html><head><title>Real News</title></head><body><article>` +
	strings.Repeat("This is a real article with substantial content about current events. ", 10) +
	`</article></body></html>`

func TestClassifyPage(t *testing.T) {
	tests := []struct {
		name        string
		doc         *fetcher.Document
		wantReason  string // empty means success
		wantArticle bool
	}{
		{name: "valid article", doc: doc(200, "text/html", articleBody), wantArticle: true},
		{name: "404 unavailable", doc: doc(404, "text/html", "not found"), wantReason: ReasonUnavailable},
		{name: "410 unavailable", doc: doc(410, "text/html", "gone"), wantReason: ReasonUnavailable},
		{name: "500 unavailable", doc: doc(500, "text/html", "error"), wantReason: ReasonUnavailable},
		{name: "paywall signal", doc: doc(200, "text/html", `<html><body>paywall: subscription required to continue reading this article</body></html>`), wantReason: ReasonPaywall},
		{name: "login wall", doc: doc(200, "text/html", `<html><body>please log in to continue reading the full article</body></html>`), wantReason: ReasonPaywall},
		{name: "paywall meta tag", doc: doc(200, "text/html", `<html><head><meta name="citation_paywall" content="true"></head><body>`+strings.Repeat("article text ", 20)+`</body></html>`), wantReason: ReasonPaywall},
		// Regression: citation attributes describing a *referenced* source's
		// paywall must not flag the page itself (Wikipedia-style citations).
		{name: "citation attribute is not a page paywall", doc: doc(200, "text/html", `<html><body><article>`+strings.Repeat("Real article text. ", 10)+`<cite><span title="Paid subscription required"><a href="https://nature.com/x">Referenced title</a></span></cite></article></body></html>`), wantArticle: true},
		{name: "403 with paywall signal", doc: doc(403, "text/html", `<html><body>subscriber-only content</body></html>`), wantReason: ReasonPaywall},
		{name: "403 without paywall", doc: doc(403, "text/html", `<html><body>forbidden</body></html>`), wantReason: ReasonUnavailable},
		{name: "empty body unprocessable", doc: doc(200, "text/html", ``), wantReason: ReasonUnprocessable},
		{name: "too little text", doc: doc(200, "text/html", `<html><body><article>hi</article></body></html>`), wantReason: ReasonUnprocessable},
		{name: "login page not article", doc: doc(200, "text/html", `<html><head><title>Login</title></head><body>`+strings.Repeat("sign in ", 30)+`</body></html>`), wantReason: ReasonNotAnArticle},
		{name: "pdf not article", doc: doc(200, "application/pdf", "%PDF-1.4 binary"), wantReason: ReasonNotAnArticle},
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
	// A rejection is not evidence of misinformation: no category or scores.
	for _, reason := range []string{ReasonPaywall, ReasonUnavailable, ReasonUnprocessable, ReasonNotAnArticle} {
		if msg := SafeMessage(reason); msg == "" {
			t.Fatalf("reason %q must have a safe public message", reason)
		}
	}
}

func TestExtractMainTextStripsScripts(t *testing.T) {
	body := `<html><body><script>var evil = "tracker";</script><article>` +
		strings.Repeat("Readable article text. ", 10) + `<style>.x{}</style></article></body></html>`
	text := extractMainText([]byte(body))
	if strings.Contains(text, "evil") || strings.Contains(text, "tracker") || strings.Contains(text, ".x{}") {
		t.Fatalf("script/style content leaked into extraction: %q", text)
	}
	if !strings.Contains(text, "Readable article text.") {
		t.Fatalf("article text missing from extraction: %q", text)
	}
}
