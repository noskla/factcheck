package analysis

import (
	"bytes"
	"strings"

	"factcheck/internal/articles"
	"factcheck/internal/fetcher"
)

// Rejection reason codes (terminal, URL-specific). These map to the negative
// cache; infrastructure failures use status 'failed' instead.
const (
	ReasonPaywall       = "paywall_or_login_required"
	ReasonUnavailable   = "unavailable"
	ReasonUnprocessable = "unprocessable"
	ReasonNotAnArticle  = "not_an_article"
)

// SafeMessage returns the public-safe message for a reason code. Raw parser
// and network errors are never exposed.
func SafeMessage(reason string) string {
	switch reason {
	case ReasonPaywall:
		return "This article requires a subscription or login, so it cannot be analyzed."
	case ReasonUnavailable:
		return "This article could not be reached after several attempts."
	case ReasonUnprocessable:
		return "This page could not be processed as an article."
	case ReasonNotAnArticle:
		return "This URL does not appear to point to an article."
	default:
		return "This URL cannot be analyzed."
	}
}

// Classification is the deterministic page-classification outcome.
type Classification struct {
	IsArticle   bool
	Reason      string // set when terminal rejection applies
	ContentHash string
	Text        string // extracted main content (approved pages only)
}

// ClassifyPage applies deterministic HTTP and extraction signals first. It
// never bypasses paywalls or access controls, and never sends denied content
// to a model.
func ClassifyPage(doc *fetcher.Document) Classification {
	// Availability: persistent client/server errors after retries are handled
	// by the caller; here we classify the final response.
	if doc.StatusCode == 404 || doc.StatusCode == 410 {
		return Classification{Reason: ReasonUnavailable}
	}
	if doc.StatusCode == 401 || doc.StatusCode == 403 {
		// 403 can be a bot-block; treat as unavailable rather than paywall
		// unless paywall signals are present.
		if hasPaywallSignals(doc, extractMainText(doc.Body)) {
			return Classification{Reason: ReasonPaywall}
		}
		return Classification{Reason: ReasonUnavailable}
	}
	if doc.StatusCode >= 500 {
		return Classification{Reason: ReasonUnavailable}
	}
	if doc.StatusCode < 200 || doc.StatusCode >= 300 {
		return Classification{Reason: ReasonUnavailable}
	}

	text := extractMainText(doc.Body)
	if hasPaywallSignals(doc, text) {
		return Classification{Reason: ReasonPaywall}
	}
	if len(bytes.TrimSpace(doc.Body)) == 0 || len(strings.TrimSpace(text)) < 80 {
		// Empty extraction or too little text to be an article.
		if looksLikeNonArticle(doc) {
			return Classification{Reason: ReasonNotAnArticle}
		}
		return Classification{Reason: ReasonUnprocessable}
	}
	if looksLikeNonArticle(doc) {
		return Classification{Reason: ReasonNotAnArticle}
	}
	return Classification{
		IsArticle:   true,
		Text:        text,
		ContentHash: hashBytes(doc.Body),
	}
}

// hasPaywallSignals detects access controls from (a) dedicated meta tags and
// headers and (b) the VISIBLE text of the page. It deliberately does not
// substring-match raw HTML: citation attributes such as
// title="Paid subscription required" describe a *referenced* source, not the
// page itself, and must not trigger a paywall rejection.
func hasPaywallSignals(doc *fetcher.Document, visibleText string) bool {
	raw := strings.ToLower(string(doc.Body))
	// Dedicated paywall meta tags / structured markers.
	metaSignals := []string{
		`name="citation_paywall"`,
		`name="paywall"`,
		`class="paywall`,
		`id="paywall`,
		"data-paywall",
		"cmeter",
	}
	for _, s := range metaSignals {
		if strings.Contains(raw, s) {
			return true
		}
	}
	if strings.Contains(strings.ToLower(doc.Header.Get("X-Paywall")), "true") {
		return true
	}
	// Strong phrases in the visible text only.
	text := strings.ToLower(visibleText)
	textSignals := []string{
		"subscription required to continue",
		"please log in to continue",
		"sign in to continue reading",
		"this article is for subscribers",
		"subscriber-only content",
		"subscribe to continue reading",
		"paywall: subscription required",
	}
	for _, s := range textSignals {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

func looksLikeNonArticle(doc *fetcher.Document) bool {
	body := strings.ToLower(string(doc.Body))
	title := ""
	if i := strings.Index(body, "<title>"); i >= 0 {
		if j := strings.Index(body[i:], "</title>"); j > 0 {
			title = body[i+7 : i+j]
		}
	}
	nonArticleTitles := []string{"login", "sign in", "search results", "404", "not found", "error"}
	for _, t := range nonArticleTitles {
		if strings.Contains(title, t) {
			return true
		}
	}
	// Binary or non-HTML content types that slipped through.
	ct := strings.ToLower(doc.ContentType)
	if strings.HasPrefix(ct, "image/") || strings.HasPrefix(ct, "video/") ||
		strings.HasPrefix(ct, "application/octet-stream") || strings.HasPrefix(ct, "application/pdf") {
		return true
	}
	return false
}

// extractMainText extracts readable text from HTML using deterministic
// signals: prefer <article>, then <main>, then <body>; strip scripts/styles
// and tags. This is a deliberately simple extractor for the vertical slice.
func extractMainText(body []byte) string {
	html := string(body)
	lower := strings.ToLower(html)

	segment := html
	for _, tag := range []string{"article", "main", "body"} {
		if i := strings.Index(lower, "<"+tag); i >= 0 {
			end := strings.Index(lower[i:], "</"+tag+">")
			if end > 0 {
				segment = html[i : i+end]
			} else {
				segment = html[i:]
			}
			break
		}
	}

	// Remove script/style/noscript blocks.
	for _, tag := range []string{"script", "style", "noscript", "svg"} {
		segment = removeBlocks(segment, tag)
	}
	// Strip tags.
	var b strings.Builder
	inTag := false
	for _, r := range segment {
		switch r {
		case '<':
			inTag = true
		case '>':
			inTag = false
			b.WriteRune(' ')
		default:
			if !inTag {
				b.WriteRune(r)
			}
		}
	}
	// Collapse whitespace.
	fields := strings.Fields(b.String())
	return strings.Join(fields, " ")
}

func removeBlocks(s, tag string) string {
	lower := strings.ToLower(s)
	for {
		i := strings.Index(lower, "<"+tag)
		if i < 0 {
			return s
		}
		j := strings.Index(lower[i:], "</"+tag+">")
		if j < 0 {
			return s[:i]
		}
		j += i + len(tag) + 3
		s = s[:i] + s[j:]
		lower = strings.ToLower(s)
	}
}

func hashBytes(b []byte) string {
	return articles.HashString(string(b))
}
