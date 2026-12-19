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

// Search queries Staan.AI and returns normalized candidates. The API only
// accepts count=10 per request (any other value returns HTTP 400 — verified
// against the live API), so larger limits are served by paginating with the
// offset parameter (verified live: offset=10 returns a disjoint result set).
// Pagination is capped at staanMaxPages to bound request count and latency;
// callers cannot obtain more than staanMaxPages*10 candidates per query.
func (p *StaanProvider) Search(ctx context.Context, query string, limit int) ([]Candidate, error) {
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	base := strings.TrimRight(p.BaseURL, "/")

	pages := 1
	if limit > staanPageSize {
		pages = (limit + staanPageSize - 1) / staanPageSize
		if pages > staanMaxPages {
			pages = staanMaxPages
		}
	}
	var out []Candidate
	for page := 0; page < pages; page++ {
		results, raw, err := p.fetchPage(ctx, client, base, query, page*staanPageSize)
		if err != nil {
			return nil, err
		}
		out = append(out, results...)
		if raw < staanPageSize {
			break // short page: no more results for this query
		}
	}
	return out, nil
}

const (
	staanPageSize = 10
	staanMaxPages = 2
)

// fetchPage requests one result page and returns the normalized candidates
// plus the raw result count (before empty-URL filtering).
func (p *StaanProvider) fetchPage(ctx context.Context, client *http.Client, base, query string, offset int) ([]Candidate, int, error) {
	q := url.Values{}
	q.Set("q", query)
	q.Set("count", strconv.Itoa(staanPageSize))
	q.Set("offset", strconv.Itoa(offset))
	q.Set("market", p.Market)
	q.Set("safesearch", "strict")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v2/search/web?"+q.Encode(), nil)
	if err != nil {
		return nil, 0, fmt.Errorf("staan: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("staan: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("staan: read response: %w", err)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return nil, 0, fmt.Errorf("staan: transient HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("staan: HTTP %d", resp.StatusCode)
	}

	var parsed staanResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, 0, fmt.Errorf("staan: decode response: %w", err)
	}
	raw := len(parsed.Web.Results)
	out := make([]Candidate, 0, raw)
	for _, r := range parsed.Web.Results {
		if r.URL == "" {
			continue
		}
		out = append(out, Candidate{URL: r.URL, Title: r.Title, Snippet: r.Snippet})
	}
	return out, raw, nil
}
