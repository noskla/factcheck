// Package articles provides canonical URL handling, cache keys, and article records.
package articles

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/net/idna"
)

// conservativeURLRegex is a secondary syntax check; net/url parsing, the
// explicit scheme check, IDNA normalization, and hostname validation are
// authoritative. It rejects whitespace, angle brackets, and quotes, and
// requires a scheme:// shape. Case-insensitive; non-ASCII hosts are allowed
// here and normalized by IDNA below.
var conservativeURLRegex = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.\-]*://[^\s<>"]+$`)

// trackingParams are removed during canonicalization because they do not
// change the meaning of the document.
var trackingParams = map[string]bool{
	"utm_source": true, "utm_medium": true, "utm_campaign": true,
	"utm_term": true, "utm_content": true, "utm_id": true,
	"gclid": true, "fbclid": true, "mc_cid": true, "mc_eid": true,
	"ref": true, "ref_src": true, "source": true,
}

var (
	ErrInvalidScheme     = errors.New("only http and https schemes are allowed")
	ErrInvalidURL        = errors.New("invalid URL")
	ErrCredentialsInURL  = errors.New("embedded credentials are not allowed")
	ErrInvalidPort       = errors.New("unexpected port")
	ErrMalformedHostname = errors.New("malformed hostname")
	ErrLocalSuffix       = errors.New("local hostnames are not allowed")
)

// CanonicalURL is the normalized form of a submitted URL.
type CanonicalURL struct {
	URL  *url.URL
	Hash string // SHA-256 hex of the canonical string
}

func (c CanonicalURL) String() string { return c.URL.String() }

// ParseAndCanonicalize validates syntax and normalizes a submitted URL.
func ParseAndCanonicalize(raw string) (CanonicalURL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return CanonicalURL{}, ErrInvalidURL
	}
	if !conservativeURLRegex.MatchString(raw) {
		return CanonicalURL{}, ErrInvalidURL
	}
	u, err := url.Parse(raw)
	if err != nil {
		return CanonicalURL{}, fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return CanonicalURL{}, ErrInvalidScheme
	}
	u.Scheme = scheme

	if u.User != nil {
		return CanonicalURL{}, ErrCredentialsInURL
	}

	host := u.Hostname()
	if host == "" {
		return CanonicalURL{}, ErrMalformedHostname
	}
	// Normalize IDNA hostnames before comparison.
	asciiHost, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return CanonicalURL{}, fmt.Errorf("%w: %v", ErrMalformedHostname, err)
	}
	asciiHost = strings.ToLower(asciiHost)
	if isLocalHostname(asciiHost) {
		return CanonicalURL{}, ErrLocalSuffix
	}
	if !validHostname(asciiHost) {
		return CanonicalURL{}, ErrMalformedHostname
	}

	port := u.Port()
	if port != "" {
		switch {
		case scheme == "https" && port == "443":
			port = ""
		case scheme == "http" && port == "80":
			port = ""
		default:
			return CanonicalURL{}, ErrInvalidPort
		}
	}
	if strings.Contains(asciiHost, ":") { // IPv6 literal
		u.Host = "[" + asciiHost + "]"
	} else {
		u.Host = asciiHost
	}
	if port != "" {
		u.Host = net.JoinHostPort(asciiHost, port)
	}

	// Drop fragments; they are client-side only.
	u.Fragment = ""

	// Remove known tracking parameters, keep meaningful ones, sort for stability.
	q := u.Query()
	kept := url.Values{}
	for k, vs := range q {
		if trackingParams[strings.ToLower(k)] {
			continue
		}
		for _, v := range vs {
			kept.Add(k, v)
		}
	}
	// Sort keys for a stable canonical form.
	keys := make([]string, 0, len(kept))
	for k := range kept {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	sorted := url.Values{}
	for _, k := range keys {
		vs := kept[k]
		sort.Strings(vs)
		for _, v := range vs {
			sorted.Add(k, v)
		}
	}
	u.RawQuery = sorted.Encode()

	// Normalize empty path to "/".
	if u.Path == "" {
		u.Path = "/"
	}

	s := u.String()
	sum := sha256.Sum256([]byte(s))
	return CanonicalURL{URL: u, Hash: hex.EncodeToString(sum[:])}, nil
}

// HashString returns the SHA-256 hex digest of s. Used for content and
// evidence-bundle hashes.
func HashString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func isLocalHostname(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") ||
		strings.HasSuffix(h, ".home.arpa") || h == "metadata.google.internal" {
		return true
	}
	return false
}

func validHostname(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return true // IP literals validated later by the fetcher
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// RegistrableDomain returns an approximation of the registrable domain
// (last two labels). A full public-suffix implementation can replace this.
func RegistrableDomain(host string) string {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if ip := net.ParseIP(h); ip != nil {
		return h
	}
	parts := strings.Split(h, ".")
	if len(parts) <= 2 {
		return h
	}
	return strings.Join(parts[len(parts)-2:], ".")
}
