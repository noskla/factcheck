package analysis

import (
	"bytes"
	"fmt"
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
	// ReasonInsufficientEvidence means too few independent sources could
	// actually be read to produce a reliable verdict (PLAN.md §6).
	ReasonInsufficientEvidence = "insufficient_evidence"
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
		return "This URL does not appear to point to an article — it looks like a listing, feed, profile, or home page. Submit a URL of a single article instead."
	case ReasonInsufficientEvidence:
		return fmt.Sprintf("Not enough independent sources could be read to produce a reliable assessment. At least %d readable sources are required before a verdict can be given.", MinReadSourcesForVerdict)
	default:
		return "This URL cannot be analyzed."
	}
}

// Classification is the deterministic page-classification outcome.
type Classification struct {
	IsArticle bool
	Reason    string // set when terminal rejection applies
	// Detail is a short, safe technical explanation of the concrete signal
	// behind Reason (HTTP status, declared page type, measured ratios).
	// It never contains raw network errors or denied page content.
	Detail      string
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
		return Classification{Reason: ReasonUnavailable, Detail: fmt.Sprintf("http_status=%d", doc.StatusCode)}
	}
	if doc.StatusCode == 401 || doc.StatusCode == 403 {
		// 403 can be a bot-block; treat as unavailable rather than paywall
		// unless paywall signals are present.
		if sig := paywallSignal(doc, extractHTMLText(string(doc.Body))); sig != "" {
			return Classification{Reason: ReasonPaywall, Detail: fmt.Sprintf("http_status=%d; %s", doc.StatusCode, sig)}
		}
		return Classification{Reason: ReasonUnavailable, Detail: fmt.Sprintf("http_status=%d", doc.StatusCode)}
	}
	if doc.StatusCode >= 500 {
		return Classification{Reason: ReasonUnavailable, Detail: fmt.Sprintf("http_status=%d", doc.StatusCode)}
	}
	if doc.StatusCode < 200 || doc.StatusCode >= 300 {
		return Classification{Reason: ReasonUnavailable, Detail: fmt.Sprintf("http_status=%d", doc.StatusCode)}
	}

	content := ExtractContent(doc)
	text := content.Text
	if sig := paywallSignal(doc, text); sig != "" {
		return Classification{Reason: ReasonPaywall, Detail: sig}
	}
	// Explicit page-type verification: when the page declares itself
	// (og:type meta or JSON-LD @type) as something other than an article —
	// a listing, feed, profile, or home page — and nothing declares it as
	// an article, reject it instead of analyzing a feed as an article.
	// Article-ish declarations always win on conflict (Wikipedia articles
	// declare og:type=website alongside JSON-LD Article). The absence of
	// declarations changes nothing: heuristics below still decide.
	//
	// An explicit article declaration also overrides the heuristic
	// rejections below (title signals, link-ratio listing heuristic):
	// SPA news sites declare og:type=article / JSON-LD NewsArticle while
	// their raw HTML carries large amounts of navigation and promo-card
	// link text (CTV News measured a 0.92 link ratio on a real article
	// with 6.7k runes of prose). Hard checks — HTTP status, paywall,
	// binary content types, and the prose minimum — always apply.
	ogType, jsonldTypes := declaredPageTypes(doc)
	articleDeclared := isArticleTypeDeclared(ogType, jsonldTypes)
	if !articleDeclared && isNonArticleTypeDeclared(ogType, jsonldTypes) {
		return Classification{Reason: ReasonNotAnArticle, Title: content.Title, Detail: declaredTypesDetail(ogType, jsonldTypes)}
	}
	if sig := nonArticleSignal(doc, content.Title, articleDeclared); sig != "" {
		return Classification{Reason: ReasonNotAnArticle, Title: content.Title, Detail: sig}
	}
	// Require a substantial body of real prose. Boilerplate-only pages
	// (navigation, listings) fall below this and are rejected rather than
	// mis-analyzed. An article declaration never waives this: without
	// readable text there is nothing to analyze.
	proseRunes := len([]rune(strings.TrimSpace(text)))
	if len(bytes.TrimSpace(doc.Body)) == 0 || proseRunes < minProseRunes {
		if !articleDeclared {
			if listing, sig := listingSignal(doc); listing {
				return Classification{Reason: ReasonNotAnArticle, Title: content.Title, Detail: sig}
			}
		}
		detail := fmt.Sprintf("extracted prose %d runes below minimum %d", proseRunes, minProseRunes)
		if len(bytes.TrimSpace(doc.Body)) == 0 {
			detail = "empty response body"
		}
		return Classification{Reason: ReasonUnprocessable, Title: content.Title, Detail: detail}
	}
	if !articleDeclared {
		if listing, sig := listingSignal(doc); listing {
			return Classification{Reason: ReasonNotAnArticle, Title: content.Title, Detail: sig}
		}
	}
	return Classification{
		IsArticle:   true,
		Title:       content.Title,
		Text:        text,
		Method:      content.Method,
		ContentHash: hashBytes(doc.Body),
	}
}

// ClassifyEvidencePage classifies a fetched EVIDENCE source. Unlike the
// submitted article, a source does not need to be an article: profile pages,
// company sites, and reference pages are valid evidence — information can be
// discovered anywhere on the internet (PLAN.md §6). What matters is that the
// page was reachable, is not paywalled, and yields readable text. Safety
// checks (HTTP status, paywall/access signals, binary content) are identical
// to ClassifyPage; only the article-type judgments are skipped.
func ClassifyEvidencePage(doc *fetcher.Document) Classification {
	if doc.StatusCode == 404 || doc.StatusCode == 410 {
		return Classification{Reason: ReasonUnavailable, Detail: fmt.Sprintf("http_status=%d", doc.StatusCode)}
	}
	if doc.StatusCode == 401 || doc.StatusCode == 403 {
		if sig := paywallSignal(doc, extractHTMLText(string(doc.Body))); sig != "" {
			return Classification{Reason: ReasonPaywall, Detail: fmt.Sprintf("http_status=%d; %s", doc.StatusCode, sig)}
		}
		return Classification{Reason: ReasonUnavailable, Detail: fmt.Sprintf("http_status=%d", doc.StatusCode)}
	}
	if doc.StatusCode >= 500 || doc.StatusCode < 200 || doc.StatusCode >= 300 {
		return Classification{Reason: ReasonUnavailable, Detail: fmt.Sprintf("http_status=%d", doc.StatusCode)}
	}
	ct := strings.ToLower(doc.ContentType)
	if strings.HasPrefix(ct, "image/") || strings.HasPrefix(ct, "video/") ||
		strings.HasPrefix(ct, "application/octet-stream") || strings.HasPrefix(ct, "application/pdf") {
		return Classification{Reason: ReasonUnprocessable, Detail: fmt.Sprintf("content type %q yields no readable text", ct)}
	}
	content := ExtractContent(doc)
	text := content.Text
	if sig := paywallSignal(doc, text); sig != "" {
		return Classification{Reason: ReasonPaywall, Detail: sig}
	}
	proseRunes := len([]rune(strings.TrimSpace(text)))
	if len(bytes.TrimSpace(doc.Body)) == 0 || proseRunes < minProseRunes {
		detail := fmt.Sprintf("extracted prose %d runes below minimum %d", proseRunes, minProseRunes)
		if len(bytes.TrimSpace(doc.Body)) == 0 {
			detail = "empty response body"
		}
		return Classification{Reason: ReasonUnprocessable, Title: content.Title, Detail: detail}
	}
	return Classification{
		IsArticle:   true, // usable as evidence
		Title:       content.Title,
		Text:        text,
		Method:      content.Method,
		ContentHash: hashBytes(doc.Body),
	}
}

// listingSignal reports whether the page is a category/tag/listing page
// rather than a single article, and the measured signal behind that
// decision. The signal is the share of visible text that sits inside anchor
// tags: a listing page's text is mostly link titles, while an article's text
// is mostly prose with a minority of links. Nav and chrome are removed first
// so article pages with many menu links are not misflagged.
func listingSignal(doc *fetcher.Document) (bool, string) {
	body := string(doc.Body)
	// Remove chrome before measuring so navigation links don't count.
	seg := body
	for _, tag := range boilerplateTags {
		seg = removeBlocks(seg, tag)
	}
	linkTextLen := anchorTextLen(seg)
	totalTextLen := len([]rune(normalizeText(stripTags(seg))))
	if totalTextLen == 0 {
		return false, ""
	}
	linkCount := strings.Count(strings.ToLower(seg), "<a ")
	// Majority of the visible text being link text, across many links,
	// indicates a listing/index page rather than an article.
	ratio := float64(linkTextLen) / float64(totalTextLen)
	if linkCount >= 10 && ratio > 0.6 {
		return true, fmt.Sprintf("link text ratio %.2f over 0.60 across %d links", ratio, linkCount)
	}
	return false, ""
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

// paywallSignal detects access controls from (a) dedicated meta tags and
// headers and (b) the VISIBLE text of the page, returning a short description
// of the first signal found ("" when none). It deliberately does not
// substring-match raw HTML: citation attributes such as
// title="Paid subscription required" describe a *referenced* source, not the
// page itself, and must not trigger a paywall rejection.
func paywallSignal(doc *fetcher.Document, visibleText string) string {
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
			return fmt.Sprintf("paywall marker in page markup: %s", s)
		}
	}
	if strings.Contains(strings.ToLower(doc.Header.Get("X-Paywall")), "true") {
		return "X-Paywall response header present"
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
			return fmt.Sprintf("paywall text signal %q in visible text", s)
		}
	}
	return ""
}

// nonArticleSignal returns a short description when the page is clearly not
// an article by title or content type ("" otherwise). Title heuristics are
// skipped when the page explicitly declares itself an article (see
// ClassifyPage); the content-type check is a hard check and always applies.
func nonArticleSignal(doc *fetcher.Document, title string, articleDeclared bool) string {
	if !articleDeclared {
		lower := strings.ToLower(title)
		nonArticleTitles := []string{"login", "sign in", "search results", "404", "not found", "error"}
		for _, t := range nonArticleTitles {
			if strings.Contains(lower, t) {
				return fmt.Sprintf("page title matches non-article signal %q", t)
			}
		}
	}
	// Binary or non-HTML content types that slipped through.
	ct := strings.ToLower(doc.ContentType)
	if strings.HasPrefix(ct, "image/") || strings.HasPrefix(ct, "video/") ||
		strings.HasPrefix(ct, "application/octet-stream") || strings.HasPrefix(ct, "application/pdf") {
		return fmt.Sprintf("content type %q is not an article", ct)
	}
	return ""
}

// declaredTypesDetail builds a safe, truncated summary of the page's explicit
// type declarations for the technical rejection reason. Declaration values
// come from the fetched page, so they are sanitized and length-capped.
func declaredTypesDetail(ogType string, jsonldTypes []string) string {
	var parts []string
	if og := truncate(ogType, 40); og != "" {
		parts = append(parts, "og:type="+og)
	}
	seen := map[string]bool{}
	var types []string
	for _, t := range jsonldTypes {
		t = truncate(t, 40)
		if t == "" || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		types = append(types, t)
		if len(types) >= 5 {
			break
		}
	}
	if len(types) > 0 {
		parts = append(parts, "jsonld types: "+strings.Join(types, ", "))
	}
	if len(parts) == 0 {
		return "non-article page type declared"
	}
	return "declared " + strings.Join(parts, "; ")
}

// --- Declared page-type verification (og:type meta + JSON-LD @type) ---

// nonArticleJSONLDTypes are schema.org types declaring the page as something
// other than a single article. Types frequently found ON real article pages
// (Organization, Person, WebPage, BreadcrumbList) are deliberately excluded
// so publisher/person markup never causes a false rejection.
var nonArticleJSONLDTypes = map[string]bool{
	"website": true, "itemlist": true, "collectionpage": true,
	"searchresultspage": true, "profilepage": true, "faqpage": true,
	"qapage": true, "aboutpage": true, "contactpage": true,
	"imagegallery": true, "videoobject": true, "audioobject": true,
	"event": true, "product": true, "offer": true, "aggregateoffer": true,
	"jobposting": true,
}

var (
	metaTagRe     = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	jsonldBlockRe = regexp.MustCompile(`(?is)<script\b[^>]*type\s*=\s*["']application/ld\+json["'][^>]*>(.*?)</script>`)
	jsonldTypeRe  = regexp.MustCompile(`(?is)"@type"\s*:\s*(\[[^\]]*\]|"[^"]*")`)
	jsonldStrRe   = regexp.MustCompile(`"([^"]*)"`)
)

// attrValue returns the value of an HTML attribute in a single tag, accepting
// either quote style and any attribute position.
func attrValue(tag, name string) string {
	for _, q := range []string{`"`, `'`} {
		re := regexp.MustCompile(`(?is)` + regexp.QuoteMeta(name) + `\s*=\s*` + q + `([^` + q + `]*)` + q)
		if m := re.FindStringSubmatch(tag); m != nil {
			return m[1]
		}
	}
	return ""
}

// declaredPageTypes extracts the page's explicit type declarations: the
// og:type meta tag (property or name attribute, any position) and the @type
// values of application/ld+json script blocks (string or array form).
func declaredPageTypes(doc *fetcher.Document) (ogType string, jsonldTypes []string) {
	body := string(doc.Body)
	for _, tag := range metaTagRe.FindAllString(body, -1) {
		key := strings.ToLower(attrValue(tag, "property"))
		if key == "" {
			key = strings.ToLower(attrValue(tag, "name"))
		}
		if key == "og:type" {
			ogType = strings.TrimSpace(attrValue(tag, "content"))
			break
		}
	}
	for _, block := range jsonldBlockRe.FindAllStringSubmatch(body, -1) {
		for _, tm := range jsonldTypeRe.FindAllStringSubmatch(block[1], -1) {
			for _, sm := range jsonldStrRe.FindAllStringSubmatch(tm[1], -1) {
				jsonldTypes = append(jsonldTypes, sm[1])
			}
		}
	}
	return ogType, jsonldTypes
}

// isArticleTypeDeclared reports whether any declaration marks the page as a
// single article or posting (NewsArticle, Article, BlogPosting, …).
func isArticleTypeDeclared(ogType string, jsonldTypes []string) bool {
	if strings.EqualFold(strings.TrimSpace(ogType), "article") {
		return true
	}
	for _, t := range jsonldTypes {
		l := strings.ToLower(strings.TrimSpace(t))
		if strings.HasSuffix(l, "article") || strings.HasSuffix(l, "posting") || l == "report" {
			return true
		}
	}
	return false
}

// isNonArticleTypeDeclared reports whether declarations mark the page as a
// non-article page: an og:type other than "article", or a JSON-LD type from
// the non-article set (WebSite, ItemList, CollectionPage, …).
func isNonArticleTypeDeclared(ogType string, jsonldTypes []string) bool {
	if og := strings.ToLower(strings.TrimSpace(ogType)); og != "" && og != "article" {
		return true
	}
	for _, t := range jsonldTypes {
		if nonArticleJSONLDTypes[strings.ToLower(strings.TrimSpace(t))] {
			return true
		}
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
