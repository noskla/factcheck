package favicon

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"factcheck/internal/fetcher"
)

// --- Fakes ---

type fakeGetter struct {
	docs  map[string]*fetcher.Document
	errs  map[string]error
	calls map[string]int
}

func newFakeGetter() *fakeGetter {
	return &fakeGetter{docs: map[string]*fetcher.Document{}, errs: map[string]error{}, calls: map[string]int{}}
}

func (f *fakeGetter) setDoc(rawURL string, status int, contentType string, body []byte) {
	f.docs[rawURL] = &fetcher.Document{
		URL: rawURL, StatusCode: status, ContentType: contentType, Body: body,
		Header: map[string][]string{},
	}
}

func (f *fakeGetter) FetchGET(_ context.Context, rawURL string) (*fetcher.Document, error) {
	f.calls[rawURL]++
	if err, ok := f.errs[rawURL]; ok {
		return nil, err
	}
	if doc, ok := f.docs[rawURL]; ok {
		return doc, nil
	}
	return nil, fmt.Errorf("no fixture for %s", rawURL)
}

type fakeAllowlist struct {
	allowed bool
	calls   int
}

func (a *fakeAllowlist) Allowed(_ context.Context, _ string) (bool, error) {
	a.calls++
	return a.allowed, nil
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func newTestService(icons, pages *fakeGetter, allowed bool) (*Service, *fakeAllowlist, *fakeClock) {
	al := &fakeAllowlist{allowed: allowed}
	clk := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	svc := NewService(icons, pages, al, clk, slog.Default())
	return svc, al, clk
}

var icoBytes = []byte{0, 0, 1, 0, 9, 9, 9, 9}
var pngBytes = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}

// --- Tests ---

func TestGetServesFaviconICOAndCaches(t *testing.T) {
	icons, pages := newFakeGetter(), newFakeGetter()
	icons.setDoc("https://example.com/favicon.ico", 200, "image/x-icon", icoBytes)
	svc, _, _ := newTestService(icons, pages, true)

	res, err := svc.Get(context.Background(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || res.ContentType != "image/x-icon" || string(res.Body) != string(icoBytes) {
		t.Fatalf("unexpected result: %+v", res)
	}
	// Second call is served from cache: no new fetches.
	if _, err := svc.Get(context.Background(), "example.com"); err != nil {
		t.Fatal(err)
	}
	if icons.calls["https://example.com/favicon.ico"] != 1 {
		t.Fatalf("expected 1 fetch, got %d", icons.calls["https://example.com/favicon.ico"])
	}
	if pages.calls["https://example.com/"] != 0 {
		t.Fatal("HTML discovery must not run when favicon.ico succeeds")
	}
}

func TestGetFallsBackToHTMLIconLink(t *testing.T) {
	icons, pages := newFakeGetter(), newFakeGetter()
	icons.setDoc("https://example.com/favicon.ico", 404, "text/html", []byte("nope"))
	pages.setDoc("https://example.com/", 200, "text/html", []byte(
		`<html><head><link rel="icon" href="/static/icon.png"></head><body>x</body></html>`))
	icons.setDoc("https://example.com/static/icon.png", 200, "image/png", pngBytes)
	svc, _, _ := newTestService(icons, pages, true)

	res, err := svc.Get(context.Background(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || res.ContentType != "image/png" {
		t.Fatalf("expected discovered png icon, got %+v", res)
	}
	if icons.calls["https://example.com/static/icon.png"] != 1 {
		t.Fatal("relative href was not resolved against the page URL")
	}
}

func TestGetPrefersAppleTouchIcon(t *testing.T) {
	icons, pages := newFakeGetter(), newFakeGetter()
	icons.setDoc("https://example.com/favicon.ico", 404, "text/html", []byte("nope"))
	pages.setDoc("https://example.com/", 200, "text/html", []byte(
		`<head>
		   <link rel="icon" href="/small.png">
		   <link rel="apple-touch-icon" href="/large.png">
		 </head>`))
	icons.setDoc("https://example.com/small.png", 200, "image/png", []byte("small"))
	icons.setDoc("https://example.com/large.png", 200, "image/png", []byte("large"))
	svc, _, _ := newTestService(icons, pages, true)

	res, err := svc.Get(context.Background(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Body) != "large" {
		t.Fatalf("expected apple-touch-icon to win, got %q", res.Body)
	}
	if icons.calls["https://example.com/small.png"] != 0 {
		t.Fatal("lower-priority candidate should not be fetched after success")
	}
}

func TestGetRejectsNonImageContent(t *testing.T) {
	icons, pages := newFakeGetter(), newFakeGetter()
	// Server returns an HTML error page with status 200 and no icon links.
	icons.setDoc("https://example.com/favicon.ico", 200, "text/html", []byte("<html>not an icon</html>"))
	pages.setDoc("https://example.com/", 200, "text/html", []byte("<html><head></head></html>"))
	svc, _, _ := newTestService(icons, pages, true)

	res, err := svc.Get(context.Background(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if res.Found {
		t.Fatal("HTML content must never be served as an icon")
	}
}

func TestGetSniffsContentTypeWhenHeaderMissing(t *testing.T) {
	icons, pages := newFakeGetter(), newFakeGetter()
	icons.setDoc("https://example.com/favicon.ico", 200, "", pngBytes)
	svc, _, _ := newTestService(icons, pages, true)

	res, err := svc.Get(context.Background(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || res.ContentType != "image/png" {
		t.Fatalf("expected sniffed image/png, got %+v", res)
	}
}

func TestGetDomainNotAllowlistedDoesNotFetch(t *testing.T) {
	icons, pages := newFakeGetter(), newFakeGetter()
	svc, al, _ := newTestService(icons, pages, false)

	res, err := svc.Get(context.Background(), "unknown.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if res.Found {
		t.Fatal("unknown domain must not be served")
	}
	if al.calls != 1 {
		t.Fatalf("allowlist calls = %d, want 1", al.calls)
	}
	if len(icons.calls) != 0 || len(pages.calls) != 0 {
		t.Fatal("no target fetch may happen for a non-allowlisted domain")
	}
}

func TestGetRejectsInvalidDomains(t *testing.T) {
	icons, pages := newFakeGetter(), newFakeGetter()
	svc, al, _ := newTestService(icons, pages, true)
	for _, d := range []string{
		"127.0.0.1", "::1", "javascript:alert(1)", "evil.com/path", "evil.com:8080",
		"-bad.com", "bad-.com", "no-dots", "", "a..b", "https://example.com",
	} {
		res, err := svc.Get(context.Background(), d)
		if err != nil {
			t.Fatalf("%q: %v", d, err)
		}
		if res.Found {
			t.Fatalf("%q: invalid domain must not resolve", d)
		}
	}
	if al.calls != 0 {
		t.Fatal("invalid domains must be rejected before the allowlist lookup")
	}
	if len(icons.calls) != 0 {
		t.Fatal("invalid domains must not trigger fetches")
	}
}

func TestGetNegativeCacheExpiry(t *testing.T) {
	icons, pages := newFakeGetter(), newFakeGetter()
	// Nothing programmed: every fetch fails.
	svc, _, clk := newTestService(icons, pages, true)

	if res, _ := svc.Get(context.Background(), "example.com"); res.Found {
		t.Fatal("expected not found")
	}
	first := icons.calls["https://example.com/favicon.ico"]
	if first != 1 {
		t.Fatalf("fetches = %d, want 1", first)
	}
	// Within the negative TTL: served from cache, no refetch.
	clk.now = clk.now.Add(30 * time.Minute)
	_, _ = svc.Get(context.Background(), "example.com")
	if icons.calls["https://example.com/favicon.ico"] != 1 {
		t.Fatal("negative entry must be cached within its TTL")
	}
	// After expiry: refetches.
	clk.now = clk.now.Add(NegativeTTL)
	_, _ = svc.Get(context.Background(), "example.com")
	if icons.calls["https://example.com/favicon.ico"] != 2 {
		t.Fatal("negative entry must be retried after its TTL")
	}
}

func TestGetPositiveCacheExpiry(t *testing.T) {
	icons, pages := newFakeGetter(), newFakeGetter()
	icons.setDoc("https://example.com/favicon.ico", 200, "image/x-icon", icoBytes)
	svc, _, clk := newTestService(icons, pages, true)

	_, _ = svc.Get(context.Background(), "example.com")
	if icons.calls["https://example.com/favicon.ico"] != 1 {
		t.Fatal("expected one fetch")
	}
	clk.now = clk.now.Add(PositiveTTL + time.Minute)
	_, _ = svc.Get(context.Background(), "example.com")
	if icons.calls["https://example.com/favicon.ico"] != 2 {
		t.Fatal("positive entry must be refreshed after its TTL")
	}
}

func TestIconLinksParsing(t *testing.T) {
	base, _ := url.Parse("https://example.com/some/page")
	html := []byte(`<head>
		<LINK REL='Shortcut Icon' HREF='/a.ico'>
		<link rel=icon href=/b.png>
		<link rel="stylesheet" href="/style.css">
		<link rel="icon" href="data:image/png;base64,AAAA">
		<link rel="apple-touch-icon" href="https://cdn.example.com/touch.png">
		<link rel="mask-icon" href="/mask.svg">
		<link rel="icon" href="/c.png">
		<link rel="icon" href="/d.png">
	</head>`)
	got := iconLinks(html, base)
	want := []string{
		"https://cdn.example.com/touch.png", // apple-touch-icon first
		"https://example.com/a.ico",         // shortcut icon
		"https://example.com/b.png",         // icon (unquoted attrs)
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("candidate %d = %q, want %q (all: %v)", i, got[i], want[i], got)
		}
	}
}

func TestSniffImageType(t *testing.T) {
	cases := []struct {
		body []byte
		want string
	}{
		{icoBytes, "image/x-icon"},
		{pngBytes, "image/png"},
		{[]byte{0xFF, 0xD8, 0xFF, 0xE0}, "image/jpeg"},
		{[]byte("GIF89a"), "image/gif"},
		{[]byte("RIFF\x00\x00\x00\x00WEBP"), "image/webp"},
		{[]byte("\x00\x00\x00\x18ftypavif\x00"), "image/avif"},
		{[]byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg">`), "image/svg+xml"},
		{[]byte("<html>plain</html>"), ""},
		{[]byte(""), ""},
	}
	for _, tc := range cases {
		if got := sniffImageType(tc.body); got != tc.want {
			t.Errorf("sniffImageType(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}
}
