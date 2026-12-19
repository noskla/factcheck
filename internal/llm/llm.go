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
	// assigned, referencing the evidence.
	Rationale string `json:"rationale"`
}

// maxRationaleRunes bounds the stored/displayed rationale to a short
// explanation (roughly 1-2 sentences).
const maxRationaleRunes = 600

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

	// rationale: required non-empty short explanation of the scores.
	if wire.Rationale == nil || strings.TrimSpace(*wire.Rationale) == "" {
		return nil, fmt.Errorf("%w: rationale is required", ErrInvalidRationale)
	}
	r.Rationale = truncateRunes(strings.TrimSpace(*wire.Rationale), maxRationaleRunes)
	return r, nil
}

// truncateRunes limits s to n runes, adding an ellipsis when truncated.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
