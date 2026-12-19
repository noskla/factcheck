// Package favicon resolves, validates, and caches publisher site icons for
// the publisher-reputation card. All target contact goes through the
// SSRF-safe fetcher (pinned public IPs, redirect inspection, protocol and
// size limits), and only domains already known to the database with an
// allowed consent state are served, so the endpoint cannot be abused as an
// open fetching proxy. Served bytes are always validated images; the HTTP
// handler additionally sandboxes responses (see cmd/api).
package favicon

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"factcheck/internal/articles"
	"factcheck/internal/fetcher"
	"factcheck/internal/storage"
)

const (
	// PositiveTTL is how long a successfully resolved icon is cached.
	PositiveTTL = 7 * 24 * time.Hour
	// NegativeTTL is how long a failed resolution is cached before retrying.
	NegativeTTL = time.Hour
	// MaxIconBytes caps icon responses; the icon fetcher enforces the same
	// limit at the transport layer.
	MaxIconBytes = 256 << 10 // 256 KiB
	// maxCacheEntries bounds the in-memory cache.
	maxCacheEntries = 512
	// maxCandidates bounds how many discovered icon URLs are tried.
	maxCandidates = 3
)

// ImageContentTypes are the response content types accepted for icons.
// SVG is accepted but always served under a restrictive CSP sandbox by the
// HTTP handler, so it cannot execute script in our origin.
var ImageContentTypes = []string{
	"image/x-icon",
	"image/vnd.microsoft.icon",
	"image/png",
	"image/jpeg",
	"image/gif",
	"image/svg+xml",
	"image/webp",
	"image/avif",
	"image/bmp",
}

// Getter is the subset of the SSRF-safe fetcher the service needs. The
// production wiring passes two fetchers built on the same protected
// transport: an image-only one with a small body cap, and an HTML one for
// icon link discovery.
type Getter interface {
	FetchGET(ctx context.Context, rawURL string) (*fetcher.Document, error)
}

// Allowlist decides whether a domain may have its icon fetched and served.
type Allowlist interface {
	Allowed(ctx context.Context, domain string) (bool, error)
}

// StorageAllowlist authorizes domains known to the database (previously
// analyzed publishers) that are not consent-denied, including
// registrable-level denials.
type StorageAllowlist struct{ DB *sql.DB }

// Allowed implements Allowlist.
func (s StorageAllowlist) Allowed(ctx context.Context, domain string) (bool, error) {
	return storage.PublisherIconAllowed(ctx, s.DB, domain, articles.RegistrableDomain(domain))
}

// Clock supplies the current time for cache expiry.
type Clock interface{ Now() time.Time }

// RealClock reads the system clock in UTC.
type RealClock struct{}

// Now implements Clock.
func (RealClock) Now() time.Time { return time.Now().UTC() }

// Result is one resolved icon.
type Result struct {
	Body        []byte
	ContentType string
	Found       bool
}

// Service resolves and caches publisher icons.
type Service struct {
	icons     Getter
	pages     Getter
	allowlist Allowlist
	clock     Clock
	logger    *slog.Logger

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	body        []byte
	contentType string
	found       bool
	expiresAt   time.Time
}

// NewService builds the icon service. icons must be an image-only fetcher
// with MaxIconBytes cap; pages an HTML fetcher for link discovery.
func NewService(icons, pages Getter, allowlist Allowlist, clock Clock, logger *slog.Logger) *Service {
	return &Service{
		icons:     icons,
		pages:     pages,
		allowlist: allowlist,
		clock:     clock,
		logger:    logger,
		cache:     map[string]cacheEntry{},
	}
}

var hostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// Get returns the cached or freshly resolved icon for a publisher domain.
// Invalid hostnames, IP literals, and domains that are unknown to the
// database or consent-denied yield Found=false without any target fetch.
func (s *Service) Get(ctx context.Context, domain string) (Result, error) {
	domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if len(domain) > 253 || !hostRE.MatchString(domain) || net.ParseIP(domain) != nil {
		return Result{}, nil
	}
	if res, ok := s.cached(domain); ok {
		return res, nil
	}
	allowed, err := s.allowlist.Allowed(ctx, domain)
	if err != nil {
		return Result{}, fmt.Errorf("icon allowlist: %w", err)
	}
	if !allowed {
		s.store(domain, Result{})
		return Result{}, nil
	}
	res := s.resolve(ctx, domain)
	s.store(domain, res)
	return res, nil
}

// resolve fetches the icon, trying the conventional location first and then
// icon links discovered in the homepage HTML.
func (s *Service) resolve(ctx context.Context, domain string) Result {
	if res, ok := s.fetchIcon(ctx, "https://"+domain+"/favicon.ico"); ok {
		return res
	}
	page, err := s.pages.FetchGET(ctx, "https://"+domain+"/")
	if err != nil || page.StatusCode != 200 {
		s.logger.Warn("icon discovery page fetch failed", "host", domain)
		return Result{}
	}
	base, err := url.Parse(page.URL)
	if err != nil {
		return Result{}
	}
	for _, href := range iconLinks(page.Body, base) {
		if res, ok := s.fetchIcon(ctx, href); ok {
			return res
		}
	}
	return Result{}
}

// fetchIcon fetches one candidate URL and validates that it is a real image.
func (s *Service) fetchIcon(ctx context.Context, rawURL string) (Result, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return Result{}, false
	}
	doc, err := s.icons.FetchGET(ctx, rawURL)
	if err != nil || doc.StatusCode != 200 || len(doc.Body) == 0 {
		return Result{}, false
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(doc.ContentType, ";")[0]))
	if !imageTypeAllowed(ct) {
		// Servers frequently omit or misstate icon content types; fall back
		// to magic-byte detection. We declare the detected type ourselves.
		ct = sniffImageType(doc.Body)
	}
	if ct == "" {
		return Result{}, false
	}
	return Result{Body: doc.Body, ContentType: ct, Found: true}, true
}

func imageTypeAllowed(ct string) bool {
	for _, t := range ImageContentTypes {
		if ct == t {
			return true
		}
	}
	return false
}

// sniffImageType detects common image formats from magic bytes when the
// server omits or misstates the content type. Returns "" when unknown.
func sniffImageType(b []byte) string {
	switch {
	case len(b) >= 4 && b[0] == 0 && b[1] == 0 && b[2] == 1 && b[3] == 0:
		return "image/x-icon" // ICO
	case len(b) >= 4 && b[0] == 0 && b[1] == 0 && b[2] == 2 && b[3] == 0:
		return "image/x-icon" // CUR, served as icon
	case len(b) >= 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return "image/jpeg"
	case len(b) >= 6 && (string(b[:6]) == "GIF87a" || string(b[:6]) == "GIF89a"):
		return "image/gif"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	case len(b) >= 12 && string(b[4:12]) == "ftypavif":
		return "image/avif"
	}
	// SVG is text-based: look for an <svg tag near the start (after any XML
	// declaration or doctype).
	head := b
	if len(head) > 512 {
		head = head[:512]
	}
	if strings.Contains(string(head), "<svg") {
		return "image/svg+xml"
	}
	return ""
}

var (
	linkTagRE = regexp.MustCompile(`(?is)<link\b[^>]*?>`)
	attrRE    = regexp.MustCompile(`(?is)([a-z-]+)\s*=\s*"([^"]*)"|([a-z-]+)\s*=\s*'([^']*)'|([a-z-]+)\s*=\s*([^\s>"']+)`)
)

// iconLinks extracts candidate icon URLs from HTML <link> tags, best first:
// apple-touch-icon (usually high-resolution), then icon / shortcut icon.
// Relative hrefs resolve against the page URL; non-http(s) and data: URLs
// are skipped. At most maxCandidates URLs are returned.
func iconLinks(body []byte, base *url.URL) []string {
	type candidate struct {
		href  string
		score int
	}
	var cands []candidate
	for _, tag := range linkTagRE.FindAll(body, -1) {
		attrs := map[string]string{}
		for _, m := range attrRE.FindAllSubmatch(tag, -1) {
			for i := 1; i <= 5; i += 2 {
				if len(m[i]) > 0 {
					attrs[strings.ToLower(string(m[i]))] = string(m[i+1])
				}
			}
		}
		rel := strings.ToLower(attrs["rel"])
		if !strings.Contains(rel, "icon") {
			continue
		}
		href := strings.TrimSpace(attrs["href"])
		if href == "" {
			continue
		}
		score := 1
		switch {
		case strings.Contains(rel, "apple-touch-icon"):
			score = 3
		case rel == "icon" || strings.Contains(rel, "shortcut icon"):
			score = 2
		}
		cands = append(cands, candidate{href: href, score: score})
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	var out []string
	for _, c := range cands {
		ref, err := url.Parse(c.href)
		if err != nil {
			continue
		}
		abs := base.ResolveReference(ref)
		if abs.Scheme != "http" && abs.Scheme != "https" {
			continue
		}
		out = append(out, abs.String())
		if len(out) >= maxCandidates {
			break
		}
	}
	return out
}

func (s *Service) cached(domain string) (Result, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.cache[domain]
	if !ok || s.clock.Now().After(e.expiresAt) {
		return Result{}, false
	}
	return Result{Body: e.body, ContentType: e.contentType, Found: e.found}, true
}

func (s *Service) store(domain string, res Result) {
	ttl := NegativeTTL
	if res.Found {
		ttl = PositiveTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cache) >= maxCacheEntries {
		// Purge expired entries first; if none, drop one arbitrary entry.
		now := s.clock.Now()
		purged := false
		for k, e := range s.cache {
			if now.After(e.expiresAt) {
				delete(s.cache, k)
				purged = true
			}
		}
		if !purged {
			for k := range s.cache {
				delete(s.cache, k)
				break
			}
		}
	}
	s.cache[domain] = cacheEntry{
		body:        res.Body,
		contentType: res.ContentType,
		found:       res.Found,
		expiresAt:   s.clock.Now().Add(ttl),
	}
}
