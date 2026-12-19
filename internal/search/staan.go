package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// StaanProvider is the production Staan.AI web-search adapter. Candidates
// returned here still pass through the same per-source reputation, SSRF,
// robots, and TDM checks as the submitted article; this adapter only
// normalizes the search response.
type StaanProvider struct {
	APIKey  string
	BaseURL string // defaults to https://api.staan.ai; overridable for tests
	Market  string // e.g. "en-us", "en-gb"; defaults to "en-us"
	Client  *http.Client
}

// NewStaanProvider builds an adapter from an API key. The key is server-side
// only and never appears in errors or logs.
func NewStaanProvider(apiKey, market string) (*StaanProvider, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("staan: API key is required")
	}
	if market == "" {
		market = "en-us"
	}
	return &StaanProvider{
		APIKey:  apiKey,
		BaseURL: "https://api.staan.ai",
		Market:  market,
		Client:  &http.Client{Timeout: 30 * time.Second},
	}, nil
}

type staanResponse struct {
	Web struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Snippet string `json:"snippet"`
		} `json:"results"`
	} `json:"web"`
}

// Search queries Staan.AI and returns normalized candidates.
func (p *StaanProvider) Search(ctx context.Context, query string, limit int) ([]Candidate, error) {
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	base := strings.TrimRight(p.BaseURL, "/")

	// Staan/Qwant rejects any count other than 10 with HTTP 400 — verified
	// against the live API (counts 5, 7, 8, 20, 25 all fail; 10 succeeds).
	// Always request its single page size; the Go source cap is enforced
	// later regardless of this provider page size, so callers cannot obtain
	// more candidates by passing a larger limit.
	limit = 10
	q := url.Values{}
	q.Set("q", query)
	q.Set("count", strconv.Itoa(limit))
	q.Set("market", p.Market)
	q.Set("safesearch", "strict")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v2/search/web?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("staan: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("staan: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("staan: read response: %w", err)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return nil, fmt.Errorf("staan: transient HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("staan: HTTP %d", resp.StatusCode)
	}

	var parsed staanResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("staan: decode response: %w", err)
	}
	out := make([]Candidate, 0, len(parsed.Web.Results))
	for _, r := range parsed.Web.Results {
		if r.URL == "" {
			continue
		}
		out = append(out, Candidate{URL: r.URL, Title: r.Title, Snippet: r.Snippet})
	}
	return out, nil
}
