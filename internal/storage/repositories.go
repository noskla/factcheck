package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

var ErrNotFound = errors.New("not found")

// --- Domains ---

// domainColumns is the single canonical column list for domain rows, in the
// exact order scanDomain scans them. All domain SELECT/RETURNING clauses use
// it so the queries and the scanner cannot drift apart.
const domainColumns = `id, canonical_host, registrable_domain, reputation_verdict,
	reputation_score, reputation_checked_at, consent_state, blacklist_reason,
	blacklisted_at, policy_version, publisher_leaning, publisher_description,
	publisher_evidence_url, publisher_provider, publisher_confidence,
	publisher_checked_at, created_at, updated_at`

// GetOrCreateDomain returns the permanent domain row for host, creating it
// with consent_state 'unknown' on first sight.
func GetOrCreateDomain(ctx context.Context, db *sql.DB, host, registrable string) (*Domain, error) {
	id := uuid.NewString()
	row := db.QueryRowContext(ctx, `
		INSERT INTO domains (id, canonical_host, registrable_domain)
		VALUES ($1, $2, $3)
		ON CONFLICT (canonical_host) DO UPDATE SET updated_at = domains.updated_at
		RETURNING `+domainColumns, id, host, registrable)
	d, err := scanDomain(row)
	if err != nil {
		return nil, fmt.Errorf("get or create domain: %w", err)
	}
	return d, nil
}

// GetDomainByHost returns the domain row or ErrNotFound.
func GetDomainByHost(ctx context.Context, db *sql.DB, host string) (*Domain, error) {
	row := db.QueryRowContext(ctx, `
		SELECT `+domainColumns+`
		FROM domains WHERE canonical_host = $1`, host)
	d, err := scanDomain(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}

// GetDomainByRegistrable returns the first domain row for a registrable domain,
// used to enforce registrable-domain-level blacklists across subdomains.
func GetDomainByRegistrable(ctx context.Context, db *sql.DB, registrable string) (*Domain, error) {
	row := db.QueryRowContext(ctx, `
		SELECT `+domainColumns+`
		FROM domains WHERE registrable_domain = $1 AND consent_state = 'denied'
		LIMIT 1`, registrable)
	d, err := scanDomain(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}

// PublisherIconAllowed reports whether a publisher host may have its site
// icon fetched and served: the host or its registrable domain must already
// be known from previous analyses, and neither it nor any sibling under the
// same registrable domain may be consent-denied (registrable-level
// blacklist, so alternating subdomains cannot bypass it). This keeps the
// icon endpoint from being abused as an open fetching proxy.
func PublisherIconAllowed(ctx context.Context, db *sql.DB, host, registrable string) (bool, error) {
	row := db.QueryRowContext(ctx, `
		SELECT
			EXISTS(SELECT 1 FROM domains WHERE canonical_host = $1 OR registrable_domain IN ($1, $2)),
			EXISTS(SELECT 1 FROM domains WHERE (canonical_host = $1 OR registrable_domain IN ($1, $2)) AND consent_state = 'denied')`,
		host, registrable)
	var found, denied bool
	if err := row.Scan(&found, &denied); err != nil {
		return false, fmt.Errorf("publisher icon allowlist: %w", err)
	}
	return found && !denied, nil
}

func scanDomain(row *sql.Row) (*Domain, error) {
	var d Domain
	err := row.Scan(&d.ID, &d.CanonicalHost, &d.RegistrableDomain, &d.ReputationVerdict,
		&d.ReputationScore, &d.ReputationCheckedAt, &d.ConsentState, &d.BlacklistReason,
		&d.BlacklistedAt, &d.PolicyVersion, &d.PublisherLeaning, &d.PublisherDescription,
		&d.PublisherEvidenceURL, &d.PublisherProvider, &d.PublisherConfidence,
		&d.PublisherCheckedAt, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// UpdateDomainReputation stores the latest urlscan.io verdict.
func UpdateDomainReputation(ctx context.Context, db *sql.DB, domainID, verdict string, score *int, checkedAt time.Time) error {
	_, err := db.ExecContext(ctx, `
		UPDATE domains SET reputation_verdict = $2, reputation_score = $3,
			reputation_checked_at = $4, updated_at = now()
		WHERE id = $1`, domainID, verdict, score, checkedAt)
	return err
}

// SetDomainConsent sets the consent state; 'denied' also records the blacklist.
func SetDomainConsent(ctx context.Context, db *sql.DB, domainID, state, reason string, policyVersion int) error {
	if state == "denied" {
		_, err := db.ExecContext(ctx, `
			UPDATE domains SET consent_state = $2, blacklist_reason = $3,
				blacklisted_at = now(), policy_version = $4, updated_at = now()
			WHERE id = $1`, domainID, state, reason, policyVersion)
		return err
	}
	_, err := db.ExecContext(ctx, `
		UPDATE domains SET consent_state = $2, policy_version = $3, updated_at = now()
		WHERE id = $1`, domainID, state, policyVersion)
	return err
}

// RecordPolicyObservation appends a robots/TDM/refusal observation.
func RecordPolicyObservation(ctx context.Context, db *sql.DB, domainID, directiveType, host, pathScope, source, snapshotHash, detail string) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO domain_policy_history
			(domain_id, directive_type, host, path_scope, source, snapshot_hash, detail)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		domainID, directiveType, host, pathScope, source, snapshotHash, detail)
	return err
}

// PublisherReputation is the full grounded publisher-reputation research
// stored per domain (PLAN.md §5.4): a short description covering ownership,
// funding, and political ties, the political leaning label, the evidence
// source, provider, and confidence.
type PublisherReputation struct {
	Description string
	Leaning     string
	EvidenceURL string
	Provider    string
	Confidence  string
	CheckedAt   time.Time
}

// SetPublisherReputation stores the full grounded publisher-reputation
// research for a domain, kept separate from article-level scores. CheckedAt
// records when the research ran so it is not repeated on every analysis.
func SetPublisherReputation(ctx context.Context, db *sql.DB, domainID string, rep PublisherReputation) error {
	_, err := db.ExecContext(ctx, `
		UPDATE domains SET publisher_description = $2, publisher_leaning = $3,
			publisher_evidence_url = $4, publisher_provider = $5,
			publisher_confidence = $6, publisher_checked_at = $7, updated_at = now()
		WHERE id = $1`,
		domainID, rep.Description, rep.Leaning, rep.EvidenceURL, rep.Provider,
		rep.Confidence, rep.CheckedAt)
	return err
}

// PublisherResearchDue reports whether a domain's publisher reputation should
// be (re)researched: never researched before, or the stored research is older
// than maxAge. An empty description means the last research found no evidence.
func PublisherResearchDue(d *Domain, now time.Time, maxAge time.Duration) bool {
	if d.PublisherCheckedAt == nil {
		return true
	}
	return now.Sub(*d.PublisherCheckedAt) > maxAge
}

// --- Articles ---

// GetOrCreateArticle creates the permanent full-URL article record. Callers
// must only call this after reputation and consent checks are positive.
func GetOrCreateArticle(ctx context.Context, db *sql.DB, domainID, canonicalURL, hash string) (string, error) {
	id := uuid.NewString()
	var out string
	err := db.QueryRowContext(ctx, `
		INSERT INTO articles (id, domain_id, canonical_url, canonical_url_hash)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (canonical_url_hash) DO UPDATE SET last_contacted_at = now()
		RETURNING id`, id, domainID, canonicalURL, hash).Scan(&out)
	if err != nil {
		return "", fmt.Errorf("get or create article: %w", err)
	}
	return out, nil
}

// --- Analyses ---

// CreateAnalysis enqueues a new analysis. The partial unique index on
// (canonical_url_hash) WHERE status IN ('queued','running') enforces one
// active job per URL at the database level. available_at comes from the
// caller's injectable clock, never the database clock, so queue eligibility
// is deterministic in tests.
func CreateAnalysis(ctx context.Context, db *sql.DB, a *Analysis) error {
	a.ID = uuid.NewString()
	a.Status = "queued"
	if a.AvailableAt.IsZero() {
		a.AvailableAt = time.Now().UTC()
	}
	_, err := db.ExecContext(ctx, `
		INSERT INTO analyses (id, domain_id, article_id, canonical_url_hash, canonical_url, status, available_at, analyzer_version, rescan_of)
		VALUES ($1, $2, $3, $4, $5, 'queued', $6, $7, $8)`,
		a.ID, a.DomainID, a.ArticleID, a.CanonicalURLHash, a.CanonicalURL, a.AvailableAt, a.AnalyzerVersion, a.RescanOf)
	if err != nil {
		return fmt.Errorf("create analysis: %w", err)
	}
	return nil
}

const analysisColumns = `id, domain_id, article_id, canonical_url_hash, canonical_url, status,
	attempts, available_at, locked_at, lock_expires_at, error_code, scanned_at, attempted_at,
	started_at, completed_at, category, misinformation_level, manipulation_level, bias_value,
	bias_applicable, rejection_reason, rejection_message, rejection_detail, rationale, content_hash, evidence_bundle_hash,
	analyzer_version, rescan_of, title, created_at`

func scanAnalysis(row *sql.Row) (*Analysis, error) {
	var a Analysis
	err := row.Scan(&a.ID, &a.DomainID, &a.ArticleID, &a.CanonicalURLHash, &a.CanonicalURL,
		&a.Status, &a.Attempts, &a.AvailableAt, &a.LockedAt, &a.LockExpiresAt, &a.ErrorCode,
		&a.ScannedAt, &a.AttemptedAt, &a.StartedAt, &a.CompletedAt, &a.Category,
		&a.MisinformationLevel, &a.ManipulationLevel, &a.BiasValue, &a.BiasApplicable,
		&a.RejectionReason, &a.RejectionMessage, &a.RejectionDetail, &a.Rationale, &a.ContentHash, &a.EvidenceBundleHash,
		&a.AnalyzerVersion, &a.RescanOf, &a.Title, &a.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// GetAnalysis returns one analysis by opaque ID.
func GetAnalysis(ctx context.Context, db *sql.DB, id string) (*Analysis, error) {
	row := db.QueryRowContext(ctx, `SELECT `+analysisColumns+` FROM analyses WHERE id = $1`, id)
	a, err := scanAnalysis(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// GetActiveAnalysisByHash returns the queued or running analysis for a
// canonical URL hash, or ErrNotFound.
func GetActiveAnalysisByHash(ctx context.Context, db *sql.DB, hash string) (*Analysis, error) {
	row := db.QueryRowContext(ctx, `SELECT `+analysisColumns+
		` FROM analyses WHERE canonical_url_hash = $1 AND status IN ('queued','running')
		ORDER BY created_at DESC LIMIT 1`, hash)
	a, err := scanAnalysis(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// GetLatestSuccessfulByHash returns the most recent succeeded analysis.
func GetLatestSuccessfulByHash(ctx context.Context, db *sql.DB, hash string) (*Analysis, error) {
	row := db.QueryRowContext(ctx, `SELECT `+analysisColumns+
		` FROM analyses WHERE canonical_url_hash = $1 AND status = 'succeeded'
		ORDER BY scanned_at DESC LIMIT 1`, hash)
	a, err := scanAnalysis(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// ClaimNextQueued atomically claims the next available queued job using
// FOR UPDATE SKIP LOCKED, marks it running, and returns it. This is the
// single-worker entry point; the same pattern supports additional workers later.
func ClaimNextQueued(ctx context.Context, db *sql.DB, leaseDuration time.Duration, now time.Time) (*Analysis, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	row := tx.QueryRowContext(ctx, `SELECT `+analysisColumns+`
		FROM analyses
		WHERE status = 'queued' AND available_at <= $1
		ORDER BY created_at ASC
		FOR UPDATE SKIP LOCKED
		LIMIT 1`, now)
	a, err := scanAnalysis(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE analyses SET status = 'running', attempts = attempts + 1,
			locked_at = $2, lock_expires_at = $3, started_at = $2
		WHERE id = $1`, a.ID, now, now.Add(leaseDuration))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	a.Status = "running"
	return a, nil
}

// RecoverStaleRunning requeues running jobs whose lease expired (worker restart).
func RecoverStaleRunning(ctx context.Context, db *sql.DB, now time.Time) (int64, error) {
	res, err := db.ExecContext(ctx, `
		UPDATE analyses SET status = 'queued', locked_at = NULL, lock_expires_at = NULL,
			available_at = $2
		WHERE status = 'running' AND lock_expires_at IS NOT NULL AND lock_expires_at <= $1`,
		now, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SetAnalysisSucceeded persists a successful result atomically with its
// minute-precision scan timestamp and the short AI rationale.
func SetAnalysisSucceeded(ctx context.Context, db *sql.DB, id string, scannedAt time.Time,
	category string, misinfo, manipulation int, biasValue *int, biasApplicable bool,
	rationale, contentHash, evidenceHash, title string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE analyses SET status = 'succeeded', scanned_at = $2, completed_at = now(),
			category = $3, misinformation_level = $4, manipulation_level = $5,
			bias_value = $6, bias_applicable = $7, rationale = $8, content_hash = $9, evidence_bundle_hash = $10,
			title = $11,
			locked_at = NULL, lock_expires_at = NULL
		WHERE id = $1`, id, scannedAt, category, misinfo, manipulation,
		biasValue, biasApplicable, rationale, contentHash, evidenceHash, title)
	return err
}

// SetAnalysisRejected persists a terminal URL-specific rejection.
func SetAnalysisRejected(ctx context.Context, db *sql.DB, id string, attemptedAt time.Time, reason, message, detail string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE analyses SET status = 'rejected', attempted_at = $2, completed_at = now(),
			rejection_reason = $3, rejection_message = $4, rejection_detail = $5,
			locked_at = NULL, lock_expires_at = NULL
		WHERE id = $1`, id, attemptedAt, reason, message, detail)
	return err
}

// SetAnalysisFailed records an infrastructure failure (no negative cache).
func SetAnalysisFailed(ctx context.Context, db *sql.DB, id, errorCode string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE analyses SET status = 'failed', error_code = $2, completed_at = now(),
			locked_at = NULL, lock_expires_at = NULL
		WHERE id = $1`, id, errorCode)
	return err
}

// SetAnalysisBlocked records a security/consent block.
func SetAnalysisBlocked(ctx context.Context, db *sql.DB, id, errorCode string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE analyses SET status = 'blocked', error_code = $2, completed_at = now(),
			locked_at = NULL, lock_expires_at = NULL
		WHERE id = $1`, id, errorCode)
	return err
}

// --- URL rejections (negative cache) ---

// CreateRejection persists a terminal rejection as the active negative-cache entry.
func CreateRejection(ctx context.Context, db *sql.DB, r *URLRejection) error {
	r.ID = uuid.NewString()
	_, err := db.ExecContext(ctx, `
		INSERT INTO url_rejections (id, domain_id, analysis_id, canonical_url_hash, canonical_url,
			reason_code, safe_message, detail, diagnostic_category, content_hash, attempted_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		r.ID, r.DomainID, r.AnalysisID, r.CanonicalURLHash, r.CanonicalURL,
		r.ReasonCode, r.SafeMessage, r.Detail, r.DiagnosticCategory, r.ContentHash, r.AttemptedAt)
	if err != nil {
		return fmt.Errorf("create rejection: %w", err)
	}
	return nil
}

// GetActiveRejectionByHash returns the non-superseded rejection for a hash.
func GetActiveRejectionByHash(ctx context.Context, db *sql.DB, hash string) (*URLRejection, error) {
	row := db.QueryRowContext(ctx, `
		SELECT id, domain_id, analysis_id, canonical_url_hash, canonical_url, reason_code,
			safe_message, detail, diagnostic_category, content_hash, attempted_at, created_at, superseded_at
		FROM url_rejections WHERE canonical_url_hash = $1 AND superseded_at IS NULL`, hash)
	var r URLRejection
	err := row.Scan(&r.ID, &r.DomainID, &r.AnalysisID, &r.CanonicalURLHash, &r.CanonicalURL,
		&r.ReasonCode, &r.SafeMessage, &r.Detail, &r.DiagnosticCategory, &r.ContentHash,
		&r.AttemptedAt, &r.CreatedAt, &r.SupersededAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// SupersedeRejection marks the active rejection as superseded (preserved as history).
func SupersedeRejection(ctx context.Context, db *sql.DB, id string, at time.Time) error {
	_, err := db.ExecContext(ctx,
		`UPDATE url_rejections SET superseded_at = $2 WHERE id = $1 AND superseded_at IS NULL`, id, at)
	return err
}

// --- Sources ---

// AddSource stores one evidence source row.
func AddSource(ctx context.Context, db *sql.DB, s *AnalysisSource) error {
	s.ID = uuid.NewString()
	// Idempotent on re-run: a re-run of the same analysis (crash/lease
	// recovery) may re-insert the same canonical URL; the unique index on
	// (analysis_id, canonical_url_hash) makes the second insert a no-op.
	_, err := db.ExecContext(ctx, `
		INSERT INTO analysis_sources (id, analysis_id, source_domain_id, article_id, canonical_url,
			canonical_url_hash, position, fetch_status, content_hash, retrieved_at, used_in_decision, evidence_role, excerpt)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (analysis_id, canonical_url_hash) DO NOTHING`,
		s.ID, s.AnalysisID, s.SourceDomainID, s.ArticleID, s.CanonicalURL, s.CanonicalURLHash,
		s.Position, s.FetchStatus, s.ContentHash, s.RetrievedAt, s.UsedInDecision, s.EvidenceRole, s.Excerpt)
	return err
}

// DeleteSourcesForAnalysis removes all evidence sources for an analysis so a
// re-run (crash/lease recovery) starts from a clean slate instead of
// duplicating rows. Rescans create a new analysis row, so this only ever
// affects same-ID re-runs.
func DeleteSourcesForAnalysis(ctx context.Context, db *sql.DB, analysisID string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM analysis_sources WHERE analysis_id = $1`, analysisID)
	return err
}

// GetSourcesByAnalysis returns sources in selection order.
func GetSourcesByAnalysis(ctx context.Context, db *sql.DB, analysisID string) ([]AnalysisSource, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, analysis_id, source_domain_id, article_id, canonical_url, canonical_url_hash,
			position, fetch_status, content_hash, retrieved_at, used_in_decision, evidence_role, excerpt
		FROM analysis_sources WHERE analysis_id = $1 ORDER BY position ASC`, analysisID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AnalysisSource
	for rows.Next() {
		var s AnalysisSource
		if err := rows.Scan(&s.ID, &s.AnalysisID, &s.SourceDomainID, &s.ArticleID, &s.CanonicalURL,
			&s.CanonicalURLHash, &s.Position, &s.FetchStatus, &s.ContentHash, &s.RetrievedAt,
			&s.UsedInDecision, &s.EvidenceRole, &s.Excerpt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// --- Events ---

// AppendEvent appends a sequenced progress event. Sequence numbers are
// monotonically increasing per analysis for reconnect recovery.
func AppendEvent(ctx context.Context, db *sql.DB, analysisID, eventType string, payload []byte) (int, error) {
	var seq int
	err := db.QueryRowContext(ctx, `
		INSERT INTO analysis_events (analysis_id, sequence, event_type, payload)
		VALUES ($1, COALESCE((SELECT MAX(sequence) FROM analysis_events WHERE analysis_id = $1), 0) + 1, $2, $3)
		RETURNING sequence`, analysisID, eventType, payload).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("append event: %w", err)
	}
	return seq, nil
}

// GetEventsAfter returns events with sequence > after for snapshot recovery.
func GetEventsAfter(ctx context.Context, db *sql.DB, analysisID string, after int) ([]AnalysisEvent, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, analysis_id, sequence, event_type, payload, created_at
		FROM analysis_events WHERE analysis_id = $1 AND sequence > $2
		ORDER BY sequence ASC LIMIT 500`, analysisID, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AnalysisEvent
	for rows.Next() {
		var e AnalysisEvent
		if err := rows.Scan(&e.ID, &e.AnalysisID, &e.Sequence, &e.EventType, &e.Payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
