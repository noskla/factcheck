package analysis

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"factcheck/internal/articles"
	"factcheck/internal/auth"
	"factcheck/internal/storage"
	"factcheck/internal/websocket"
)

// QuotaCharger charges one unit of a caller's daily quota. The production
// implementation is *auth.Service; nil disables charging (tests that focus
// on other behavior leave it nil).
type QuotaCharger interface {
	Charge(ctx context.Context, c auth.Caller) (auth.Decision, error)
}

// Service implements the submission, cache, and rescan business logic. HTTP
// handlers in cmd/api are thin wrappers around this service.
type Service struct {
	DB      *sql.DB
	Clock   Clock
	Tickets *websocket.TicketStore
	Quota   QuotaCharger
}

func NewService(db *sql.DB, clock Clock, tickets *websocket.TicketStore) *Service {
	if clock == nil {
		clock = NewRealClock()
	}
	return &Service{DB: db, Clock: clock, Tickets: tickets}
}

// SubmitResponse is the API result of POST /api/analyses.
type SubmitResponse struct {
	Status              string  `json:"status"` // cached_success, cached_rejection, queued, running, blocked
	AnalysisID          string  `json:"analysis_id"`
	Title               *string `json:"title,omitempty"` // extracted article title
	WSURL               string  `json:"ws_url,omitempty"`
	Ticket              string  `json:"ticket,omitempty"`
	Category            *string `json:"category,omitempty"`
	MisinformationLevel *int    `json:"misinformation_level,omitempty"`
	ManipulationLevel   *int    `json:"manipulation_level,omitempty"`
	BiasValue           *int    `json:"bias_value,omitempty"`
	BiasApplicable      bool    `json:"bias_applicable"`
	Rationale           *string `json:"rationale,omitempty"`
	ScannedAt           *string `json:"scanned_at,omitempty"`
	AttemptedAt         *string `json:"attempted_at,omitempty"`
	RejectionReason     *string `json:"rejection_reason,omitempty"`
	RejectionMessage    *string `json:"rejection_message,omitempty"`
	// RejectionDetail is a short, safe technical explanation of the concrete
	// signal behind the rejection (HTTP status, declared page type, etc.).
	RejectionDetail     *string     `json:"rejection_detail,omitempty"`
	RescanAvailableAt   string      `json:"rescan_available_at,omitempty"`
	AnalyzerVersion     string      `json:"analyzer_version,omitempty"`
	SourceLimit         int         `json:"source_limit"`
	RescanCooldownHours int         `json:"rescan_cooldown_hours"`
	Sources             []SourceDTO `json:"sources,omitempty"`
	PublisherLeaning    string      `json:"publisher_leaning,omitempty"`
	// Grounded publisher-reputation research (PLAN.md §5.4): a short
	// description of the publisher (ownership, funding, political ties) and
	// the evidence source it is based on.
	PublisherDescription string `json:"publisher_description,omitempty"`
	PublisherEvidenceURL string `json:"publisher_evidence_url,omitempty"`
	PublisherConfidence  string `json:"publisher_confidence,omitempty"`
	PublisherDomain      string `json:"publisher_domain,omitempty"`
	ContentChanged       bool   `json:"content_changed,omitempty"`
	// Quota fields are set on 429 rate_limited responses (PLAN.md §9b).
	QuotaLimit   int    `json:"quota_limit,omitempty"`
	QuotaUsed    int    `json:"quota_used,omitempty"`
	QuotaResetAt string `json:"quota_reset_at,omitempty"`
}

// SourceDTO is one evidence source as exposed by the API. Descriptions and
// quotes are intentionally NOT included: auto-extracted excerpts were
// inaccurate (often navigation boilerplate) and misrepresented the sources.
type SourceDTO struct {
	URL            string `json:"url"`
	Role           string `json:"role"`
	FetchStatus    string `json:"fetch_status"`
	UsedInDecision bool   `json:"used_in_decision"`
}

// Submit validates, canonicalizes, and routes a submitted URL: cached success,
// negative cache, active-job attach, or enqueue. Cache hits perform zero
// target, search, reputation, and Mistral requests and consume no quota;
// only paths that start or attach to real work (202) charge one unit.
func (s *Service) Submit(ctx context.Context, rawURL string, caller auth.Caller) (*SubmitResponse, int, error) {
	canon, err := articles.ParseAndCanonicalize(rawURL)
	if err != nil {
		return nil, 400, fmt.Errorf("invalid URL: %w", err)
	}
	host := canon.URL.Hostname()
	registrable := articles.RegistrableDomain(host)

	// Local block check before any network request.
	if domain, err := storage.GetDomainByHost(ctx, s.DB, host); err == nil && domain.ConsentState == "denied" {
		return &SubmitResponse{Status: "blocked", AnalysisID: ""}, 200, nil
	}
	if denied, err := storage.GetDomainByRegistrable(ctx, s.DB, registrable); err == nil && denied.ConsentState == "denied" {
		return &SubmitResponse{Status: "blocked", AnalysisID: ""}, 200, nil
	}

	// Deduplicate active work first: attach instead of creating another job.
	if active, err := storage.GetActiveAnalysisByHash(ctx, s.DB, canon.Hash); err == nil {
		if resp, code, err := s.chargeQuota(ctx, caller); resp != nil || err != nil {
			return resp, code, err
		}
		return s.attachResponse(ctx, active, caller.ScopeKey), 202, nil
	}

	// Successful cache.
	if success, err := storage.GetLatestSuccessfulByHash(ctx, s.DB, canon.Hash); err == nil {
		return s.cachedSuccessResponse(ctx, success), 200, nil
	}

	// Negative cache: active stored rejection.
	if rej, err := storage.GetActiveRejectionByHash(ctx, s.DB, canon.Hash); err == nil {
		return s.cachedRejectionResponse(rej), 200, nil
	}

	// Enqueue a new job. Quota is charged BEFORE any row exists so an
	// over-limit caller can never leave work behind for the worker.
	if resp, code, err := s.chargeQuota(ctx, caller); resp != nil || err != nil {
		return resp, code, err
	}
	domain, err := storage.GetOrCreateDomain(ctx, s.DB, host, registrable)
	if err != nil {
		return nil, 500, err
	}
	urlStr := canon.String()
	a := &storage.Analysis{
		DomainID:         domain.ID,
		CanonicalURLHash: canon.Hash,
		CanonicalURL:     &urlStr,
		AnalyzerVersion:  AnalyzerVersion,
		AvailableAt:      s.Clock.Now(),
	}
	if err := storage.CreateAnalysis(ctx, s.DB, a); err != nil {
		if storage.IsUniqueViolation(err) {
			// Lost a race with a concurrent submission: attach to the winner.
			// Already charged above; attaching must not charge twice.
			if active, err2 := storage.GetActiveAnalysisByHash(ctx, s.DB, canon.Hash); err2 == nil {
				return s.attachResponse(ctx, active, caller.ScopeKey), 202, nil
			}
		}
		return nil, 500, err
	}
	return s.attachResponse(ctx, a, caller.ScopeKey), 202, nil
}

// chargeQuota consumes one quota unit when a limiter is configured. It
// returns (nil, 0, nil) when the call may proceed, a 429 response when the
// caller is over the daily limit, or a 500 error on infrastructure failure.
func (s *Service) chargeQuota(ctx context.Context, caller auth.Caller) (*SubmitResponse, int, error) {
	if s.Quota == nil {
		return nil, 0, nil
	}
	d, err := s.Quota.Charge(ctx, caller)
	if err != nil {
		return nil, 500, fmt.Errorf("quota charge: %w", err)
	}
	if d.Allowed {
		return nil, 0, nil
	}
	return &SubmitResponse{
		Status:              "rate_limited",
		QuotaLimit:          d.Limit,
		QuotaUsed:           d.Used,
		QuotaResetAt:        FormatRFC3339UTC(d.ResetAt),
		SourceLimit:         MaxSourcesPerAnalysis,
		RescanCooldownHours: int(UserRescanCooldown.Hours()),
		BiasApplicable:      false,
	}, 429, nil
}

// GetAnalysis returns an authorized snapshot of one analysis.
func (s *Service) GetAnalysis(ctx context.Context, id string) (*SubmitResponse, int, error) {
	a, err := storage.GetAnalysis(ctx, s.DB, id)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, 404, err
	}
	if err != nil {
		return nil, 500, err
	}
	resp := &SubmitResponse{
		Status:              a.Status,
		AnalysisID:          a.ID,
		SourceLimit:         MaxSourcesPerAnalysis,
		RescanCooldownHours: int(UserRescanCooldown.Hours()),
		AnalyzerVersion:     a.AnalyzerVersion,
		BiasApplicable:      a.BiasApplicable,
	}
	switch a.Status {
	case "succeeded":
		resp.Status = "completed"
		resp.Title = a.Title
		resp.Category = a.Category
		resp.MisinformationLevel = a.MisinformationLevel
		resp.ManipulationLevel = a.ManipulationLevel
		resp.BiasValue = a.BiasValue
		resp.Rationale = a.Rationale
		if a.ScannedAt != nil {
			v := FormatRFC3339UTC(*a.ScannedAt)
			resp.ScannedAt = &v
			resp.RescanAvailableAt = FormatRFC3339UTC(RescanAvailableAt(*a.ScannedAt))
		}
		sources, _ := storage.GetSourcesByAnalysis(ctx, s.DB, a.ID)
		for _, src := range sources {
			resp.Sources = append(resp.Sources, SourceDTO{
				URL: src.CanonicalURL, Role: src.EvidenceRole,
				FetchStatus:    src.FetchStatus,
				UsedInDecision: src.UsedInDecision,
			})
		}
		s.attachPublisher(ctx, resp, a)
	case "rejected":
		resp.RejectionReason = a.RejectionReason
		resp.RejectionMessage = a.RejectionMessage
		resp.RejectionDetail = a.RejectionDetail
		if a.AttemptedAt != nil {
			v := FormatRFC3339UTC(*a.AttemptedAt)
			resp.AttemptedAt = &v
			resp.RescanAvailableAt = FormatRFC3339UTC(RescanAvailableAt(*a.AttemptedAt))
		}
	}
	return resp, 200, nil
}

// Reanalyze enqueues a user-requested rescan only at or after the
// server-computed rescan_available_at. Early or tampered requests are rejected
// with rescan_available_at and zero external calls.
func (s *Service) Reanalyze(ctx context.Context, id string, caller auth.Caller) (*SubmitResponse, int, error) {
	a, err := storage.GetAnalysis(ctx, s.DB, id)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, 404, err
	}
	if err != nil {
		return nil, 500, err
	}

	// Only terminal analyses are rescanable.
	var terminalTime *time.Time
	switch a.Status {
	case "succeeded":
		terminalTime = a.ScannedAt
	case "rejected":
		terminalTime = a.AttemptedAt
	default:
		return nil, 409, fmt.Errorf("analysis is not in a terminal state")
	}
	if terminalTime == nil {
		return nil, 409, fmt.Errorf("analysis has no terminal timestamp")
	}

	// Server-side cooldown enforcement using the server's UTC clock. Client
	// timestamps are never trusted.
	availableAt := RescanAvailableAt(*terminalTime)
	now := s.Clock.Now()
	if now.Before(availableAt) {
		return &SubmitResponse{
			Status:            "rescan_not_available",
			AnalysisID:        a.ID,
			RescanAvailableAt: FormatRFC3339UTC(availableAt),
		}, 425, fmt.Errorf("rescan not available until %s", FormatRFC3339UTC(availableAt))
	}

	// Domain-block checks: a security or consent block cannot be overridden.
	if a.CanonicalURL != nil {
		if canon, err := articles.ParseAndCanonicalize(*a.CanonicalURL); err == nil {
			host := canon.URL.Hostname()
			if domain, err := storage.GetDomainByHost(ctx, s.DB, host); err == nil && domain.ConsentState == "denied" {
				return &SubmitResponse{Status: "blocked", AnalysisID: a.ID}, 200, nil
			}
			if denied, err := storage.GetDomainByRegistrable(ctx, s.DB, articles.RegistrableDomain(host)); err == nil && denied.ConsentState == "denied" {
				return &SubmitResponse{Status: "blocked", AnalysisID: a.ID}, 200, nil
			}
		}
	}

	// Active-work deduplication: repeated clicks attach to the running job.
	if active, err := storage.GetActiveAnalysisByHash(ctx, s.DB, a.CanonicalURLHash); err == nil {
		if resp, code, err := s.chargeQuota(ctx, caller); resp != nil || err != nil {
			return resp, code, err
		}
		return s.attachResponse(ctx, active, caller.ScopeKey), 202, nil
	}

	// Charge BEFORE the transaction creates any row so an over-limit caller
	// can never leave work behind.
	if resp, code, err := s.chargeQuota(ctx, caller); resp != nil || err != nil {
		return resp, code, err
	}

	// Supersede an active rejection (preserved as history) and enqueue exactly
	// one new job linked to the earlier attempt.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, 500, err
	}
	defer tx.Rollback()
	if rej, err := storage.GetActiveRejectionByHash(ctx, s.DB, a.CanonicalURLHash); err == nil {
		if err := storage.SupersedeRejection(ctx, s.DB, rej.ID, now); err != nil {
			return nil, 500, err
		}
	}
	newAnalysis := &storage.Analysis{
		DomainID:         a.DomainID,
		ArticleID:        a.ArticleID,
		CanonicalURLHash: a.CanonicalURLHash,
		CanonicalURL:     a.CanonicalURL,
		AnalyzerVersion:  AnalyzerVersion,
		RescanOf:         &a.ID,
		AvailableAt:      now,
	}
	if err := storage.CreateAnalysis(ctx, s.DB, newAnalysis); err != nil {
		if storage.IsUniqueViolation(err) {
			tx.Rollback()
			// Already charged above; attaching must not charge twice.
			if active, err2 := storage.GetActiveAnalysisByHash(ctx, s.DB, a.CanonicalURLHash); err2 == nil {
				return s.attachResponse(ctx, active, caller.ScopeKey), 202, nil
			}
		}
		return nil, 500, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 500, err
	}
	return s.attachResponse(ctx, newAnalysis, caller.ScopeKey), 202, nil
}

// IssueTicket creates a short-lived scoped WebSocket ticket for an analysis.
func (s *Service) IssueTicket(ctx context.Context, id, subscriber string) (*websocket.Ticket, int, error) {
	if _, err := storage.GetAnalysis(ctx, s.DB, id); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, 404, err
		}
		return nil, 500, err
	}
	return s.Tickets.Issue(id, subscriber), 200, nil
}

func (s *Service) attachResponse(ctx context.Context, a *storage.Analysis, subscriber string) *SubmitResponse {
	resp := &SubmitResponse{
		Status:              a.Status,
		AnalysisID:          a.ID,
		SourceLimit:         MaxSourcesPerAnalysis,
		RescanCooldownHours: int(UserRescanCooldown.Hours()),
	}
	if a.Status == "queued" {
		resp.Status = "queued"
	} else if a.Status == "running" {
		resp.Status = "running"
	}
	if s.Tickets != nil && subscriber != "" {
		t := s.Tickets.Issue(a.ID, subscriber)
		resp.Ticket = t.Token
	}
	return resp
}

func (s *Service) cachedSuccessResponse(ctx context.Context, a *storage.Analysis) *SubmitResponse {
	resp := &SubmitResponse{
		Status:              "cached_success",
		AnalysisID:          a.ID,
		Title:               a.Title,
		Category:            a.Category,
		MisinformationLevel: a.MisinformationLevel,
		ManipulationLevel:   a.ManipulationLevel,
		BiasValue:           a.BiasValue,
		BiasApplicable:      a.BiasApplicable,
		Rationale:           a.Rationale,
		AnalyzerVersion:     a.AnalyzerVersion,
		SourceLimit:         MaxSourcesPerAnalysis,
		RescanCooldownHours: int(UserRescanCooldown.Hours()),
	}
	if a.ScannedAt != nil {
		v := FormatRFC3339UTC(*a.ScannedAt)
		resp.ScannedAt = &v
		resp.RescanAvailableAt = FormatRFC3339UTC(RescanAvailableAt(*a.ScannedAt))
	}
	sources, _ := storage.GetSourcesByAnalysis(ctx, s.DB, a.ID)
	for _, src := range sources {
		resp.Sources = append(resp.Sources, SourceDTO{
			URL: src.CanonicalURL, Role: src.EvidenceRole,
			FetchStatus:    src.FetchStatus,
			UsedInDecision: src.UsedInDecision,
		})
	}
	// Changed-content indicator: compare against the previous scan's hash.
	if a.RescanOf != nil {
		if prev, err := storage.GetAnalysis(ctx, s.DB, *a.RescanOf); err == nil &&
			prev.ContentHash != nil && a.ContentHash != nil && *prev.ContentHash != *a.ContentHash {
			resp.ContentChanged = true
		}
	}
	s.attachPublisher(ctx, resp, a)
	return resp
}

// attachPublisher copies the domain's grounded publisher-reputation research
// (description, leaning, evidence URL, confidence) onto the response, kept
// separate from article-level scores. Missing domain data leaves fields empty.
func (s *Service) attachPublisher(ctx context.Context, resp *SubmitResponse, a *storage.Analysis) {
	domain, err := storage.GetDomainByHost(ctx, s.DB, hostOfAnalysis(a))
	if err != nil {
		return
	}
	resp.PublisherLeaning = domain.PublisherLeaning
	resp.PublisherDescription = domain.PublisherDescription
	resp.PublisherEvidenceURL = domain.PublisherEvidenceURL
	resp.PublisherConfidence = domain.PublisherConfidence
	resp.PublisherDomain = domain.CanonicalHost
}

func (s *Service) cachedRejectionResponse(r *storage.URLRejection) *SubmitResponse {
	attempted := FormatRFC3339UTC(r.AttemptedAt)
	return &SubmitResponse{
		Status:              "cached_rejection",
		AnalysisID:          r.AnalysisID,
		RejectionReason:     &r.ReasonCode,
		RejectionMessage:    &r.SafeMessage,
		RejectionDetail:     r.Detail,
		AttemptedAt:         &attempted,
		RescanAvailableAt:   FormatRFC3339UTC(RescanAvailableAt(r.AttemptedAt)),
		SourceLimit:         MaxSourcesPerAnalysis,
		RescanCooldownHours: int(UserRescanCooldown.Hours()),
	}
}

func hostOfAnalysis(a *storage.Analysis) string {
	if a.CanonicalURL == nil {
		return ""
	}
	c, err := articles.ParseAndCanonicalize(*a.CanonicalURL)
	if err != nil {
		return ""
	}
	return c.URL.Hostname()
}
