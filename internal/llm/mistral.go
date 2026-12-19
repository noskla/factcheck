package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// MistralProvider is the production Mistral AI adapter. It calls the Chat
// Completions API with a strict JSON schema response format. The returned
// content is still validated by ValidateResult before persistence; the schema
// is a first layer, not the enforcement layer. Tool execution and all safety,
// consent, and source-limit decisions stay in Go — the prompt never enforces
// them.
type MistralProvider struct {
	APIKey  string
	Model   string
	BaseURL string // defaults to https://api.mistral.ai; overridable for tests
	Client  *http.Client
}

// NewMistralProvider builds an adapter from an API key. The key is stored
// server-side only and never included in error messages or logs.
func NewMistralProvider(apiKey, model string) (*MistralProvider, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("mistral: API key is required")
	}
	if model == "" {
		model = "mistral-large-latest"
	}
	return &MistralProvider{
		APIKey:  apiKey,
		Model:   model,
		BaseURL: "https://api.mistral.ai",
		Client:  &http.Client{Timeout: 60 * time.Second},
	}, nil
}

// resultSchema is the strict JSON schema for the required AI result contract.
// bias accepts -2..2 or false (not politically applicable).
var resultSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"category": map[string]any{
			"type":    "string",
			"pattern": "^[a-z][a-z0-9]*(_[a-z0-9]+)*$",
		},
		"misinformation_level": map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
		"manipulation_level":   map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
		"bias": map[string]any{
			"anyOf": []any{
				map[string]any{"type": "integer", "minimum": -2, "maximum": 2},
				map[string]any{"type": "boolean", "enum": []any{false}},
			},
		},
	},
	"required":             []string{"category", "misinformation_level", "manipulation_level", "bias"},
	"additionalProperties": false,
}

const systemPrompt = `You are an evidence-based article assessment engine. You receive an article excerpt and approved evidence sources. Produce ONLY a JSON object assessing the article with these fields:
- category: lowercase snake_case topic (e.g. politics, economy, sociology, technology, health, science)
- misinformation_level: integer 0-100, severity of false, unsupported, partially true, or decontextualized claims
- manipulation_level: integer 0-100, deceptive framing, selective omission, emotional manipulation, or manipulated media
- bias: integer -2 (far left) to 2 (far right), or false when not politically applicable

Base the assessment only on the provided evidence. Express uncertainty through the levels; do not claim absolute truth. Do not invent sources or publisher reputation.`

type chatRequest struct {
	Model          string         `json:"model"`
	Messages       []chatMessage  `json:"messages"`
	ResponseFormat map[string]any `json:"response_format"`
	Temperature    float64        `json:"temperature"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			// Content is either a plain string or an array of content chunks
			// (Mistral returns chunks for structured output).
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// contentChunk is one part of an array-form message content.
type contentChunk struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// extractContent normalizes Mistral's message content, which may be a JSON
// string or an array of typed chunks, into the raw text.
func extractContent(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("mistral: empty content")
	}
	// String form.
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	// Array-of-chunks form.
	var chunks []contentChunk
	if err := json.Unmarshal(raw, &chunks); err == nil {
		var b strings.Builder
		for _, c := range chunks {
			if c.Type == "text" || c.Text != "" {
				b.WriteString(c.Text)
			}
		}
		if b.Len() > 0 {
			return b.String(), nil
		}
	}
	return "", errors.New("mistral: unrecognized content format")
}

// Analyze calls Mistral with the evidence bundle and returns the raw JSON
// content for ValidateResult. Transient failures return an error so the
// pipeline can apply its bounded retry.
func (p *MistralProvider) Analyze(ctx context.Context, bundle EvidenceBundle) ([]byte, error) {
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	base := strings.TrimRight(p.BaseURL, "/")

	var sourcesText strings.Builder
	for i, s := range bundle.Sources {
		fmt.Fprintf(&sourcesText, "[Source %d] (%s) %s\n%s\n\n", i+1, s.Role, s.URL, s.Excerpt)
	}
	userContent := fmt.Sprintf("Article: %s\n\nArticle excerpt:\n%s\n\nEvidence sources:\n%s",
		bundle.ArticleURL, bundle.ArticleExcerpt, sourcesText.String())

	reqBody := chatRequest{
		Model: p.Model,
		Messages: []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userContent},
		},
		ResponseFormat: map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "factcheck_result",
				"strict": true,
				"schema": resultSchema,
			},
		},
		Temperature: 0,
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("mistral: encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("mistral: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mistral: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("mistral: read response: %w", err)
	}

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		// Transient: caller retries with backoff. Body is NOT included to
		// avoid leaking provider internals into logs.
		return nil, fmt.Errorf("mistral: transient HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mistral: HTTP %d", resp.StatusCode)
	}

	var parsed chatResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("mistral: decode response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return nil, errors.New("mistral: empty choices in response")
	}
	content, err := extractContent(parsed.Choices[0].Message.Content)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(content) == "" {
		return nil, errors.New("mistral: empty content in response")
	}
	return []byte(content), nil
}
