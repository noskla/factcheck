// Package analysis orchestrates the analysis pipeline.
package analysis

import "time"

// MaxSourcesPerAnalysis is the maximum number of unique canonical evidence
// documents (including the submitted article) used for one analysis.
// Declared once here; the API exposes the derived value and tests reference
// this constant rather than redeclaring it.
const MaxSourcesPerAnalysis = 100

// UserRescanCooldown is the waiting period after scanned_at (success) or
// attempted_at (rejection) before a user-initiated rescan is allowed.
// The API, worker, and tests all share this single authoritative value.
const UserRescanCooldown = 14 * 24 * time.Hour

// AnalyzerVersion identifies the analysis pipeline version stored with results.
const AnalyzerVersion = "1"

// RescanAvailableAt derives the rescan eligibility instant from a terminal
// timestamp. The backend computes this with its own UTC clock; clients never
// supply eligibility or timestamps.
func RescanAvailableAt(terminalTime time.Time) time.Time {
	return terminalTime.UTC().Add(UserRescanCooldown)
}

// FormatRFC3339UTC renders a timestamp in RFC 3339 UTC, regardless of the
// location the database driver scanned it into.
func FormatRFC3339UTC(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// TruncateMinute truncates a timestamp to minute precision in UTC, as
// required for scanned_at and attempted_at persistence.
func TruncateMinute(t time.Time) time.Time {
	return t.UTC().Truncate(time.Minute)
}
