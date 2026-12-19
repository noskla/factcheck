package analysis

import (
	"bytes"
	"regexp"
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
	Title       string // extracted page/article title
	Text        string // extracted main content (approved pages only)
	Method      string // extraction layer that succeeded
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
		if hasPaywallSignals(doc, extractHTMLText(string(doc.Body))) {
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

	content := ExtractContent(doc)
	text := content.Text
	if hasPaywallSignals(doc, text) {
		return Classification{Reason: ReasonPaywall}
	}
	if looksLikeNonArticle(doc, content.Title) {
		return Classification{Reason: ReasonNotAnArticle, Title: content.Title}
	}
	// Require a substantial body of real prose. Boilerplate-only pages
	// (navigation, listings) fall below this and are rejected rather than
	// mis-analyzed.
	if len(bytes.TrimSpace(doc.Body)) == 0 || len([]rune(strings.TrimSpace(text))) < minProseRunes {
		if looksLikeListingPage(doc) {
			return Classification{Reason: ReasonNotAnArticle, Title: content.Title}
		}
		return Classification{Reason: ReasonUnprocessable, Title: content.Title}
	}
	if looksLikeListingPage(doc) {
		return Classification{Reason: ReasonNotAnArticle, Title: content.Title}
	}
	return Classification{
		IsArticle:   true,
		Title:       content.Title,
		Text:        text,
		Method:      content.Method,
		ContentHash: hashBytes(doc.Body),
	}
}

// looksLikeListingPage reports whether the page is a category/tag/listing
// page rather than a single article. The signal is the share of visible text
// that sits inside anchor tags: a listing page's text is mostly link titles,
// while an article's text is mostly prose with a minority of links. Nav and
// chrome are removed first so article pages with many menu links are not
// misflagged.
func looksLikeListingPage(doc *fetcher.Document) bool {
	body := string(doc.Body)
	// Remove chrome before measuring so navigation links don't count.
	seg := body
	for _, tag := range boilerplateTags {
		seg = removeBlocks(seg, tag)
	}
	linkTextLen := anchorTextLen(seg)
	totalTextLen := len([]rune(normalizeText(stripTags(seg))))
	if totalTextLen == 0 {
		return false
	}
	linkCount := strings.Count(strings.ToLower(seg), "<a ")
	// Majority of the visible text being link text, across many links,
	// indicates a listing/index page rather than an article.
	if linkCount >= 10 && float64(linkTextLen)/float64(totalTextLen) > 0.6 {
		return true
	}
	return false
}

// anchorTextLen returns the total length of text contained within <a> tags.
func anchorTextLen(s string) int {
	re := regexp.MustCompile(`(?is)<a\b[^>]*>(.*?)</a>`)
	total := 0
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		if len(m) >= 2 {
			total += len([]rune(normalizeText(stripTags(m[1]))))
		}
	}
	return total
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

func looksLikeNonArticle(doc *fetcher.Document, title string) bool {
	title = strings.ToLower(title)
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

func removeBlocks(s, tag string) string {
	open := "<" + tag
	closeTag := "</" + tag + ">"
	for {
		i := indexFoldASCII(s, open)
		if i < 0 {
			return s
		}
		relEnd := indexFoldASCII(s[i:], closeTag)
		if relEnd < 0 {
			return s[:i]
		}
		after := i + relEnd + len(closeTag)
		s = s[:i] + s[after:]
	}
}

func hashBytes(b []byte) string {
	return articles.HashString(string(b))
}
