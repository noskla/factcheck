package llm

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestValidateResult(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr error
		check   func(t *testing.T, r *Result)
	}{
		{
			name: "valid with numeric bias",
			raw:  `{"category":"politics","misinformation_level":10,"manipulation_level":20,"bias":-1,"rationale":"Claims are mostly supported by the evidence."}`,
			check: func(t *testing.T, r *Result) {
				if r.Category != "politics" || r.MisinformationLevel != 10 || r.ManipulationLevel != 20 {
					t.Fatalf("unexpected result: %+v", r)
				}
				if !r.BiasApplicable || r.BiasValue == nil || *r.BiasValue != -1 {
					t.Fatalf("bias: applicable=%v value=%v", r.BiasApplicable, r.BiasValue)
				}
			},
		},
		{
			name: "valid with bias false (not applicable) distinct from 0",
			raw:  `{"category":"health","misinformation_level":0,"manipulation_level":0,"bias":false,"rationale":"Neutral reporting with no political tone."}`,
			check: func(t *testing.T, r *Result) {
				if r.BiasApplicable {
					t.Fatal("bias false must mean not applicable")
				}
				if r.BiasValue != nil {
					t.Fatal("bias false must have nil value, distinct from bias 0")
				}
			},
		},
		{
			name: "valid with bias 0 (center, applicable)",
			raw:  `{"category":"economy","misinformation_level":50,"manipulation_level":50,"bias":0,"rationale":"Mixed evidence with a centrist tone."}`,
			check: func(t *testing.T, r *Result) {
				if !r.BiasApplicable || r.BiasValue == nil || *r.BiasValue != 0 {
					t.Fatal("bias 0 must be applicable center, distinct from false")
				}
			},
		},
		{name: "malformed JSON", raw: `not json`, wantErr: ErrMalformedOutput},
		{name: "markdown wrapped", raw: "```json\n{}\n```", wantErr: ErrMalformedOutput},
		{name: "unknown field rejected", raw: `{"category":"politics","misinformation_level":1,"manipulation_level":1,"bias":0,"extra":true}`, wantErr: ErrMalformedOutput},
		{name: "empty category", raw: `{"category":"","misinformation_level":1,"manipulation_level":1,"bias":0}`, wantErr: ErrInvalidCategory},
		{name: "uppercase category", raw: `{"category":"Politics","misinformation_level":1,"manipulation_level":1,"bias":0}`, wantErr: ErrInvalidCategory},
		{name: "category with dashes", raw: `{"category":"not-valid","misinformation_level":1,"manipulation_level":1,"bias":0}`, wantErr: ErrInvalidCategory},
		{name: "misinformation above 100", raw: `{"category":"politics","misinformation_level":101,"manipulation_level":1,"bias":0}`, wantErr: ErrInvalidRange},
		{name: "misinformation negative", raw: `{"category":"politics","misinformation_level":-1,"manipulation_level":1,"bias":0}`, wantErr: ErrInvalidRange},
		{name: "manipulation above 100", raw: `{"category":"politics","misinformation_level":1,"manipulation_level":200,"bias":0}`, wantErr: ErrInvalidRange},
		{name: "missing misinformation", raw: `{"category":"politics","manipulation_level":1,"bias":0}`, wantErr: ErrInvalidRange},
		{name: "bias out of range", raw: `{"category":"politics","misinformation_level":1,"manipulation_level":1,"bias":3}`, wantErr: ErrInvalidBias},
		{name: "bias true invalid", raw: `{"category":"politics","misinformation_level":1,"manipulation_level":1,"bias":true}`, wantErr: ErrInvalidBias},
		{name: "bias string invalid", raw: `{"category":"politics","misinformation_level":1,"manipulation_level":1,"bias":"left"}`, wantErr: ErrInvalidBias},
		{name: "bias missing", raw: `{"category":"politics","misinformation_level":1,"manipulation_level":1}`, wantErr: ErrInvalidBias},
		{name: "rationale missing", raw: `{"category":"politics","misinformation_level":1,"manipulation_level":1,"bias":0}`, wantErr: ErrInvalidRationale},
		{name: "rationale empty", raw: `{"category":"politics","misinformation_level":1,"manipulation_level":1,"bias":0,"rationale":"  "}`, wantErr: ErrInvalidRationale},
		{name: "rationale wrong type", raw: `{"category":"politics","misinformation_level":1,"manipulation_level":1,"bias":0,"rationale":42}`, wantErr: ErrMalformedOutput},
		{name: "snake_case category ok", raw: `{"category":"social_science","misinformation_level":1,"manipulation_level":1,"bias":2,"rationale":"Evidence supports the claims."}`, check: func(t *testing.T, r *Result) {
			if r.Category != "social_science" {
				t.Fatalf("category = %q", r.Category)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := ValidateResult([]byte(tt.raw))
			if tt.wantErr != nil {
				if err == nil {
					t.Fatalf("expected error %v, got result %+v", tt.wantErr, r)
				}
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("expected error %v, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.check != nil {
				tt.check(t, r)
			}
		})
	}
}

func TestValidateResultKeepsFullRationale(t *testing.T) {
	// A long rationale must be stored in full — never cut off with an
	// ellipsis. The UI collapses long text behind a toggle instead.
	long := strings.TrimSpace(strings.Repeat("The evidence is mixed and the framing is loaded. ", 20)) // >600 runes
	raw := `{"category":"politics","misinformation_level":10,"manipulation_level":40,"bias":0,"rationale":` +
		strconv.Quote(long) + `}`
	r, err := ValidateResult([]byte(raw))
	if err != nil {
		t.Fatalf("long rationale must validate: %v", err)
	}
	if r.Rationale != long {
		t.Fatalf("rationale was truncated: got %d runes, want %d", len([]rune(r.Rationale)), len([]rune(long)))
	}
	if strings.HasSuffix(r.Rationale, "…") || strings.HasSuffix(r.Rationale, "...") {
		t.Fatal("rationale must never end with an ellipsis cutoff")
	}
}

func TestFakeProviderModes(t *testing.T) {
	ctx := t.Context()
	bundle := EvidenceBundle{ArticleURL: "https://example.com/a", BundleHash: "abc"}

	ok := &FakeProvider{Mode: "ok"}
	raw, err := ok.Analyze(ctx, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateResult(raw); err != nil {
		t.Fatalf("fake ok mode must produce valid output: %v", err)
	}

	malformed := &FakeProvider{Mode: "malformed"}
	raw, _ = malformed.Analyze(ctx, bundle)
	if _, err := ValidateResult(raw); !errors.Is(err, ErrMalformedOutput) {
		t.Fatalf("malformed mode must fail validation, got %v", err)
	}

	bad := &FakeProvider{Mode: "badschema"}
	raw, _ = bad.Analyze(ctx, bundle)
	if _, err := ValidateResult(raw); err == nil {
		t.Fatal("badschema mode must fail validation")
	}

	flaky := &FakeProvider{Mode: "flaky", FlakyFails: 2}
	if _, err := flaky.Analyze(ctx, bundle); err == nil {
		t.Fatal("flaky call 1 must fail")
	}
	if _, err := flaky.Analyze(ctx, bundle); err == nil {
		t.Fatal("flaky call 2 must fail")
	}
	raw, err = flaky.Analyze(ctx, bundle)
	if err != nil {
		t.Fatalf("flaky call 3 must succeed: %v", err)
	}
	if _, err := ValidateResult(raw); err != nil {
		t.Fatalf("flaky recovery must produce valid output: %v", err)
	}
}
