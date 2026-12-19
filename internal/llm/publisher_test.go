package llm

import (
	"context"
	"strings"
	"testing"
)

func TestValidatePublisherSummaryValid(t *testing.T) {
	s, err := ValidatePublisherSummary([]byte(`{"description":"Source associated with the Ukrainian government.","leaning":"center"}`))
	if err != nil {
		t.Fatalf("valid summary rejected: %v", err)
	}
	if s.Description != "Source associated with the Ukrainian government." {
		t.Fatalf("description = %q", s.Description)
	}
	if s.Leaning != "center" {
		t.Fatalf("leaning = %q", s.Leaning)
	}
}

func TestValidatePublisherSummaryNormalizesLeaning(t *testing.T) {
	s, err := ValidatePublisherSummary([]byte(`{"description":"d","leaning":"  RIGHT "}`))
	if err != nil {
		t.Fatalf("valid summary rejected: %v", err)
	}
	if s.Leaning != "right" {
		t.Fatalf("leaning not normalized: %q", s.Leaning)
	}
}

func TestValidatePublisherSummaryRejects(t *testing.T) {
	cases := map[string]string{
		"missing description": `{"leaning":"center"}`,
		"empty description":   `{"description":"  ","leaning":"center"}`,
		"missing leaning":     `{"description":"d"}`,
		"bad leaning":         `{"description":"d","leaning":"sideways"}`,
		"unknown field":       `{"description":"d","leaning":"center","extra":1}`,
		"not json":            `not json`,
		"trailing data":       `{"description":"d","leaning":"center"} {}`,
	}
	for name, raw := range cases {
		if _, err := ValidatePublisherSummary([]byte(raw)); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
}

func TestFakeProviderSummarizePublisher(t *testing.T) {
	f := &FakeProvider{Mode: "ok"}
	raw, err := f.SummarizePublisher(context.Background(), "example.com", "evidence")
	if err != nil {
		t.Fatal(err)
	}
	s, err := ValidatePublisherSummary(raw)
	if err != nil {
		t.Fatalf("fake output failed validation: %v", err)
	}
	if !strings.Contains(s.Description, "example.com") {
		t.Fatalf("description %q does not reference domain", s.Description)
	}
}

func TestFakeProviderSummarizePublisherMalformed(t *testing.T) {
	f := &FakeProvider{Mode: "malformed"}
	raw, err := f.SummarizePublisher(context.Background(), "example.com", "evidence")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidatePublisherSummary(raw); err == nil {
		t.Fatal("expected malformed output to fail validation")
	}
}
