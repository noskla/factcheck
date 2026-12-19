package analysis

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	neturl "net/url"
	"strings"
	"time"
	"unicode/utf8"

	"factcheck/internal/articles"
	"factcheck/internal/fetcher"
	"factcheck/internal/llm"
	"factcheck/internal/reputation"
	"factcheck/internal/search"
	"factcheck/internal/sources"
	"factcheck/internal/storage"
)

// Clock is injectable so cooldown and timestamp logic is deterministic in tests.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now().UTC() }

// NewRealClock returns the production UTC clock.
func NewRealClock() Clock { return realClock{} }

// PageFetcher is the fetch boundary interface. The production implementation
// is *fetcher.Fetcher (SSRF-safe); tests inject fakes. Denied content must
// never leave this boundary for AI processing.
type PageFetcher interface {
	FetchGET(ctx context.Context, rawURL string) (*fetcher.Document, error)
}

// Pipeline orchestrates one analysis. All external providers are injected.
type Pipeline struct {
	DB         *sql.DB
	Fetcher    PageFetcher
	Reputation reputation.LookupProvider
	Publisher  reputation.PublisherProvider
	Search     search.Provider
	LLM        llm.Provider
	Clock      Clock
	Logger     *slog.Logger
	// MaxLLMAttempts bounds retries for transient API/formatting failures.
	MaxLLMAttempts int
	// MinReadSources is the minimum number of independent sources that must
	// actually be read before a verdict is produced. Zero uses the production
	// default MinReadSourcesForVerdict; tests may inject a lower value.
	MinReadSources int
	// AllowUnknownReputation is a DEVELOPMENT-ONLY escape hatch for when no
	// reputation provider (urlscan.io) is configured. When true, an unknown
	// verdict proceeds with a prominent warning log instead of failing
	// closed. Production must leave this false (the PLAN.md default).
	AllowUnknownReputation bool
}

// EventSink receives progress events for WebSocket broadcast and persistence.
type EventSink interface {
	Emit(ctx context.Context, analysisID, eventType string, payload any) error
}

// terminalError marks a URL-specific terminal rejection (negative cache).
type terminalError struct {
	Reason  string
	Message string
	// Detail is a short, safe technical explanation of the concrete signal
	// (never raw network errors or denied content).
	Detail string
}

func (e *terminalError) Error() string { return e.Reason + ": " + e.Message }

// infraError marks an infrastructure failure (status failed, no negative cache).
type infraError struct{ err error }

func (e *infraError) Error() string { return e.err.Error() }
func (e *infraError) Unwrap() error { return e.err }

// Run executes the full pipeline for a claimed (running) analysis.
func (p *Pipeline) Run(ctx context.Context, a *storage.Analysis, sink EventSink) error {
	clock := p.Clock
	if clock == nil {
		clock = NewRealClock()
	}
	logger := p.Logger
	if logger == nil {
		logger = slog.Default()
	}
	maxAttempts := p.MaxLLMAttempts
	if maxAttempts == 0 {
		maxAttempts = 3
	}

	emit := func(phase string, payload map[string]any) {
		if sink == nil {
			return
		}
		payload["phase"] = phase
		payload["analysis_id"] = a.ID
		if err := sink.Emit(ctx, a.ID, "progress", payload); err != nil {
			logger.Warn("emit event", "error", err)
		}
	}

	fail := func(err error) error {
		var te *terminalError
		var ie *infraError
		switch {
		case errors.As(err, &te):
			attemptedAt := TruncateMinute(clock.Now())
			if uerr := p.persistRejection(ctx, a, attemptedAt, te.Reason, te.Message, te.Detail); uerr != nil {
				return &infraError{uerr}
			}
			emit("rejected", map[string]any{
				"reason":              te.Reason,
				"message":             te.Message,
				"attempted_at":        FormatRFC3339UTC(attemptedAt),
				"rescan_available_at": FormatRFC3339UTC(RescanAvailableAt(attemptedAt)),
			})
			return nil // terminal rejection is a successful pipeline outcome
		case errors.As(err, &ie):
			if uerr := storage.SetAnalysisFailed(ctx, p.DB, a.ID, "infrastructure"); uerr != nil {
				return uerr
			}
			emit("failed", map[string]any{"error": "infrastructure"})
			return ie
		default:
			if uerr := storage.SetAnalysisFailed(ctx, p.DB, a.ID, "internal"); uerr != nil {
				return uerr
			}
			emit("failed", map[string]any{"error": "internal"})
			return err
		}
	}

	emit("validating", map[string]any{})

	// Resolve the canonical URL for this attempt.
	rawURL := ""
	if a.CanonicalURL != nil {
		rawURL = *a.CanonicalURL
	}
	if rawURL == "" {
		return fail(&infraError{fmt.Errorf("analysis %s has no canonical URL", a.ID)})
	}
	canon, err := articles.ParseAndCanonicalize(rawURL)
	if err != nil {
		return fail(&terminalError{Reason: ReasonUnprocessable, Message: SafeMessage(ReasonUnprocessable),
			Detail: "submitted URL could not be canonicalized"})
	}
	host := canon.URL.Hostname()
	registrable := articles.RegistrableDomain(host)

	// Idempotent re-runs: a crash/lease recovery re-runs this same analysis
	// row. Clear any sources a previous attempt inserted so evidence is not
	// duplicated. Rescans use a new analysis row, so this is a same-ID no-op
	// for first-time runs and rescans alike.
	if err := storage.DeleteSourcesForAnalysis(ctx, p.DB, a.ID); err != nil {
		return fail(&infraError{err})
	}

	// Domain record (permanent) and registrable-level blacklist enforcement.
	domain, err := storage.GetOrCreateDomain(ctx, p.DB, host, registrable)
	if err != nil {
		return fail(&infraError{err})
	}
	if denied, reason := p.isDenied(ctx, domain, registrable); denied {
		if uerr := storage.SetAnalysisBlocked(ctx, p.DB, a.ID, "domain_blocked"); uerr != nil {
			return uerr
		}
		emit("blocked", map[string]any{"reason": reason})
		return nil
	}

	// Reputation gate: lookup before first target contact. Unknown fails closed.
	emit("checking_reputation", map[string]any{"host": host})
	if domain.ReputationVerdict == "" || domain.ReputationVerdict == "unknown" ||
		domain.ReputationCheckedAt == nil || clock.Now().Sub(*domain.ReputationCheckedAt) > 24*time.Hour {
		res, err := p.Reputation.Lookup(ctx, host)
		if err != nil {
			// Lookup errors are unknown, not safe: fail closed.
			res = reputation.LookupResult{Verdict: reputation.VerdictUnknown}
		}
		if uerr := storage.UpdateDomainReputation(ctx, p.DB, domain.ID, string(res.Verdict), res.Score, clock.Now()); uerr != nil {
			return fail(&infraError{uerr})
		}
		domain.ReputationVerdict = string(res.Verdict)
	}
	switch reputation.Verdict(domain.ReputationVerdict) {
	case reputation.VerdictUnsafe:
		if uerr := storage.SetAnalysisBlocked(ctx, p.DB, a.ID, "reputation_unsafe"); uerr != nil {
			return uerr
		}
		emit("blocked", map[string]any{"reason": "reputation_unsafe"})
		return nil
	case reputation.VerdictUnknown:
		if !p.AllowUnknownReputation {
			// Fail closed for automatic fetching when reputation is unknown.
			if uerr := storage.SetAnalysisBlocked(ctx, p.DB, a.ID, "reputation_unknown"); uerr != nil {
				return uerr
			}
			emit("blocked", map[string]any{"reason": "reputation_unknown"})
			return nil
		}
		// DEVELOPMENT ONLY: no reputation provider configured. Proceed with a
		// prominent warning on every fetch, per the explicit dev fail-open
		// decision. Never enable this in production.
		logger.Warn("SECURITY WARNING: dev fail-open — fetching with UNKNOWN domain reputation (no urlscan.io configured); do not use in production",
			"host", host, "analysis_id", a.ID)
		emit("checking_reputation", map[string]any{"host": host, "warning": "reputation_unknown_dev_fail_open"})
	}

	// Consent state: denied domains never proceed.
	if domain.ConsentState == "denied" {
		if uerr := storage.SetAnalysisBlocked(ctx, p.DB, a.ID, "consent_denied"); uerr != nil {
			return uerr
		}
		emit("blocked", map[string]any{"reason": "consent_denied"})
		return nil
	}

	// Fetch and classify the submitted page.
	emit("classifying_page", map[string]any{"host": host})
	doc, err := p.Fetcher.FetchGET(ctx, canon.String())
	if err != nil {
		if errors.Is(err, fetcher.ErrBlockedHost) {
			if uerr := storage.SetAnalysisBlocked(ctx, p.DB, a.ID, "domain_blocked"); uerr != nil {
				return uerr
			}
			emit("blocked", map[string]any{"reason": "domain_blocked"})
			return nil
		}
		// Network failures are transient: retry within the job, then terminal.
		return fail(p.retryUnavailable(ctx, canon.String(), err))
	}

	classification := ClassifyPage(doc)
	if classification.Reason != "" {
		return fail(&terminalError{
			Reason:  classification.Reason,
			Message: SafeMessage(classification.Reason),
			Detail:  classification.Detail,
		})
	}

	// Approved article: create the permanent full-URL record only now, after
	// reputation and consent checks are positive.
	articleID, err := storage.GetOrCreateArticle(ctx, p.DB, domain.ID, canon.String(), canon.Hash)
	if err != nil {
		return fail(&infraError{err})
	}
	// Link the analysis to the approved article record.
	_, _ = p.DB.ExecContext(ctx, `UPDATE analyses SET article_id = $2 WHERE id = $1`, a.ID, articleID)
	if domain.ConsentState == "unknown" {
		// No refusal signals detected during fetch; mark allowed for this policy version.
		if uerr := storage.SetDomainConsent(ctx, p.DB, domain.ID, "allowed", "", domain.PolicyVersion); uerr != nil {
			return fail(&infraError{uerr})
		}
	}

	// Publisher reputation: separate metadata, never article scores. Research
	// runs only when due (first appearance or stale) and is then cached on the
	// domain row, so it is not repeated on every analysis. The full grounded
	// result (description, leaning, evidence URL, confidence) is persisted.
	emit("checking_access_policy", map[string]any{"host": host})
	if p.Publisher != nil && storage.PublisherResearchDue(domain, clock.Now(), publisherResearchMaxAge) {
		if leaning, err := p.Publisher.LookupPublisher(ctx, registrable); err == nil {
			_ = storage.SetPublisherReputation(ctx, p.DB, domain.ID, storage.PublisherReputation{
				Description: leaning.Rationale,
				Leaning:     leaning.Label,
				EvidenceURL: leaning.EvidenceURL,
				Provider:    leaning.Provider,
				Confidence:  leaning.Confidence,
				CheckedAt:   clock.Now(),
			})
		}
	}

	// Gather evidence: search the article's TOPIC from several complementary
	// angles — a single query caps out at the provider's per-query result
	// limit (Staan returns at most 10), so multiple angles are what allow
	// thorough research. Merge, filter to independent relevant candidates,
	// deduplicate, and cap.
	queries := buildSearchQueries(classification.Title, classification.Text)
	if len(queries) == 0 {
		return fail(&infraError{fmt.Errorf("no search query could be built for analysis %s", a.ID)})
	}
	emit("searching", map[string]any{"queries": len(queries)})
	var candidates []search.Candidate
	seenCandidate := map[string]bool{}
	var searchErrs []error
	for _, q := range queries {
		cs, err := p.Search.Search(ctx, q, analysisSourceSearchLimit())
		if err != nil {
			searchErrs = append(searchErrs, err)
			continue // one failed angle must not sink the others
		}
		for _, c := range cs {
			key := candidateKey(c.URL)
			if seenCandidate[key] {
				continue
			}
			seenCandidate[key] = true
			candidates = append(candidates, c)
		}
		if len(candidates) >= analysisSourceSearchLimit() {
			candidates = candidates[:analysisSourceSearchLimit()]
			break
		}
	}
	if len(candidates) == 0 && len(searchErrs) == len(queries) {
		return fail(&infraError{fmt.Errorf("search: %w", searchErrs[0])})
	}
	rawCandidates := len(candidates)
	// Keep only independent, topically relevant candidates; utility pages
	// (login/cart/API/feeds) are excluded, but content-section pages are
	// allowed — sources do not need to be articles.
	candidates = sources.FilterCandidates(candidates, sources.FilterContext{
		ArticleTitle:             classification.Title,
		ArticleRegistrableDomain: registrable,
	}, minEvidenceSources)
	emit("searching", map[string]any{"queries": len(queries), "candidates": rawCandidates, "kept": len(candidates)})
	selected := sources.Select(canon.String(), canon.Hash, candidates, MaxSourcesPerAnalysis)
	sources.AssignRoles(selected, host)

	// Fetch each source through the same safety and consent checks; the cap is
	// enforced before any fetch of source 101.
	emit("analyzing_sources", map[string]any{
		"completed_sources": 0,
		"source_limit":      MaxSourcesPerAnalysis,
	})
	type fetchedSource struct {
		sel  sources.Selected
		text string
		ok   bool
	}
	addSource := func(s *storage.AnalysisSource) {
		if err := storage.AddSource(ctx, p.DB, s); err != nil {
			logger.Warn("persist source failed", "error", err, "position", s.Position)
		}
	}
	fetched := make([]fetchedSource, 0, len(selected))
	// Seed with the submitted article's text so mirrors of the article itself
	// (same body at a different URL) are not counted as independent evidence.
	seenText := map[string]bool{textFingerprint(classification.Text): true}
	for i, sel := range selected {
		if i >= MaxSourcesPerAnalysis {
			break // hard stop: source 101 is never fetched
		}
		// Announce the domain being fetched now, before the fetch starts, so
		// the UI shows the source currently under analysis rather than the
		// previously completed one.
		emit("analyzing_sources", map[string]any{
			"completed_sources": i,
			"source_limit":      MaxSourcesPerAnalysis,
			"current_source":    map[string]any{"host": hostOf(sel.URL)},
		})
		// The submitted article was already fetched and classified above;
		// reuse that document instead of fetching it a second time.
		if sel.Hash == canon.Hash {
			now := clock.Now()
			addSource(&storage.AnalysisSource{
				AnalysisID: a.ID, ArticleID: &articleID, CanonicalURL: sel.URL, CanonicalURLHash: sel.Hash,
				Position: sel.Position, FetchStatus: "fetched", ContentHash: &classification.ContentHash,
				RetrievedAt: &now, UsedInDecision: true, EvidenceRole: sel.Role,
			})
			fetched = append(fetched, fetchedSource{sel: sel, text: classification.Text, ok: true})
			continue
		}
		sdoc, err := p.Fetcher.FetchGET(ctx, sel.URL)
		if err != nil {
			addSource(&storage.AnalysisSource{
				AnalysisID: a.ID, CanonicalURL: sel.URL, CanonicalURLHash: sel.Hash,
				Position: sel.Position, FetchStatus: "failed", EvidenceRole: sel.Role,
			})
			continue
		}
		sclass := ClassifyEvidencePage(sdoc)
		if sclass.Reason != "" || !sclass.IsArticle {
			addSource(&storage.AnalysisSource{
				AnalysisID: a.ID, CanonicalURL: sel.URL, CanonicalURLHash: sel.Hash,
				Position: sel.Position, FetchStatus: "rejected", EvidenceRole: sel.Role,
			})
			continue
		}
		// Content dedup: the same article body served at a different URL is not
		// independent evidence. Skip it so it is neither persisted nor sent to
		// the model (which would otherwise read it as corroboration).
		fp := textFingerprint(sclass.Text)
		if seenText[fp] {
			logger.Info("skipping duplicate-content source", "url", sel.URL, "position", sel.Position)
			continue
		}
		seenText[fp] = true
		now := clock.Now()
		addSource(&storage.AnalysisSource{
			AnalysisID: a.ID, CanonicalURL: sel.URL, CanonicalURLHash: sel.Hash,
			Position: sel.Position, FetchStatus: "fetched", ContentHash: &sclass.ContentHash,
			RetrievedAt: &now, UsedInDecision: true, EvidenceRole: sel.Role,
		})
		fetched = append(fetched, fetchedSource{sel: sel, text: sclass.Text, ok: true})
		emit("analyzing_sources", map[string]any{
			"completed_sources": i + 1,
			"source_limit":      MaxSourcesPerAnalysis,
			"current_source":    map[string]any{"host": hostOf(sel.URL)},
		})
	}

	// Minimum evidence gate: a verdict is produced only when enough
	// independent sources were actually read. Otherwise the analysis is
	// rejected as insufficient evidence rather than giving an unreliable
	// verdict (PLAN.md §6). The submitted article itself never counts.
	minRead := p.MinReadSources
	if minRead <= 0 {
		minRead = MinReadSourcesForVerdict
	}
	read := 0
	for _, fs := range fetched {
		if fs.ok && fs.sel.Hash != canon.Hash {
			read++
		}
	}
	if read < minRead {
		return fail(&terminalError{
			Reason:  ReasonInsufficientEvidence,
			Message: SafeMessage(ReasonInsufficientEvidence),
			Detail:  fmt.Sprintf("read %d independent sources, minimum %d required", read, minRead),
		})
	}

	// Build the immutable evidence bundle and call the model with bounded retries.
	emit("synthesizing", map[string]any{})
	bundle := llm.EvidenceBundle{
		ArticleURL:     canon.String(),
		ArticleTitle:   classification.Title,
		ArticleExcerpt: truncate(classification.Text, maxArticleRunesForModel),
		BundleHash:     articles.HashString(canon.Hash + classification.ContentHash),
	}
	for _, fs := range fetched {
		// The submitted article (position 0) is already represented by
		// ArticleExcerpt; counting it again would double-spend the budget.
		// The cap counts unique canonical documents including the article.
		if fs.sel.Hash == canon.Hash {
			continue
		}
		bundle.Sources = append(bundle.Sources, llm.EvidenceSource{
			URL: fs.sel.URL, Excerpt: truncate(fs.text, maxSourceRunesForModel), Role: fs.sel.Role,
		})
	}

	var result *llm.Result
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		raw, err := p.LLM.Analyze(ctx, bundle)
		if err != nil {
			lastErr = err
			continue // transient API failure: bounded retry
		}
		result, err = llm.ValidateResult(raw)
		if err != nil {
			lastErr = err
			continue // formatting failure: bounded retry
		}
		break
	}
	if result == nil {
		// Exhausted retries: infrastructure/provider failure, not a URL rejection.
		return fail(&infraError{fmt.Errorf("llm after %d attempts: %w", maxAttempts, lastErr)})
	}

	// Persist result atomically with minute-precision scan timestamp, then emit
	// the single terminal event so clients fetching the snapshot on "completed"
	// always read the persisted result (no premature terminal signal).
	scannedAt := TruncateMinute(clock.Now())
	if err := storage.SetAnalysisSucceeded(ctx, p.DB, a.ID, scannedAt,
		result.Category, result.MisinformationLevel, result.ManipulationLevel,
		result.BiasValue, result.BiasApplicable, result.Rationale,
		classification.ContentHash, bundle.BundleHash, classification.Title); err != nil {
		return fail(&infraError{err})
	}
	emit("completed", map[string]any{
		"scanned_at":          FormatRFC3339UTC(scannedAt),
		"rescan_available_at": FormatRFC3339UTC(RescanAvailableAt(scannedAt)),
		"category":            result.Category,
	})
	return nil
}

// retryUnavailable retries transient network failures with bounded attempts,
// then converts to a terminal 'unavailable' rejection.
func (p *Pipeline) retryUnavailable(ctx context.Context, url string, lastErr error) error {
	const maxAttempts = 3
	for attempt := 1; attempt < maxAttempts; attempt++ {
		select {
		case <-ctx.Done():
			return &infraError{ctx.Err()}
		case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
		}
		_, err := p.Fetcher.FetchGET(ctx, url)
		if err == nil {
			// Recovered; caller will re-fetch. Treat as retryable infra for now.
			return &infraError{fmt.Errorf("transient recovery path: %w", lastErr)}
		}
		lastErr = err
	}
	return &terminalError{Reason: ReasonUnavailable, Message: SafeMessage(ReasonUnavailable),
		Detail: fmt.Sprintf("fetch failed after %d attempts", maxAttempts)}
}

// persistRejection stores the terminal rejection and its negative-cache record.
func (p *Pipeline) persistRejection(ctx context.Context, a *storage.Analysis, attemptedAt time.Time, reason, message, detail string) error {
	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := storage.SetAnalysisRejected(ctx, p.DB, a.ID, attemptedAt, reason, message, detail); err != nil {
		return err
	}
	var detailPtr *string
	if detail != "" {
		detailPtr = &detail
	}
	rej := &storage.URLRejection{
		DomainID:         a.DomainID,
		AnalysisID:       a.ID,
		CanonicalURLHash: a.CanonicalURLHash,
		CanonicalURL:     a.CanonicalURL,
		ReasonCode:       reason,
		SafeMessage:      message,
		Detail:           detailPtr,
		AttemptedAt:      attemptedAt,
	}
	if err := storage.CreateRejection(ctx, p.DB, rej); err != nil {
		// Another active rejection may exist (race); that is acceptable.
		if !storage.IsUniqueViolation(err) {
			return err
		}
	}
	return tx.Commit()
}

// isDenied checks host and registrable-domain blacklists.
func (p *Pipeline) isDenied(ctx context.Context, domain *storage.Domain, registrable string) (bool, string) {
	if domain.ConsentState == "denied" {
		reason := "consent_denied"
		if domain.BlacklistReason != nil {
			reason = *domain.BlacklistReason
		}
		return true, reason
	}
	// Registrable-domain-level blacklist: alternating subdomains cannot bypass.
	if other, err := storage.GetDomainByRegistrable(ctx, p.DB, registrable); err == nil && other.ID != domain.ID {
		reason := "consent_denied"
		if other.BlacklistReason != nil {
			reason = *other.BlacklistReason
		}
		return true, reason
	}
	return false, ""
}

func analysisSourceSearchLimit() int { return MaxSourcesPerAnalysis + 20 }

// textFingerprint returns a stable hash of normalized article text. It is used
// to detect the same article served at different URLs (e.g. BBC /1/hi/ vs
// /2/hi/ paths, or mirrors): identical body text yields an identical
// fingerprint even when the canonical URL hashes differ.
func textFingerprint(text string) string {
	norm := strings.ToLower(strings.Join(strings.Fields(text), " "))
	return articles.HashString(norm)
}

// minEvidenceSources is the number of independent relevant sources we aim to
// keep after filtering before relaxing the relevance requirement.
const minEvidenceSources = 3

// MinReadSourcesForVerdict is the minimum number of independent sources that
// must actually be read (fetched and yielding usable text) before the
// pipeline produces a verdict. Below it the analysis is rejected as
// insufficient_evidence rather than giving an unreliable assessment.
const MinReadSourcesForVerdict = 10

// publisherResearchMaxAge is how long a domain's grounded publisher-reputation
// research stays cached before it is re-researched. Research runs on a domain's
// first appearance and then at most this often.
const publisherResearchMaxAge = 30 * 24 * time.Hour

// Content budgets sent to the model. Large enough to capture the real article
// body (SPA extractions run to tens of thousands of characters) while staying
// within provider context limits.
const (
	maxArticleRunesForModel = 12000
	maxSourceRunesForModel  = 1500
)

// Search-query budgets. Staan.AI (which wraps Qwant) rejects over-long queries
// with HTTP 400; against the live API we observed rejections once the
// URL-encoded query grew past roughly 420 bytes. Keep a wide safety margin so
// ordinary articles never trip the limit.
const (
	maxQueryEncodedBytes = 256
	maxQueryWords        = 32
)

// normalizeQueryText decodes HTML entities (e.g. &#x22; -> "), strips invalid
// UTF-8 and null bytes, and collapses all whitespace so the query is clean.
func normalizeQueryText(s string) string {
	s = html.UnescapeString(s)
	s = sanitizeText(s)
	return strings.Join(strings.Fields(s), " ")
}

// buildSearchQuery builds a short, topic-focused search query from the article
// title (the strongest topic signal) plus a bounded leading excerpt, rather
// than the raw first bytes of the page (which are usually navigation
// boilerplate). The result is truncated at a word boundary to fit both an
// encoded-byte budget and a word budget, so it stays within what the search
// provider accepts and never cuts a word in half.
func buildSearchQuery(title, text string) string {
	title = normalizeQueryText(title)
	excerpt := normalizeQueryText(text)
	// Bound the excerpt before splitting; the query never uses this much anyway.
	if len(excerpt) > 2000 {
		excerpt = excerpt[:2000]
	}
	combined := strings.TrimSpace(title + " " + excerpt)
	if combined == "" {
		return ""
	}
	var b strings.Builder
	words := 0
	for _, w := range strings.Fields(combined) {
		if words >= maxQueryWords {
			break
		}
		candidate := w
		if b.Len() > 0 {
			candidate = b.String() + " " + w
		}
		if len(neturl.QueryEscape(candidate)) > maxQueryEncodedBytes {
			break
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w)
		words++
	}
	return b.String()
}

// buildSearchQueries builds several complementary search angles for thorough
// evidence gathering: the topic query (title + leading excerpt), the title
// alone, the article's distinctive key terms, a fact-check angle (surfaces
// debunkings and contradicting evidence), and the leading sentence. A single
// query caps out at the provider's per-query result limit, and real-world
// fetch success rates are well below 100%, so multiple angles are what allow
// research to gather enough readable sources. Duplicates and empty queries
// are dropped.
func buildSearchQueries(title, text string) []string {
	var queries []string
	seen := map[string]bool{}
	add := func(q string) {
		q = strings.TrimSpace(q)
		if q == "" || seen[q] {
			return
		}
		seen[q] = true
		queries = append(queries, q)
	}
	add(buildSearchQuery(title, text))
	add(buildSearchQuery(title, ""))
	if terms := sources.KeyTerms(title); len(terms) > 0 {
		joined := strings.Join(terms, " ")
		add(joined)
		add(joined + " fact check")
	}
	add(buildSearchQuery("", firstSentence(text)))
	return queries
}

// firstSentence returns the leading sentence of the article text (bounded),
// used as a natural-phrasing search angle.
func firstSentence(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.Index(text, ". "); i > 0 {
		text = text[:i+1]
	}
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

// candidateKey returns a deduplication key for a search candidate URL: the
// canonical hash when parseable, else the normalized raw URL.
func candidateKey(rawURL string) string {
	c, err := articles.ParseAndCanonicalize(rawURL)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(rawURL))
	}
	return c.Hash
}

func hostOf(rawURL string) string {
	c, err := articles.ParseAndCanonicalize(rawURL)
	if err != nil {
		return ""
	}
	return c.URL.Hostname()
}

// truncate limits s to n bytes without splitting a multi-byte UTF-8 rune, and
// strips null bytes and invalid UTF-8 that PostgreSQL TEXT would reject.
func truncate(s string, n int) string {
	s = sanitizeText(s)
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := s[:n]
	// Back off to a rune boundary.
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// sanitizeText replaces invalid UTF-8 and removes null bytes so extracted
// web content is safe to persist and to send to providers.
func sanitizeText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	return strings.ReplaceAll(s, "\x00", "")
}

func stringPtr(s string) *string { return &s }

// Ensure json import is used (payload marshaling happens in the sink).
var _ = json.Marshal
