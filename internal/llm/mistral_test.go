package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMistralProviderAnalyze(t *testing.T) {
	var gotAuth, gotContentType string
	var gotBody chatRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method %s", r.Method)
		}
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"category\":\"science\",\"misinformation_level\":5,\"manipulation_level\":10,\"bias\":false,\"rationale\":\"Evidence supports the claims.\"}"}}]}`))
	}))
	defer server.Close()

	p, err := NewMistralProvider("test-key-123", "mistral-large-latest")
	if err != nil {
		t.Fatal(err)
	}
	p.BaseURL = server.URL
	p.Client = server.Client()

	raw, err := p.Analyze(context.Background(), EvidenceBundle{
		ArticleURL:     "https://example.com/a",
		ArticleExcerpt: "article text",
		Sources:        []EvidenceSource{{URL: "https://evidence.example.org/x", Excerpt: "ev", Role: "supporting"}},
		BundleHash:     "abc",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Auth header present with the key; key must not leak elsewhere.
	if gotAuth != "Bearer test-key-123" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q", gotContentType)
	}
	// Strict structured output requested.
	rf, ok := gotBody.ResponseFormat["type"].(string)
	if !ok || rf != "json_schema" {
		t.Errorf("response_format.type = %v, want json_schema", gotBody.ResponseFormat["type"])
	}
	js, ok := gotBody.ResponseFormat["json_schema"].(map[string]any)
	if !ok {
		t.Fatalf("json_schema missing: %v", gotBody.ResponseFormat)
	}
	if js["strict"] != true {
		t.Error("json_schema.strict must be true")
	}
	if gotBody.Model != "mistral-large-latest" {
		t.Errorf("model = %q", gotBody.Model)
	}
	if len(gotBody.Messages) != 2 || gotBody.Messages[0].Role != "system" || gotBody.Messages[1].Role != "user" {
		t.Errorf("unexpected messages: %+v", gotBody.Messages)
	}
	// Evidence bundle reaches the user message.
	if !strings.Contains(gotBody.Messages[1].Content, "https://evidence.example.org/x") {
		t.Error("user message must include evidence sources")
	}

	// The returned content validates against the contract.
	res, err := ValidateResult(raw)
	if err != nil {
		t.Fatalf("returned content must validate: %v", err)
	}
	if res.Category != "science" || res.BiasApplicable {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestMistralProviderArrayContent(t *testing.T) {
	// Mistral returns content as an array of chunks for structured output.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"text","text":"{\"category\":\"health\",\"misinformation_level\":3,\"manipulation_level\":7,\"bias\":0,\"rationale\":\"Mostly accurate with a centrist tone.\"}"}]}}]}`))
	}))
	defer server.Close()
	p, _ := NewMistralProvider("key", "model")
	p.BaseURL = server.URL
	p.Client = server.Client()

	raw, err := p.Analyze(context.Background(), EvidenceBundle{ArticleURL: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := ValidateResult(raw)
	if err != nil {
		t.Fatalf("array-form content must validate: %v", err)
	}
	if res.Category != "health" || !res.BiasApplicable || res.BiasValue == nil || *res.BiasValue != 0 {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestMistralProviderErrors(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "rate limited is transient", status: 429, body: `{}`, wantErr: "transient HTTP 429"},
		{name: "server error is transient", status: 500, body: `{}`, wantErr: "transient HTTP 500"},
		{name: "bad request not transient", status: 400, body: `{"error":{"message":"bad"}}`, wantErr: "HTTP 400"},
		{name: "unauthorized", status: 401, body: `{}`, wantErr: "HTTP 401"},
		{name: "empty choices", status: 200, body: `{"choices":[]}`, wantErr: "empty choices"},
		{name: "malformed response", status: 200, body: `not json`, wantErr: "decode response"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			p, _ := NewMistralProvider("key", "model")
			p.BaseURL = server.URL
			p.Client = server.Client()
			_, err := p.Analyze(context.Background(), EvidenceBundle{ArticleURL: "https://example.com"})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
			// The API key must never appear in error messages.
			if strings.Contains(err.Error(), "key") && tc.name != "unauthorized" {
				t.Errorf("error leaked key material: %v", err)
			}
		})
	}
}

func TestNewMistralProviderRequiresKey(t *testing.T) {
	if _, err := NewMistralProvider("", "model"); err == nil {
		t.Fatal("empty API key must be rejected")
	}
}
