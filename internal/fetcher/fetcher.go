// Package fetcher is the only package permitted to contact submitted or
// discovered target URLs. It enforces SSRF defenses: public-IP validation of
// every DNS answer, address pinning to prevent DNS rebinding, redirect
// revalidation, and strict time/byte/content-type limits.
package fetcher

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	// MaxBodyBytes caps response bodies.
	MaxBodyBytes = 2 << 20 // 2 MiB
	// MaxRedirects bounds redirect chains.
	MaxRedirects = 5
)

var (
	ErrNonPublicIP       = errors.New("non-public IP address blocked")
	ErrBlockedHost       = errors.New("host blocked by policy")
	ErrTooManyRedirects  = errors.New("too many redirects")
	ErrBodyTooLarge      = errors.New("response body too large")
	ErrUnsupportedType   = errors.New("unsupported content type")
	ErrAllAnswersInvalid = errors.New("no public IP in DNS answers")
)

// Resolver resolves hostnames to IP addresses. Injectable for hostile-network
// unit tests without real external requests.
type Resolver interface {
	LookupIP(ctx context.Context, host string) ([]net.IP, error)
}

// NetResolver uses the system resolver.
type NetResolver struct{ r *net.Resolver }

func NewNetResolver() *NetResolver { return &NetResolver{r: net.DefaultResolver} }

func (n *NetResolver) LookupIP(ctx context.Context, host string) ([]net.IP, error) {
	return n.r.LookupIP(ctx, "ip", host)
}

// IsPublicIP reports whether ip is a public unicast address. It rejects
// loopback, private, link-local, multicast, unspecified, reserved, and
// cloud-metadata ranges for both IPv4 and IPv6.
func IsPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// IPv4 reserved / documentation / shared / benchmarking ranges.
	if v4 := ip.To4(); v4 != nil {
		blocked := []string{
			"0.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "192.0.0.0/24",
			"192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
			"224.0.0.0/4", "240.0.0.0/4", "255.255.255.255/32",
			"169.254.169.254/32", // cloud metadata
		}
		for _, cidr := range blocked {
			_, n, _ := net.ParseCIDR(cidr)
			if n.Contains(v4) {
				return false
			}
		}
		return true
	}
	// IPv6: block unique-local, documentation, discard-only, and metadata-like.
	blocked6 := []string{
		"fc00::/7", "fd00::/8", "2001:db8::/32", "100::/64", "2001:2::/48",
		"ff00::/8", "::1/128", "::/128", "fe80::/10",
	}
	for _, cidr := range blocked6 {
		_, n, _ := net.ParseCIDR(cidr)
		if n.Contains(ip) {
			return false
		}
	}
	return true
}

// Document is a fetched, size-bounded response.
type Document struct {
	URL         string
	StatusCode  int
	ContentType string
	Body        []byte
	Header      http.Header
}

// Fetcher performs SSRF-safe HTTP GETs.
type Fetcher struct {
	resolver       Resolver
	client         *http.Client
	maxBodyBytes   int64
	allowedTypes   map[string]bool
	requestTimeout time.Duration
	// blockHost, when set, is consulted before every request (domain blacklist).
	blockHost func(host string) bool
}

// Option configures a Fetcher.
type Option func(*Fetcher)

func WithBlockHost(fn func(host string) bool) Option {
	return func(f *Fetcher) { f.blockHost = fn }
}

func WithMaxBodyBytes(n int64) Option {
	return func(f *Fetcher) { f.maxBodyBytes = n }
}

// WithAllowedContentTypes merges additional allowed response content types
// into the fetcher's allowlist (e.g. image types for icon fetching). The
// default document types remain allowed. All other protections (IP pinning,
// redirect inspection, size and time limits) are unchanged.
func WithAllowedContentTypes(types ...string) Option {
	return func(f *Fetcher) {
		for _, t := range types {
			f.allowedTypes[strings.ToLower(strings.TrimSpace(t))] = true
		}
	}
}

// NewFetcher builds a Fetcher with an injectable resolver. The dialer pins the
// validated IP for the connection while preserving Host header and TLS SNI.
func NewFetcher(resolver Resolver, opts ...Option) *Fetcher {
	f := &Fetcher{
		resolver:       resolver,
		maxBodyBytes:   MaxBodyBytes,
		requestTimeout: 20 * time.Second,
		allowedTypes: map[string]bool{
			"text/html":             true,
			"application/xhtml+xml": true,
			"text/plain":            true,
			"application/json":      true,
		},
	}
	for _, o := range opts {
		o(f)
	}

	transport := &http.Transport{
		// DialContext resolves, validates every answer, and pins a public IP.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := f.resolver.LookupIP(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("resolve %s: %w", host, err)
			}
			var public []net.IP
			for _, ip := range ips {
				if IsPublicIP(ip) {
					public = append(public, ip)
				}
			}
			if len(public) == 0 {
				return nil, fmt.Errorf("%w: %s", ErrAllAnswersInvalid, host)
			}
			// Pin the first public answer; validation and connection use the
			// same address, preventing DNS rebinding between check and connect.
			dialer := &net.Dialer{Timeout: 10 * time.Second}
			return dialer.DialContext(ctx, network, net.JoinHostPort(public[0].String(), port))
		},
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		MaxIdleConns:    10,
		IdleConnTimeout: 30 * time.Second,
	}

	f.client = &http.Client{
		Transport: transport,
		Timeout:   f.requestTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= MaxRedirects {
				return ErrTooManyRedirects
			}
			// Revalidate every redirect destination against the blocklist.
			if f.blockHost != nil && f.blockHost(req.URL.Hostname()) {
				return ErrBlockedHost
			}
			return nil
		},
	}
	return f
}

// FetchGET performs a validated GET. Every redirect target is re-resolved and
// revalidated by the dialer; the blocklist is consulted before the first
// request and on every redirect.
func (f *Fetcher) FetchGET(ctx context.Context, rawURL string) (*Document, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", "factcheck-bot/1.0 (+https://factcheck.local/bot)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.1")

	if f.blockHost != nil && f.blockHost(req.URL.Hostname()) {
		return nil, ErrBlockedHost
	}

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	ct := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if ct != "" && !f.allowedTypes[ct] {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedType, ct)
	}

	limited := io.LimitReader(resp.Body, f.maxBodyBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	if int64(len(body)) > f.maxBodyBytes {
		return nil, ErrBodyTooLarge
	}

	return &Document{
		URL:         resp.Request.URL.String(),
		StatusCode:  resp.StatusCode,
		ContentType: ct,
		Body:        body,
		Header:      resp.Header,
	}, nil
}
