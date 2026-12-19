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
		"rationale": map[string]any{
			"type":        "string",
			"description": "1-2 sentences explaining why these scores were assigned, referencing the article's claims/language and the evidence sources.",
		},
	},
	"required":             []string{"category", "misinformation_level", "manipulation_level", "bias", "rationale"},
	"additionalProperties": false,
}

const systemPrompt = `You are a rigorous, evidence-based fact-checking engine. You are given the FULL text of an article and a set of independent evidence sources gathered about its topic. Produce ONLY a single JSON object, no markdown, no commentary.

Carefully read the entire article before scoring. Do not default to 0 — evaluate the article's specific claims and language against the evidence.

Fields:
- category: lowercase snake_case topic (e.g. politics, economy, sociology, technology, health, science)
- misinformation_level: integer 0-100. Identify the article's specific factual claims and check them against the evidence sources. 0 = all checkable claims are supported by the evidence. Higher = claims that are false, unsupported, contradicted by the evidence, partially true, or decontextualized. If the evidence contradicts the article, score high. If the article makes no checkable factual claims (pure opinion), score low for misinformation but assess manipulation separately.
- manipulation_level: integer 0-100. Assess loaded or emotional language, sensational or misleading headlines, framing, selective omission of relevant facts, stereotyping, and opinion presented as fact. Opinion pieces using loaded language score higher here EVEN WHEN their facts are accurate. 0 = neutral, straight reporting.
- bias: integer -2 (far left), -1 (left), 0 (center), 1 (right), 2 (far right) describing the political leaning of the article's tone, or false when not politically applicable.
- rationale: 1-2 sentences explaining WHY you assigned these scores — cite the specific claims, language, or framing in the article and how the evidence sources support or contradict them.

Use the evidence sources to corroborate or contradict the article. Do not invent sources, facts, or publisher reputation. Do not claim absolute truth; score what the evidence supports.`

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
	var sourcesText strings.Builder
	for i, s := range bundle.Sources {
		fmt.Fprintf(&sourcesText, "[Source %d] (%s) %s\n%s\n\n", i+1, s.Role, s.URL, s.Excerpt)
	}
	if sourcesText.Len() == 0 {
		sourcesText.WriteString("(no independent evidence sources could be gathered)")
	}
	userContent := fmt.Sprintf("ARTICLE URL: %s\nARTICLE TITLE: %s\n\n=== FULL ARTICLE TEXT ===\n%s\n\n=== INDEPENDENT EVIDENCE SOURCES ON THIS TOPIC ===\n%s",
		bundle.ArticleURL, bundle.ArticleTitle, bundle.ArticleExcerpt, sourcesText.String())
	return p.chat(ctx, systemPrompt, userContent, map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name":   "factcheck_result",
			"strict": true,
			"schema": resultSchema,
		},
	})
}

// publisherSchema is the strict JSON schema for a grounded publisher summary.
var publisherSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"description": map[string]any{
			"type":        "string",
			"description": "1-3 sentences investigating who owns and funds this publisher, including political or governmental ties of its owners, executives, or funders, and notable controversies or independent bias ratings, grounded ONLY in the evidence text.",
		},
		"leaning": map[string]any{
			"type": "string",
			"enum": []any{"left", "center", "right", "unknown", "conflicting"},
		},
	},
	"required":             []string{"description", "leaning"},
	"additionalProperties": false,
}

// publisherSystemPrompt instructs the model to investigate the publisher
// strictly from the provided evidence — surfacing ownership, funding,
// political ties, and controversies rather than stopping at a generic
// description — and to admit uncertainty rather than invent (PLAN.md §5.4:
// never invent a publisher reputation without supporting evidence).
const publisherSystemPrompt = `You investigate a news publisher based ONLY on the evidence text provided about it. The evidence may contain several sources, each introduced by a "=== SOURCE: <url> ===" header; excerpts may be marked with "[...]". Produce ONLY a single JSON object, no markdown, no commentary.

Fields:
- description: 1-3 sentences describing what this publisher is and who is behind it. You MUST include, whenever the evidence mentions them: the owner or parent company; political, governmental, or party ties of the owners, executives, or funders (name the people, parties, or governments involved); the funding model; and notable controversies, criticisms, or independent bias ratings. Do NOT stop at a generic description — significant ownership or political details count even when they appear deep in the evidence or in only one of the sources. Use ONLY facts present in the evidence text. If the evidence does not describe the publisher, write "Unknown publisher".
- leaning: the publisher's political leaning as "left", "center", or "right". Base it on explicit bias ratings AND on documented political or governmental ties of owners, executives, or funders stated in the evidence (for example, an owner who advises a right-wing government indicates a right association); name that tie in the description. Use "unknown" when the evidence supports no leaning. Use "conflicting" when the evidence points in different directions — for example when an explicit bias rating contradicts documented ownership or funding ties — and present both sides in the description rather than picking one silently.

Never invent facts, ownership, or reputation not present in the evidence text. When unsure, prefer "unknown".`

// SummarizePublisher returns raw JSON for a grounded publisher description
// + leaning, derived only from the supplied evidence text.
func (p *MistralProvider) SummarizePublisher(ctx context.Context, domain, evidenceText string) ([]byte, error) {
	user := fmt.Sprintf("PUBLISHER DOMAIN: %s\n\n=== EVIDENCE TEXT ABOUT THE PUBLISHER ===\n%s", domain, evidenceText)
	return p.chat(ctx, publisherSystemPrompt, user, map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name":   "publisher_summary",
			"strict": true,
			"schema": publisherSchema,
		},
	})
}

// chat performs one structured chat-completion call and returns the raw
// message content. Shared by Analyze and SummarizePublisher.
func (p *MistralProvider) chat(ctx context.Context, system, user string, responseFormat map[string]any) ([]byte, error) {
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	base := strings.TrimRight(p.BaseURL, "/")

	reqBody := chatRequest{
		Model: p.Model,
		Messages: []chatMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		ResponseFormat: responseFormat,
		Temperature:    0,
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
