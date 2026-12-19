// Package llm defines the Mistral provider interface and strict validation of
// the structured-output contract. Provider implementations are replaceable
// without changing pipeline code.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Result is the exact Mistral JSON contract. The public API may wrap this
// with metadata, but this shape must be preserved.
type Result struct {
	Category            string `json:"category"`
	MisinformationLevel int    `json:"misinformation_level"`
	ManipulationLevel   int    `json:"manipulation_level"`
	// Bias is -2..2, or false when not politically applicable. Use *int plus
	// Applicable to represent false distinctly from 0.
	Bias           any `json:"bias"`
	BiasValue      *int
	BiasApplicable bool
	// Rationale is a short (1-2 sentence) explanation of why the scores were
	// assigned, referencing the evidence. Stored in full — never cut off; the
	// UI collapses long rationales behind an expand toggle instead.
	Rationale string `json:"rationale"`
}

var categoryRegex = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

var (
	ErrMalformedOutput  = errors.New("malformed Mistral output")
	ErrInvalidCategory  = errors.New("invalid category")
	ErrInvalidRange     = errors.New("score out of range")
	ErrInvalidBias      = errors.New("invalid bias value")
	ErrInvalidRationale = errors.New("invalid rationale")
	ErrUnknownField     = errors.New("unknown field in Mistral output")
)

// EvidenceBundle is the immutable input sent to the model.
type EvidenceBundle struct {
	ArticleURL     string
	ArticleTitle   string
	ArticleExcerpt string
	Sources        []EvidenceSource
	BundleHash     string
}

type EvidenceSource struct {
	URL     string
	Excerpt string
	Role    string // supporting, contradicting, context
}

// Provider is the replaceable Mistral adapter interface. Implementations must
// return raw JSON; validation happens in ValidateResult so every provider is
// held to the same contract.
type Provider interface {
	// Analyze calls the model with the evidence bundle and returns raw JSON bytes.
	Analyze(ctx context.Context, bundle EvidenceBundle) ([]byte, error)
	// SummarizePublisher returns raw JSON for a grounded one-sentence publisher
	// description + leaning, derived ONLY from the provided evidence text.
	SummarizePublisher(ctx context.Context, domain, evidenceText string) ([]byte, error)
}

// PublisherSummary is a grounded one-sentence description of a publisher plus
// its political leaning, produced only from supplied evidence text (PLAN.md
// §5.4: the model must never invent a reputation without supporting evidence).
type PublisherSummary struct {
	Description string `json:"description"`
	Leaning     string `json:"leaning"`
}

// publisherLeaningValues are the allowed political-leaning labels.
var publisherLeaningValues = map[string]bool{
	"left": true, "center": true, "right": true, "unknown": true, "conflicting": true,
}

var ErrInvalidPublisherSummary = errors.New("invalid publisher summary")

// ValidatePublisherSummary strictly decodes and validates raw model output for
// a publisher summary. Unknown fields are rejected; the leaning must be a
// known label and the description must be non-empty.
func ValidatePublisherSummary(raw []byte) (*PublisherSummary, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var wire struct {
		Description *string `json:"description"`
		Leaning     *string `json:"leaning"`
	}
	if err := dec.Decode(&wire); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidPublisherSummary, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("%w: trailing data", ErrInvalidPublisherSummary)
	}
	if wire.Description == nil || strings.TrimSpace(*wire.Description) == "" {
		return nil, fmt.Errorf("%w: description is required", ErrInvalidPublisherSummary)
	}
	leaning := ""
	if wire.Leaning != nil {
		leaning = strings.ToLower(strings.TrimSpace(*wire.Leaning))
	}
	if !publisherLeaningValues[leaning] {
		return nil, fmt.Errorf("%w: leaning %q", ErrInvalidPublisherSummary, leaning)
	}
	return &PublisherSummary{
		Description: strings.TrimSpace(*wire.Description),
		Leaning:     leaning,
	}, nil
}

// ValidateResult strictly decodes and validates raw Mistral output. Unknown
// fields are rejected; all ranges and enums are checked before persistence.
func ValidateResult(raw []byte) (*Result, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var wire struct {
		Category            string  `json:"category"`
		MisinformationLevel *int    `json:"misinformation_level"`
		ManipulationLevel   *int    `json:"manipulation_level"`
		Bias                any     `json:"bias"`
		Rationale           *string `json:"rationale"`
	}
	if err := dec.Decode(&wire); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedOutput, err)
	}
	// Ensure exactly one JSON object and nothing else.
	if dec.More() {
		return nil, fmt.Errorf("%w: trailing data", ErrMalformedOutput)
	}

	r := &Result{Category: wire.Category, Bias: wire.Bias}

	if wire.Category == "" || !categoryRegex.MatchString(wire.Category) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidCategory, wire.Category)
	}
	if wire.MisinformationLevel == nil || *wire.MisinformationLevel < 0 || *wire.MisinformationLevel > 100 {
		return nil, fmt.Errorf("%w: misinformation_level", ErrInvalidRange)
	}
	if wire.ManipulationLevel == nil || *wire.ManipulationLevel < 0 || *wire.ManipulationLevel > 100 {
		return nil, fmt.Errorf("%w: manipulation_level", ErrInvalidRange)
	}
	r.MisinformationLevel = *wire.MisinformationLevel
	r.ManipulationLevel = *wire.ManipulationLevel

	// bias: -2,-1,0,1,2 or false (not politically applicable)
	switch b := wire.Bias.(type) {
	case bool:
		if b != false {
			return nil, fmt.Errorf("%w: true is not a valid bias", ErrInvalidBias)
		}
		r.BiasApplicable = false
		r.BiasValue = nil
	case float64:
		v := int(b)
		if b != float64(v) || v < -2 || v > 2 {
			return nil, fmt.Errorf("%w: %v", ErrInvalidBias, b)
		}
		r.BiasApplicable = true
		r.BiasValue = &v
	case nil:
		return nil, fmt.Errorf("%w: bias is required", ErrInvalidBias)
	default:
		return nil, fmt.Errorf("%w: unexpected type", ErrInvalidBias)
	}

	// rationale: required non-empty explanation of the scores. Stored in full
	// (no truncation) so the complete reasoning is always available.
	if wire.Rationale == nil || strings.TrimSpace(*wire.Rationale) == "" {
		return nil, fmt.Errorf("%w: rationale is required", ErrInvalidRationale)
	}
	r.Rationale = strings.TrimSpace(*wire.Rationale)
	return r, nil
}
