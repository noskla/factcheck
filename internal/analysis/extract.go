package analysis

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

	"factcheck/internal/fetcher"
)

// ExtractedContent is the main content recovered from a page. Modern sites
// often render articles client-side from an embedded JSON state blob, so
// extraction is layered: semantic HTML first, then JSON-LD, then embedded
// state JSON (Next.js/Nuxt/Apollo). The method records which layer succeeded.
type ExtractedContent struct {
	Title  string
	Text   string
	Method string // "html", "jsonld", "state-json", or "none"
}

// boilerplateTags are removed before HTML text extraction because they hold
// navigation and chrome, not article prose.
var boilerplateTags = []string{
	"script", "style", "noscript", "svg", "iframe", "form",
	"nav", "header", "footer", "aside", "button", "select", "textarea",
	"figure", "figcaption",
}

// boilerplateClassRE matches elements whose class/id marks them as captions,
// credits, share bars, or related-content boxes — not article prose.
var boilerplateClassRE = regexp.MustCompile(`(?is)<(div|span|p|section|ul|ol)[^>]*(?:class|id)=["'][^"']*(?:caption|credit|copyright|share|social|related|newsletter|breadcrumb|tags|author-box|comments)[^"']*["'][^>]*>`)

// ExtractContent recovers the article title and main text from a fetched
// document using layered strategies. Because SPA sites often keep the real
// article in an embedded JSON state while the HTML holds only chrome, the
// layers are compared and the dominant, cleanest body wins rather than the
// first to cross a threshold.
func ExtractContent(doc *fetcher.Document) ExtractedContent {
	html := string(doc.Body)
	htmlTitle := extractHTMLTitle(html)

	htmlText := extractHTMLText(html)
	jsonldText, jsonldTitle := extractJSONLD(html)
	stateText, stateTitle := extractStateJSON(html)

	runeLen := func(s string) int { return len([]rune(strings.TrimSpace(s))) }

	// JSON-LD articleBody is an explicit article-body signal: prefer it.
	if runeLen(jsonldText) >= minProseRunes {
		t := jsonldTitle
		if t == "" {
			t = htmlTitle
		}
		return ExtractedContent{Title: t, Text: jsonldText, Method: "jsonld"}
	}

	// Embedded state JSON (structured article blocks) wins when it carries
	// more prose than the HTML — typical for client-rendered SPA sites where
	// the HTML is mostly navigation and captions.
	if runeLen(stateText) >= minProseRunes && runeLen(stateText) > runeLen(htmlText) {
		t := stateTitle
		if t == "" {
			t = htmlTitle
		}
		return ExtractedContent{Title: t, Text: stateText, Method: "state-json"}
	}

	// Otherwise use the HTML body when it is substantial.
	if runeLen(htmlText) >= minProseRunes {
		return ExtractedContent{Title: htmlTitle, Text: htmlText, Method: "html"}
	}

	// Fall back to whichever layer recovered the most, so the classifier can
	// still reject genuinely empty pages.
	best := ExtractedContent{Title: htmlTitle, Text: htmlText, Method: "html"}
	if runeLen(stateText) > runeLen(best.Text) {
		best = ExtractedContent{Title: stateTitle, Text: stateText, Method: "state-json"}
	}
	if runeLen(jsonldText) > runeLen(best.Text) {
		best = ExtractedContent{Title: jsonldTitle, Text: jsonldText, Method: "jsonld"}
	}
	if runeLen(best.Text) == 0 {
		best.Method = "none"
	}
	return best
}

// minProseRunes is the minimum real-prose length for content to count as an
// article body. Boilerplate-only pages fall below this and are rejected
// instead of being mis-analyzed.
const minProseRunes = 400

// extractHTMLTitle returns the page <title>, with common site-name suffixes
// trimmed.
func extractHTMLTitle(html string) string {
	re := regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	m := re.FindStringSubmatch(html)
	if len(m) < 2 {
		return ""
	}
	t := strings.TrimSpace(stripTags(m[1]))
	// Trim common " | Site" / " - Site" suffixes.
	for _, sep := range []string{" | ", " - ", " — "} {
		if i := strings.LastIndex(t, sep); i > 0 && i < len(t)-2 {
			// Keep the longer, more descriptive first part.
			t = strings.TrimSpace(t[:i])
			break
		}
	}
	return t
}

// indexFoldASCII returns the byte index of the first case-insensitive
// (ASCII-only) occurrence of substr in s, or -1. Unlike lowercasing the whole
// string and indexing that copy, it never transforms s, so the returned index
// is always a valid byte offset into s — even when s contains Unicode whose
// case mapping changes byte length (e.g. 'İ' expands, 'ẞ' contracts), which
// previously caused slice-out-of-range panics. HTML tag names are ASCII, so
// ASCII folding is sufficient and correct.
func indexFoldASCII(s, substr string) int {
	if substr == "" {
		return 0
	}
	if len(substr) > len(s) {
		return -1
	}
	for i := 0; i+len(substr) <= len(s); i++ {
		if asciiFoldEqualAt(s, i, substr) {
			return i
		}
	}
	return -1
}

func asciiFoldEqualAt(s string, i int, substr string) bool {
	for j := 0; j < len(substr); j++ {
		a, b := s[i+j], substr[j]
		if 'A' <= a && a <= 'Z' {
			a += 'a' - 'A'
		}
		if 'A' <= b && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// extractHTMLText extracts readable prose from semantic HTML, removing
// boilerplate containers first.
func extractHTMLText(html string) string {
	segment := html
	// Prefer the most specific semantic container.
	for _, tag := range []string{"article", "main", "body"} {
		if i := indexFoldASCII(html, "<"+tag); i >= 0 {
			end := indexFoldASCII(html[i:], "</"+tag+">")
			if end > 0 {
				segment = html[i : i+end]
			} else {
				segment = html[i:]
			}
			break
		}
	}
	for _, tag := range boilerplateTags {
		segment = removeBlocks(segment, tag)
	}
	segment = removeBoilerplateClassed(segment)
	return normalizeText(stripTags(segment))
}

// removeBoilerplateClassed removes elements whose class/id marks them as
// captions, credits, share bars, or related boxes.
func removeBoilerplateClassed(s string) string {
	// Remove from the opening tag to the matching close of the same tag.
	for {
		loc := boilerplateClassRE.FindStringIndex(s)
		if loc == nil {
			return s
		}
		openTag := s[loc[0]:loc[1]]
		// Determine the tag name.
		tagName := "div"
		for _, tn := range []string{"section", "ul", "ol", "span", "p", "div"} {
			if strings.HasPrefix(strings.ToLower(openTag), "<"+tn) {
				tagName = tn
				break
			}
		}
		rest := s[loc[1]:]
		closeIdx := indexFoldASCII(rest, "</"+tagName+">")
		if closeIdx < 0 {
			// No close: drop just the opening tag.
			s = s[:loc[0]] + rest
			continue
		}
		s = s[:loc[0]] + rest[closeIdx+len(tagName)+3:]
	}
}

// extractJSONLD parses application/ld+json blocks for articleBody/description.
func extractJSONLD(html string) (text, title string) {
	re := regexp.MustCompile(`(?is)<script[^>]*type=["']application/ld\+json["'][^>]*>(.*?)</script>`)
	bestTitle, bestPrio := "", -1
	for _, m := range re.FindAllStringSubmatch(html, -1) {
		if len(m) < 2 {
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(strings.TrimSpace(m[1])), &v); err != nil {
			continue
		}
		for _, item := range flattenJSONLD(v) {
			if body, ok := item["articleBody"].(string); ok && len(body) > len(text) {
				text = body
			}
			if text == "" {
				if desc, ok := item["description"].(string); ok && len(desc) > len(text) {
					text = desc
				}
			}
			if cand, prio := jsonldTitleCandidate(item); prio > bestPrio {
				bestTitle, bestPrio = cand, prio
			}
		}
	}
	return normalizeText(stripTags(text)), bestTitle
}

// jsonldTitleCandidate returns a node's title candidate and a priority so the
// article's own headline wins over, e.g., the publisher's name:
// article-typed headline (3) > any headline (2) > article-typed name (1) >
// any name (0).
func jsonldTitleCandidate(item map[string]any) (string, int) {
	isArticle := false
	switch t := item["@type"].(type) {
	case string:
		lt := strings.ToLower(t)
		isArticle = strings.Contains(lt, "article") || strings.Contains(lt, "posting")
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				ls := strings.ToLower(s)
				if strings.Contains(ls, "article") || strings.Contains(ls, "posting") {
					isArticle = true
				}
			}
		}
	}
	if h, ok := item["headline"].(string); ok && strings.TrimSpace(h) != "" {
		if isArticle {
			return strings.TrimSpace(h), 3
		}
		return strings.TrimSpace(h), 2
	}
	if n, ok := item["name"].(string); ok && strings.TrimSpace(n) != "" {
		if isArticle {
			return strings.TrimSpace(n), 1
		}
		return strings.TrimSpace(n), 0
	}
	return "", -1
}

func flattenJSONLD(v any) []map[string]any {
	var out []map[string]any
	switch t := v.(type) {
	case map[string]any:
		out = append(out, t)
		if g, ok := t["@graph"].([]any); ok {
			for _, e := range g {
				out = append(out, flattenJSONLD(e)...)
			}
		}
	case []any:
		for _, e := range t {
			out = append(out, flattenJSONLD(e)...)
		}
	}
	return out
}

// stateJSONScriptRE matches embedded JSON state blobs used by SPA frameworks.
var stateJSONScriptRE = regexp.MustCompile(`(?is)<script[^>]*(?:id=["']__NEXT_DATA__["']|id=["']__NUXT__["']|type=["']application/json["'])[^>]*>(.*?)</script>`)

// extractStateJSON recovers article prose from embedded framework state JSON.
// It targets the Draft.js/Apollo pattern (an array of {text} blocks) and
// generic prose fields, preferring the largest coherent body.
func extractStateJSON(html string) (text, title string) {
	for _, m := range stateJSONScriptRE.FindAllStringSubmatch(html, -1) {
		if len(m) < 2 {
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(strings.TrimSpace(m[1])), &v); err != nil {
			continue
		}
		blocks, parent := findBestBlocksArray(v)
		if len(blocks) > 0 {
			text = strings.Join(blocks, "\n")
			title = firstStringField(parent, "title", "headline", "name")
			if lead := firstStringField(parent, "lead", "description"); lead != "" {
				text = lead + "\n" + text
			}
			if len([]rune(normalizeText(text))) >= minProseRunes {
				return normalizeText(text), title
			}
		}
		// Generic fallback: collect prose-like strings.
		prose := collectProse(v)
		if joined := strings.Join(prose, "\n"); len([]rune(joined)) >= minProseRunes && len(joined) > len(text) {
			text = joined
		}
	}
	return normalizeText(text), title
}

// findBestBlocksArray recursively finds the JSON array whose elements are
// objects with a "text" string field (Draft.js blocks) maximizing total text.
// It returns the block texts and the nearest ancestor object that carries a
// title/lead field (the article object, which sits above the blocks container
// in Apollo/Next state trees).
func findBestBlocksArray(v any) (blocks []string, parent map[string]any) {
	bestLen := 0
	var walk func(node any, titledAncestor map[string]any)
	walk = func(node any, titledAncestor map[string]any) {
		switch t := node.(type) {
		case map[string]any:
			// A map with a title-like field is the article object for its subtree.
			ctx := titledAncestor
			if hasTitleField(t) {
				ctx = t
			}
			for _, val := range t {
				if arr, ok := val.([]any); ok && isBlocksArray(arr) {
					texts := blockTexts(arr)
					total := 0
					for _, x := range texts {
						total += len(x)
					}
					if total > bestLen {
						bestLen = total
						blocks = texts
						parent = ctx
					}
					continue
				}
				walk(val, ctx)
			}
		case []any:
			for _, e := range t {
				walk(e, titledAncestor)
			}
		}
	}
	walk(v, nil)
	return blocks, parent
}

// hasTitleField reports whether the map carries an article-title-like field.
func hasTitleField(m map[string]any) bool {
	for _, k := range []string{"title", "headline", "lead", "description"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func isBlocksArray(arr []any) bool {
	if len(arr) == 0 {
		return false
	}
	withText := 0
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			if s, ok := m["text"].(string); ok && s != "" {
				withText++
			}
		}
	}
	// Majority of elements are {text} blocks.
	return withText > 0 && withText*2 >= len(arr)
}

func blockTexts(arr []any) []string {
	var out []string
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			if s, ok := m["text"].(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// collectProse recursively gathers prose-like strings (generic fallback).
func collectProse(v any) []string {
	var out []string
	var walk func(node any)
	walk = func(node any) {
		switch t := node.(type) {
		case map[string]any:
			for _, val := range t {
				walk(val)
			}
		case []any:
			for _, e := range t {
				walk(e)
			}
		case string:
			if isProse(t) {
				out = append(out, t)
			}
		}
	}
	walk(v)
	return out
}

// isProse reports whether s looks like natural-language prose rather than a
// URL, label, or code fragment.
func isProse(s string) bool {
	trimmed := strings.TrimSpace(s)
	if len([]rune(trimmed)) < 120 {
		return false
	}
	words := strings.Fields(trimmed)
	if len(words) < 18 {
		return false
	}
	letters, total := 0, 0
	for _, r := range trimmed {
		total++
		if unicode.IsLetter(r) || unicode.IsSpace(r) || unicode.IsPunct(r) {
			letters++
		}
	}
	return total > 0 && float64(letters)/float64(total) > 0.92
}

func firstStringField(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// stripTags removes HTML tags from s.
func stripTags(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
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
	return b.String()
}

// normalizeText collapses whitespace and sanitizes for persistence.
func normalizeText(s string) string {
	return strings.Join(strings.Fields(sanitizeText(s)), " ")
}
