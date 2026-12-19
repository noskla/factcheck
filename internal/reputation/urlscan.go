package reputation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// UrlscanProvider is the production urlscan.io LOOKUP adapter. It only
// searches existing scan data; it never submits the target to urlscan.io,
// because a submission would itself initiate third-party contact.
type UrlscanProvider struct {
	APIKey  string
	BaseURL string // defaults to https://urlscan.io; overridable for tests
	Client  *http.Client
}

// NewUrlscanProvider builds a lookup-only adapter. The key is server-side
// only and never appears in errors or logs.
func NewUrlscanProvider(apiKey string) (*UrlscanProvider, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("urlscan: API key is required")
	}
	return &UrlscanProvider{
		APIKey:  apiKey,
		BaseURL: "https://urlscan.io",
		Client:  &http.Client{Timeout: 20 * time.Second},
	}, nil
}

type urlscanSearchResponse struct {
	Results []struct {
		Page struct {
			Domain string `json:"domain"`
		} `json:"page"`
		Stats struct {
			Malicious  int `json:"malicious"`
			Suspicious int `json:"suspicious"`
		} `json:"stats"`
		Verdicts struct {
			Overall struct {
				Malicious bool `json:"malicious"`
				Score     int  `json:"score"`
			} `json:"overall"`
		} `json:"verdicts"`
	} `json:"results"`
	Total int `json:"total"`
}

// Lookup searches urlscan.io for existing reputation data on the host.
// Absent data, errors, and rate limits all map to VerdictUnknown (fail
// closed), never to safe.
func (p *UrlscanProvider) Lookup(ctx context.Context, host string) (LookupResult, error) {
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	base := strings.TrimRight(p.BaseURL, "/")

	q := url.Values{}
	q.Set("q", "domain:"+host)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/search/?"+q.Encode(), nil)
	if err != nil {
		return LookupResult{Verdict: VerdictUnknown}, fmt.Errorf("urlscan: build request: %w", err)
	}
	req.Header.Set("API-Key", p.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return LookupResult{Verdict: VerdictUnknown}, fmt.Errorf("urlscan: request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return LookupResult{Verdict: VerdictUnknown}, fmt.Errorf("urlscan: transient HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return LookupResult{Verdict: VerdictUnknown}, fmt.Errorf("urlscan: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return LookupResult{Verdict: VerdictUnknown}, fmt.Errorf("urlscan: read response: %w", err)
	}

	var parsed urlscanSearchResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return LookupResult{Verdict: VerdictUnknown}, fmt.Errorf("urlscan: decode response: %w", err)
	}
	if parsed.Total == 0 || len(parsed.Results) == 0 {
		// No data: unknown, not safe.
		return LookupResult{Verdict: VerdictUnknown}, nil
	}

	// Aggregate the most recent results: any malicious verdict makes the
	// host unsafe; otherwise a clean history is safe.
	worstScore := 0
	malicious := false
	for _, r := range parsed.Results {
		if r.Verdicts.Overall.Malicious || r.Stats.Malicious > 0 {
			malicious = true
		}
		if r.Verdicts.Overall.Score > worstScore {
			worstScore = r.Verdicts.Overall.Score
		}
	}
	if malicious {
		return LookupResult{Verdict: VerdictUnsafe, Score: &worstScore}, nil
	}
	return LookupResult{Verdict: VerdictSafe, Score: &worstScore}, nil
}

// DevFailOpenLookup is used ONLY in local development when no urlscan.io key
// is configured. It reports VerdictUnknown; the pipeline's AllowUnknown
// policy decides whether to proceed, and logs a prominent warning on every
// fetch. It must never be wired in production.
type DevFailOpenLookup struct{}

func (DevFailOpenLookup) Lookup(ctx context.Context, host string) (LookupResult, error) {
	return LookupResult{Verdict: VerdictUnknown}, nil
}

// UnknownPublisher returns "unknown" publisher leaning when no publisher
// reputation provider is configured. Absent evidence must display unknown,
// never an invented label.
type UnknownPublisher struct{}

func (UnknownPublisher) LookupPublisher(ctx context.Context, registrableDomain string) (PublisherLeaning, error) {
	return PublisherLeaning{Label: "unknown", Provider: "none", Confidence: "none"}, nil
}
