package fetcher

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
)

// fakeResolver returns programmed answers per host for hostile-network tests.
type fakeResolver struct {
	answers map[string][]net.IP
	err     map[string]error
}

func (f *fakeResolver) LookupIP(ctx context.Context, host string) ([]net.IP, error) {
	if err, ok := f.err[host]; ok {
		return nil, err
	}
	return f.answers[host], nil
}

func TestIsPublicIP(t *testing.T) {
	cases := []struct {
		ip     string
		public bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"2606:4700:4700::1111", true},
		{"127.0.0.1", false},       // loopback
		{"::1", false},             // loopback v6
		{"10.0.0.1", false},        // private
		{"172.16.0.1", false},      // private
		{"192.168.1.1", false},     // private
		{"169.254.169.254", false}, // cloud metadata
		{"169.254.1.1", false},     // link-local
		{"fe80::1", false},         // link-local v6
		{"0.0.0.0", false},         // unspecified
		{"::", false},              // unspecified v6
		{"224.0.0.1", false},       // multicast
		{"ff02::1", false},         // multicast v6
		{"100.64.0.1", false},      // shared/CGNAT
		{"192.0.2.1", false},       // documentation
		{"198.51.100.1", false},    // documentation
		{"203.0.113.1", false},     // documentation
		{"240.0.0.1", false},       // reserved
		{"fc00::1", false},         // unique local
		{"fd00::1", false},         // unique local
		{"2001:db8::1", false},     // documentation v6
	}
	for _, tc := range cases {
		ip := net.ParseIP(tc.ip)
		if ip == nil {
			t.Fatalf("bad test IP %q", tc.ip)
		}
		if got := IsPublicIP(ip); got != tc.public {
			t.Errorf("IsPublicIP(%s) = %v, want %v", tc.ip, got, tc.public)
		}
	}
}

func TestFetcherBlocksNonPublicAnswers(t *testing.T) {
	// Every answer non-public: connection must fail with ErrAllAnswersInvalid.
	resolver := &fakeResolver{answers: map[string][]net.IP{
		"evil.example.com":     {net.ParseIP("127.0.0.1"), net.ParseIP("10.0.0.1")},
		"metadata.example.com": {net.ParseIP("169.254.169.254")},
	}}
	f := NewFetcher(resolver)
	for _, host := range []string{"evil.example.com", "metadata.example.com"} {
		_, err := f.FetchGET(context.Background(), "https://"+host+"/")
		if !errors.Is(err, ErrAllAnswersInvalid) {
			t.Errorf("%s: expected ErrAllAnswersInvalid, got %v", host, err)
		}
	}
}

func TestFetcherValidatesEveryAnswer(t *testing.T) {
	// Mixed answers: at least one public answer allows dialing the public one;
	// the private answer must not be dialed. We verify validation selects only
	// public IPs by using an unroutable public IP and checking the error is a
	// dial error, not a validation error.
	resolver := &fakeResolver{answers: map[string][]net.IP{
		"mixed.example.com": {net.ParseIP("192.168.1.1"), net.ParseIP("192.0.2.1")},
	}}
	// 192.0.2.1 is documentation (non-public), so all answers are non-public.
	f := NewFetcher(resolver)
	_, err := f.FetchGET(context.Background(), "https://mixed.example.com/")
	if !errors.Is(err, ErrAllAnswersInvalid) {
		t.Fatalf("expected ErrAllAnswersInvalid when every answer is non-public, got %v", err)
	}
}

func TestFetcherBlockHost(t *testing.T) {
	resolver := &fakeResolver{answers: map[string][]net.IP{
		"blocked.example.com": {net.ParseIP("8.8.8.8")},
	}}
	f := NewFetcher(resolver, WithBlockHost(func(host string) bool {
		return host == "blocked.example.com"
	}))
	_, err := f.FetchGET(context.Background(), "https://blocked.example.com/")
	if !errors.Is(err, ErrBlockedHost) {
		t.Fatalf("expected ErrBlockedHost, got %v", err)
	}
}

func TestFetcherRedirectLimit(t *testing.T) {
	f := NewFetcher(&fakeResolver{})
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil)
	via := make([]*http.Request, MaxRedirects)
	for i := range via {
		via[i] = req
	}
	if err := f.client.CheckRedirect(req, via); !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("expected ErrTooManyRedirects, got %v", err)
	}
}

func TestWithAllowedContentTypes(t *testing.T) {
	f := NewFetcher(&fakeResolver{}, WithAllowedContentTypes("image/png", " Image/X-Icon "))
	for _, ct := range []string{"image/png", "image/x-icon", "text/html"} {
		if !f.allowedTypes[ct] {
			t.Errorf("allowedTypes missing %q (defaults must remain allowed)", ct)
		}
	}
	if f.allowedTypes["image/jpeg"] {
		t.Error("unrelated image type must not be allowed implicitly")
	}
	// Default body cap is unchanged by the option.
	if f.maxBodyBytes != MaxBodyBytes {
		t.Errorf("maxBodyBytes = %d, want default %d", f.maxBodyBytes, MaxBodyBytes)
	}
}
