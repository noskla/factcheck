// Package tests holds integration tests that run against a real PostgreSQL
// instance (disposable) with fake providers. No test contacts real articles
// or external providers.
//
// Run with:
//
//	FACTCHECK_TEST_DATABASE_URL=postgres://factcheck:factcheck@localhost:5432/factcheck_test?sslmode=disable \
//	  go test ./tests/ -run Integration -v
package tests

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"log/slog"

	"factcheck/internal/analysis"
	"factcheck/internal/auth"
	"factcheck/internal/favicon"
	"factcheck/internal/fetcher"
	"factcheck/internal/llm"
	"factcheck/internal/queue"
	"factcheck/internal/reputation"
	"factcheck/internal/search"
	"factcheck/internal/storage"
	ws "factcheck/internal/websocket"
)

// --- Test harness ---

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func (f *fakeClock) Set(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = t
}

// fakeFetcher is a programmable PageFetcher. It counts calls per URL and
// returns programmed documents or errors. No network is contacted.
type fakeFetcher struct {
	mu      sync.Mutex
	docs    map[string]*fetcher.Document
	errs    map[string]error
	calls   map[string]int
	blocked map[string]bool
}

func newFakeFetcher() *fakeFetcher {
	return &fakeFetcher{
		docs:    map[string]*fetcher.Document{},
		errs:    map[string]error{},
		calls:   map[string]int{},
		blocked: map[string]bool{},
	}
}

func (f *fakeFetcher) setDoc(url string, status int, contentType, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.docs[url] = &fetcher.Document{
		URL: url, StatusCode: status, ContentType: contentType,
		Body: []byte(body), Header: map[string][]string{},
	}
}

func (f *fakeFetcher) setErr(url string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[url] = err
}

func (f *fakeFetcher) callCount(url string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[url]
}

func (f *fakeFetcher) totalCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func (f *fakeFetcher) FetchGET(ctx context.Context, rawURL string) (*fetcher.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[rawURL]++
	if f.blocked[rawURL] {
		return nil, fetcher.ErrBlockedHost
	}
	if err, ok := f.errs[rawURL]; ok {
		return nil, err
	}
	if doc, ok := f.docs[rawURL]; ok {
		return doc, nil
	}
	return nil, fmt.Errorf("no fixture for %s", rawURL)
}

// countingSearch wraps search.FakeProvider with call counting.
type harness struct {
	t          *testing.T
	db         *sql.DB
	clock      *fakeClock
	fetcher    *fakeFetcher
	reputation *reputation.FakeLookup
	publisher  *reputation.FakePublisher
	search     *search.FakeProvider
	llm        *llm.FakeProvider
	service    *analysis.Service
	pipeline   *analysis.Pipeline
	queue      *queue.Queue
	hub        *ws.Hub
}

var articleBody = `<html><head><title>Real News</title></head><body><article>` +
	strings.Repeat("This is a real article with substantial content about current events and verified facts. ", 12) +
	`</article></body></html>`

func newHarness(t *testing.T) *harness {
	t.Helper()
	databaseURL := os.Getenv("FACTCHECK_TEST_DATABASE_URL")
	if databaseURL == "" {
		databaseURL = "postgres://factcheck:factcheck@localhost:5432/factcheck_test?sslmode=disable"
	}
	ctx := context.Background()
	db, err := storage.Open(ctx, databaseURL)
	if err != nil {
		t.Skipf("test database unavailable: %v", err)
	}
	// Fresh schema per test run: drop and re-migrate.
	for _, tbl := range []string{"analysis_events", "analysis_sources", "url_rejections", "analyses", "articles", "domain_policy_history", "domains", "quota_usage", "recovery_codes", "sessions", "users", "schema_migrations"} {
		if _, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS `+tbl+` CASCADE`); err != nil {
			t.Fatalf("drop %s: %v", tbl, err)
		}
	}
	if err := storage.Migrate(ctx, db, "../migrations"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	clock := &fakeClock{now: time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)}
	f := newFakeFetcher()
	rep := &reputation.FakeLookup{}
	pub := &reputation.FakePublisher{}
	searchProvider := &search.FakeProvider{Count: 3}
	llmProvider := &llm.FakeProvider{Mode: "ok"}
	tickets := ws.NewTicketStore(ws.TicketTTL)
	hub := ws.NewHub(db)

	h := &harness{
		t: t, db: db, clock: clock, fetcher: f,
		reputation: rep, publisher: pub, search: searchProvider, llm: llmProvider,
		service: analysis.NewService(db, clock, tickets),
		queue:   queue.New(db),
		hub:     hub,
	}
	h.pipeline = &analysis.Pipeline{
		DB: db, Fetcher: f, Reputation: rep, Publisher: pub,
		Search: searchProvider, LLM: llmProvider, Clock: clock,
		MaxLLMAttempts: 3,
		// Tests inject a low evidence minimum so each test stays focused on
		// its own subject; the dedicated insufficient-evidence gate tests
		// exercise the production default (analysis.MinReadSourcesForVerdict).
		MinReadSources: 3,
	}
	return h
}

// programEvidence programs n distinct-bodied evidence documents (matching the
// fake search provider's candidate URLs) and points the fake search at them.
// Distinct bodies matter: identical bodies are content-deduped as mirrors and
// never count as read independent sources.
func (h *harness) programEvidence(n int) {
	h.search.Count = n
	for i := 0; i < n; i++ {
		body := fmt.Sprintf(`<html><head><title>Evidence %d</title></head><body><article>%s</article></body></html>`,
			i, strings.Repeat(fmt.Sprintf("Unique evidence report number %d with verified facts. ", i), 12))
		h.fetcher.setDoc(fmt.Sprintf("https://evidence-%d.example.org/article/%d", i, i), 200, "text/html", body)
	}
}

// runNextJob claims and runs one queued job through the pipeline.
func (h *harness) runNextJob(ctx context.Context) *storage.Analysis {
	h.t.Helper()
	a, err := h.queue.Claim(ctx, h.clock.Now())
	if errors.Is(err, queue.ErrEmpty) {
		h.t.Fatal("no queued job to run")
	}
	if err != nil {
		h.t.Fatalf("claim: %v", err)
	}
	if err := h.pipeline.Run(ctx, a, h.hub); err != nil {
		h.t.Logf("pipeline returned error (may be expected): %v", err)
	}
	updated, err := storage.GetAnalysis(ctx, h.db, a.ID)
	if err != nil {
		h.t.Fatalf("reload analysis: %v", err)
	}
	return updated
}

func (h *harness) submit(ctx context.Context, url string) (*analysis.SubmitResponse, int) {
	h.t.Helper()
	resp, code, err := h.service.Submit(ctx, url, testCaller("test-subscriber"))
	if err != nil && code != 425 {
		h.t.Fatalf("submit %s: code=%d err=%v", url, code, err)
	}
	return resp, code
}

// testCaller builds a caller for pipeline tests. Role unlimited means quota
// charging (when configured) never limits these tests; dedicated quota tests
// construct their own callers.
func testCaller(scope string) auth.Caller {
	return auth.Caller{ScopeKey: scope, Role: auth.RoleUnlimited}
}

// --- Tests ---

func TestIntegration_MigrateApplies(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	// Migrations applied: verify key tables and constraints exist.
	for _, tbl := range []string{"domains", "articles", "analyses", "url_rejections", "analysis_sources", "analysis_events"} {
		var exists bool
		err := h.db.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_name = $1)`, tbl).Scan(&exists)
		if err != nil || !exists {
			t.Fatalf("table %s missing (err=%v)", tbl, err)
		}
	}
	// Partial unique index: one active job per URL hash.
	var idx bool
	err := h.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM pg_indexes WHERE indexname = 'analyses_one_active_per_url')`).Scan(&idx)
	if err != nil || !idx {
		t.Fatal("partial unique index analyses_one_active_per_url missing")
	}
}

func TestIntegration_SubmitQueueRunSucceedThenCacheHit(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/1"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.programEvidence(3)

	// First submission: queued, 202.
	resp, code := h.submit(ctx, url)
	if code != 202 || resp.Status != "queued" {
		t.Fatalf("first submit: code=%d status=%q, want 202 queued", code, resp.Status)
	}
	if resp.Ticket == "" {
		t.Fatal("expected a scoped WebSocket ticket")
	}

	// Worker runs the job.
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("analysis status = %q, want succeeded", done.Status)
	}
	if done.ScannedAt == nil {
		t.Fatal("scanned_at must be set")
	}
	// Minute precision.
	if done.ScannedAt.Second() != 0 || done.ScannedAt.Nanosecond() != 0 {
		t.Fatalf("scanned_at not truncated to minute: %v", done.ScannedAt)
	}
	if done.Category == nil || *done.Category == "" {
		t.Fatal("category must be set on success")
	}
	if done.MisinformationLevel == nil || done.ManipulationLevel == nil {
		t.Fatal("scores must be set on success")
	}

	// Record provider call counts after the real run.
	fetchCalls := h.fetcher.totalCalls()
	llmCalls := h.llm.Calls
	repCalls := h.reputation.Calls
	searchCalls := h.search.Calls

	// Second submission: cached success, 200, ZERO external calls.
	resp2, code2 := h.submit(ctx, url)
	if code2 != 200 || resp2.Status != "cached_success" {
		t.Fatalf("second submit: code=%d status=%q, want 200 cached_success", code2, resp2.Status)
	}
	if resp2.ScannedAt == nil || *resp2.ScannedAt != analysis.FormatRFC3339UTC(*done.ScannedAt) {
		t.Fatalf("cached result must show the ORIGINAL scan time: got %v want %v",
			resp2.ScannedAt, analysis.FormatRFC3339UTC(*done.ScannedAt))
	}
	if resp2.RescanAvailableAt == "" {
		t.Fatal("cached response must include rescan_available_at")
	}
	wantAvailable := analysis.FormatRFC3339UTC(analysis.RescanAvailableAt(*done.ScannedAt))
	if resp2.RescanAvailableAt != wantAvailable {
		t.Fatalf("rescan_available_at = %q, want %q", resp2.RescanAvailableAt, wantAvailable)
	}
	if h.fetcher.totalCalls() != fetchCalls {
		t.Fatal("cache hit performed target fetches")
	}
	if h.llm.Calls != llmCalls {
		t.Fatal("cache hit called Mistral")
	}
	if h.reputation.Calls != repCalls {
		t.Fatal("cache hit called urlscan.io")
	}
	if h.search.Calls != searchCalls {
		t.Fatal("cache hit called Staan.AI")
	}
	if len(resp2.Sources) == 0 {
		t.Fatal("cached success must include evidence sources")
	}
}

func TestIntegration_RejectionNegativeCache(t *testing.T) {
	fixtures := []struct {
		name   string
		url    string
		status int
		body   string
		reason string
	}{
		{"paywall", "https://paywall.example.com/a", 200, `<html><body>Subscription required to continue reading this article. Subscribe now for full access.</body></html>`, analysis.ReasonPaywall},
		{"unavailable", "https://down.example.com/a", 404, `not found`, analysis.ReasonUnavailable},
		{"unprocessable", "https://empty.example.com/a", 200, ``, analysis.ReasonUnprocessable},
		{"not_an_article", "https://login.example.com/a", 200, `<html><head><title>Login</title></head><body>` + strings.Repeat("sign in ", 40) + `</body></html>`, analysis.ReasonNotAnArticle},
	}
	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			h.fetcher.setDoc(fx.url, fx.status, "text/html", fx.body)

			resp, code := h.submit(ctx, fx.url)
			if code != 202 {
				t.Fatalf("submit: code=%d, want 202", code)
			}
			done := h.runNextJob(ctx)
			if done.Status != "rejected" {
				t.Fatalf("status = %q, want rejected", done.Status)
			}
			if done.RejectionReason == nil || *done.RejectionReason != fx.reason {
				t.Fatalf("reason = %v, want %q", done.RejectionReason, fx.reason)
			}
			// Every rejection carries a safe technical detail of the signal.
			if done.RejectionDetail == nil || *done.RejectionDetail == "" {
				t.Fatal("rejected analysis must carry a technical detail")
			}
			// Rejected attempts must not carry scores.
			if done.Category != nil || done.MisinformationLevel != nil ||
				done.ManipulationLevel != nil || done.BiasValue != nil {
				t.Fatal("rejected analysis must not have category or scores")
			}
			if done.AttemptedAt == nil || done.AttemptedAt.Second() != 0 {
				t.Fatalf("attempted_at must be minute-precision: %v", done.AttemptedAt)
			}
			// Mistral must never be called for rejected pages.
			if h.llm.Calls != 0 {
				t.Fatal("Mistral called for a rejected page")
			}

			// Negative cache: resubmission returns the stored rejection with
			// zero target, search, reputation, and Mistral calls.
			fetchCalls := h.fetcher.totalCalls()
			repCalls := h.reputation.Calls
			searchCalls := h.search.Calls
			resp2, code2 := h.submit(ctx, fx.url)
			if code2 != 200 || resp2.Status != "cached_rejection" {
				t.Fatalf("resubmit: code=%d status=%q, want 200 cached_rejection", code2, resp2.Status)
			}
			if resp2.RejectionReason == nil || *resp2.RejectionReason != fx.reason {
				t.Fatalf("cached reason = %v, want %q", resp2.RejectionReason, fx.reason)
			}
			if resp2.RejectionDetail == nil || *resp2.RejectionDetail != *done.RejectionDetail {
				t.Fatalf("cached detail = %v, want %q", resp2.RejectionDetail, *done.RejectionDetail)
			}
			if resp2.AttemptedAt == nil || *resp2.AttemptedAt != analysis.FormatRFC3339UTC(*done.AttemptedAt) {
				t.Fatal("cached rejection must show the original attempt time")
			}
			if resp2.RescanAvailableAt == "" {
				t.Fatal("cached rejection must include rescan_available_at")
			}
			if h.fetcher.totalCalls() != fetchCalls || h.reputation.Calls != repCalls ||
				h.search.Calls != searchCalls || h.llm.Calls != 0 {
				t.Fatal("negative-cache hit performed external calls")
			}
			_ = resp
		})
	}
}

func TestIntegration_InfrastructureFailureNotNegativeCached(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/2"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.programEvidence(3)     // enough read sources to pass the evidence gate and reach the LLM
	h.llm.Mode = "malformed" // provider keeps returning garbage

	resp, code := h.submit(ctx, url)
	if code != 202 {
		t.Fatalf("submit: code=%d", code)
	}
	done := h.runNextJob(ctx)
	if done.Status != "failed" {
		t.Fatalf("status = %q, want failed (infrastructure, not URL rejection)", done.Status)
	}

	// No negative-cache entry may exist for infrastructure failures.
	if _, err := storage.GetActiveRejectionByHash(ctx, h.db, done.CanonicalURLHash); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("infrastructure failure must not create a negative-cache entry")
	}

	// Resubmission re-enqueues (may be retried), it does not return a rejection.
	h.llm.Mode = "ok"
	resp2, code2 := h.submit(ctx, url)
	if code2 != 202 {
		t.Fatalf("resubmit after failure: code=%d status=%q, want 202 re-enqueued", code2, resp2.Status)
	}
	_ = resp
}

func TestIntegration_RescanCooldownEnforcement(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/3"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.programEvidence(3)

	resp, _ := h.submit(ctx, url)
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("status = %q", done.Status)
	}
	analysisID := resp.AnalysisID
	availableAt := analysis.RescanAvailableAt(*done.ScannedAt)

	// 1. Rescan immediately before the boundary: rejected, zero external calls.
	h.clock.Set(availableAt.Add(-time.Nanosecond))
	fetchCalls := h.fetcher.totalCalls()
	llmCalls := h.llm.Calls
	respEarly, codeEarly, errEarly := h.service.Reanalyze(ctx, analysisID, testCaller("sub"))
	if codeEarly != 425 {
		t.Fatalf("early rescan: code=%d, want 425 (err=%v)", codeEarly, errEarly)
	}
	if respEarly == nil || respEarly.RescanAvailableAt != analysis.FormatRFC3339UTC(availableAt) {
		t.Fatalf("early rescan must return rescan_available_at=%v, got %+v", availableAt, respEarly)
	}
	if h.fetcher.totalCalls() != fetchCalls || h.llm.Calls != llmCalls {
		t.Fatal("early rescan performed external calls")
	}

	// 2. Ordinary resubmission before AND after cooldown returns the cache and
	// never resets the timer or starts an automatic scan.
	h.clock.Set(availableAt.Add(24 * time.Hour)) // well past cooldown
	respCached, codeCached := h.submit(ctx, url)
	if codeCached != 200 || respCached.Status != "cached_success" {
		t.Fatalf("ordinary resubmission after cooldown: code=%d status=%q, want cached_success (no automatic scan)", codeCached, respCached.Status)
	}
	if h.fetcher.totalCalls() != fetchCalls {
		t.Fatal("ordinary resubmission after cooldown triggered a scan")
	}

	// 3. Rescan exactly at the boundary: accepted, enqueues exactly one job.
	h.clock.Set(availableAt)
	respAt, codeAt, errAt := h.service.Reanalyze(ctx, analysisID, testCaller("sub"))
	if errAt != nil || codeAt != 202 {
		t.Fatalf("boundary rescan: code=%d err=%v, want 202", codeAt, errAt)
	}
	if respAt.AnalysisID == analysisID {
		t.Fatal("rescan must create a NEW analysis, not reuse the old one")
	}

	// 4. Repeated clicks attach to the same job (deduplication).
	respAgain, codeAgain, _ := h.service.Reanalyze(ctx, analysisID, testCaller("sub2"))
	if codeAgain != 202 || respAgain.AnalysisID != respAt.AnalysisID {
		t.Fatalf("repeated rescan click must attach to the same job: %q vs %q", respAgain.AnalysisID, respAt.AnalysisID)
	}

	// 5. Run the rescan: new scan timestamp, new cooldown, history preserved.
	h.clock.Set(availableAt.Add(time.Hour))
	done2 := h.runNextJob(ctx)
	if done2.Status != "succeeded" {
		t.Fatalf("rescan status = %q", done2.Status)
	}
	if done2.RescanOf == nil || *done2.RescanOf != analysisID {
		t.Fatal("rescan must link to the earlier attempt (rescan_of)")
	}
	if !done2.ScannedAt.After(*done.ScannedAt) {
		t.Fatal("new scan must have a later scanned_at")
	}
	// Old analysis row preserved.
	old, err := storage.GetAnalysis(ctx, h.db, analysisID)
	if err != nil || old.Status != "succeeded" {
		t.Fatal("earlier scan must be preserved as history")
	}
}

func TestIntegration_RescanSupersedesRejectionPreservingHistory(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://paywall.example.com/article/9"
	h.fetcher.setDoc(url, 200, "text/html", `<html><body>paywall: subscription required</body></html>`)

	resp, _ := h.submit(ctx, url)
	done := h.runNextJob(ctx)
	if done.Status != "rejected" {
		t.Fatalf("status = %q, want rejected", done.Status)
	}
	availableAt := analysis.RescanAvailableAt(*done.AttemptedAt)

	// Before cooldown: rescan rejected.
	h.clock.Set(availableAt.Add(-time.Minute))
	if _, code, _ := h.service.Reanalyze(ctx, resp.AnalysisID, testCaller("sub")); code != 425 {
		t.Fatalf("early rescan of rejection: code=%d, want 425", code)
	}

	// At cooldown: eligible. The page now loads fine (paywall removed).
	h.clock.Set(availableAt)
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.programEvidence(3)
	_, code2, err2 := h.service.Reanalyze(ctx, resp.AnalysisID, testCaller("sub"))
	if err2 != nil || code2 != 202 {
		t.Fatalf("eligible rescan: code=%d err=%v", code2, err2)
	}

	// The old rejection is superseded but preserved.
	var supersededAt *time.Time
	err := h.db.QueryRowContext(ctx,
		`SELECT superseded_at FROM url_rejections WHERE analysis_id = $1`, resp.AnalysisID).Scan(&supersededAt)
	if err != nil {
		t.Fatalf("rejection history row must be preserved: %v", err)
	}
	if supersededAt == nil {
		t.Fatal("old rejection must be marked superseded, not deleted")
	}

	done2 := h.runNextJob(ctx)
	if done2.Status != "succeeded" {
		t.Fatalf("rescan status = %q, want succeeded", done2.Status)
	}
	// New success starts a new cooldown.
	if got := analysis.RescanAvailableAt(*done2.ScannedAt); !got.After(availableAt) {
		t.Fatal("new success must start a new 14-day cooldown")
	}
}

func TestIntegration_ConcurrentSubmissionsOneJob(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/concurrent"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)

	const n = 8
	ids := make([]string, n)
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, code, err := h.service.Submit(ctx, url, testCaller(fmt.Sprintf("sub-%d", i)))
			if err != nil {
				t.Errorf("submit %d: %v", i, err)
				return
			}
			ids[i] = resp.AnalysisID
			codes[i] = code
		}(i)
	}
	wg.Wait()

	first := ids[0]
	for i := 1; i < n; i++ {
		if ids[i] != first {
			t.Fatalf("concurrent submissions created multiple jobs: %q vs %q", ids[i], first)
		}
	}
	for i, c := range codes {
		if c != 202 {
			t.Fatalf("submission %d: code=%d, want 202", i, c)
		}
	}
	// Exactly one queued row for the URL hash.
	var count int
	if err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM analyses WHERE status IN ('queued','running')`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("active jobs = %d, want exactly 1", count)
	}
}

func TestIntegration_DeniedDomainZeroCalls(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/denied"

	// Pre-deny the domain (consent refusal recorded earlier).
	domain, err := storage.GetOrCreateDomain(ctx, h.db, "news.example.com", "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.SetDomainConsent(ctx, h.db, domain.ID, "denied", "robots_refusal", 1); err != nil {
		t.Fatal(err)
	}

	resp, code := h.submit(ctx, url)
	if code != 200 || resp.Status != "blocked" {
		t.Fatalf("denied domain submit: code=%d status=%q, want 200 blocked", code, resp.Status)
	}
	if h.fetcher.totalCalls() != 0 || h.llm.Calls != 0 || h.reputation.Calls != 0 || h.search.Calls != 0 {
		t.Fatal("denied domain triggered external calls")
	}
}

func TestIntegration_ReputationUnknownProceedsWithWarning(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://unknown-host.example.com/a"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.programEvidence(3)
	// Block-only-malicious policy (PLAN.md §5.2): absent data is unknown,
	// not safe — but unknown proceeds with a warning; only malicious blocks.
	h.reputation.ForceVerdict = reputation.VerdictUnknown

	resp, _ := h.submit(ctx, url)
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("unknown reputation must proceed with a warning: status=%q", done.Status)
	}
	if h.fetcher.totalCalls() == 0 {
		t.Fatal("unknown reputation should have fetched the target")
	}
	_ = resp
}

func TestIntegration_ReputationLookupErrorProceedsWithWarning(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://error-host.example.com/a"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.programEvidence(3)
	// Provider errors (rate limits, outages) map to unknown, which proceeds
	// with a warning under the block-only-malicious policy.
	h.reputation.Err = errors.New("urlscan: transient HTTP 429")

	resp, _ := h.submit(ctx, url)
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("lookup error must proceed with a warning: status=%q", done.Status)
	}
	if h.fetcher.totalCalls() == 0 {
		t.Fatal("lookup error should have fetched the target")
	}
	_ = resp
}

func TestIntegration_ReputationUnsafeBlocks(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://unsafe-host.example.com/a"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.reputation.ForceVerdict = reputation.VerdictUnsafe

	resp, _ := h.submit(ctx, url)
	done := h.runNextJob(ctx)
	if done.Status != "blocked" {
		t.Fatalf("malicious verdict must block: status=%q, want blocked", done.Status)
	}
	if h.fetcher.totalCalls() != 0 {
		t.Fatal("malicious verdict must block before any target fetch")
	}
	if h.llm.Calls != 0 {
		t.Fatal("blocked analysis must not call Mistral")
	}
	_ = resp
}

func TestIntegration_SourceCapEnforcedInPipeline(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/cap"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	// Program 150 evidence sources; only 99 fetches allowed (article is source 1).
	// Each source needs distinct body text so content-dedup does not collapse them.
	h.search.Count = 150
	for i := 0; i < 150; i++ {
		body := fmt.Sprintf(`<html><head><title>Evidence %d</title></head><body><article>%s</article></body></html>`,
			i, strings.Repeat(fmt.Sprintf("Unique evidence report number %d with verified facts. ", i), 12))
		h.fetcher.setDoc(fmt.Sprintf("https://evidence-%d.example.org/article/%d", i, i), 200, "text/html", body)
	}

	resp, _ := h.submit(ctx, url)
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("status = %q", done.Status)
	}

	// Sources stored for the analysis must not exceed the cap.
	sources, err := storage.GetSourcesByAnalysis(ctx, h.db, done.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) > analysis.MaxSourcesPerAnalysis {
		t.Fatalf("stored sources = %d, exceeds cap %d", len(sources), analysis.MaxSourcesPerAnalysis)
	}
	// With 150 distinct sources available the cap must actually be reached,
	// proving the limit (not content-dedup) is what bounds the count.
	if len(sources) != analysis.MaxSourcesPerAnalysis {
		t.Fatalf("stored sources = %d, want exactly the cap %d", len(sources), analysis.MaxSourcesPerAnalysis)
	}
	// Source 101 (evidence-99, since article is position 0) must never be fetched.
	if c := h.fetcher.callCount("https://evidence-99.example.org/article/99"); c != 0 {
		t.Fatalf("source beyond the cap was fetched %d times", c)
	}
	// The evidence bundle sent to Mistral must respect the cap too.
	if n := len(h.llm.LastBundle.Sources); n > analysis.MaxSourcesPerAnalysis-1 {
		t.Fatalf("bundle sources = %d, exceeds cap minus article", n)
	}
	_ = resp
}

func TestIntegration_WorkerRestartRecoversStaleJob(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/restart"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.programEvidence(3)

	resp, _ := h.submit(ctx, url)
	// Claim but never finish (simulated crash).
	a, err := h.queue.Claim(ctx, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != resp.AnalysisID {
		t.Fatal("claimed wrong job")
	}

	// Worker restarts after the lease expires: job is requeued, not lost.
	h.clock.Advance(queue.LeaseDuration + time.Minute)
	n, err := h.queue.RecoverStale(ctx, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("recovered = %d, want 1", n)
	}
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("recovered job status = %q", done.Status)
	}
	if done.ID != resp.AnalysisID {
		t.Fatal("recovered job must be the same analysis, not a duplicate")
	}
}

func TestIntegration_EventsSequenced(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/events"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.programEvidence(3)

	resp, _ := h.submit(ctx, url)
	h.runNextJob(ctx)

	events, err := storage.GetEventsAfter(ctx, h.db, resp.AnalysisID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatal("expected progress events")
	}
	for i, e := range events {
		if e.Sequence != i+1 {
			t.Fatalf("event sequence not monotonic: event %d has sequence %d", i, e.Sequence)
		}
	}
	last := events[len(events)-1]
	if !strings.Contains(string(last.Payload), "completed") && last.EventType != "progress" {
		t.Logf("last event: type=%s payload=%s", last.EventType, last.Payload)
	}
	// Reconnect snapshot: events after sequence N.
	later, err := storage.GetEventsAfter(ctx, h.db, resp.AnalysisID, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range later {
		if e.Sequence <= 2 {
			t.Fatal("snapshot must only return events after the given sequence")
		}
	}
}

func TestIntegration_SourceProgressAnnouncesCurrentDomain(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/progress"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	for i := 0; i < 3; i++ {
		body := fmt.Sprintf(`<html><head><title>Ev%d</title></head><body><article>%s</article></body></html>`,
			i, strings.Repeat(fmt.Sprintf("Unique evidence number %d with verified facts. ", i), 12))
		h.fetcher.setDoc(fmt.Sprintf("https://evidence-%d.example.org/article/%d", i, i), 200, "text/html", body)
	}
	h.search.Count = 3

	resp, _ := h.submit(ctx, url)
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("status = %q", done.Status)
	}

	events, err := storage.GetEventsAfter(ctx, h.db, resp.AnalysisID, 0)
	if err != nil {
		t.Fatal(err)
	}
	type sourceEvent struct {
		completed int
		host      string
	}
	var sourceEvents []sourceEvent
	for _, e := range events {
		var p struct {
			Phase            string `json:"phase"`
			CompletedSources *int   `json:"completed_sources"`
			CurrentSource    *struct {
				Host string `json:"host"`
			} `json:"current_source"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatalf("event %d payload: %v", e.Sequence, err)
		}
		if p.Phase != "analyzing_sources" || p.CurrentSource == nil {
			continue
		}
		completed := -1
		if p.CompletedSources != nil {
			completed = *p.CompletedSources
		}
		sourceEvents = append(sourceEvents, sourceEvent{completed: completed, host: p.CurrentSource.Host})
	}
	if len(sourceEvents) == 0 {
		t.Fatal("expected analyzing_sources events carrying current_source")
	}
	// The domain must be announced BEFORE the first fetch completes: the first
	// event carrying a current_source reports zero completed sources.
	if sourceEvents[0].completed != 0 {
		t.Fatalf("first current_source event completed_sources = %d, want 0 (domain announced before fetching)", sourceEvents[0].completed)
	}
	// Each source under analysis is announced by its own domain, so the UI can
	// show the domain currently being analysed rather than a stale one.
	hosts := map[string]bool{}
	for _, se := range sourceEvents {
		hosts[se.host] = true
	}
	if len(hosts) < 2 {
		t.Fatalf("distinct announced hosts = %d, want at least 2 (per-source announcement)", len(hosts))
	}
}

func TestIntegration_RerunDoesNotDuplicateSources(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/rerun"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	for i := 0; i < 3; i++ {
		body := fmt.Sprintf(`<html><head><title>Ev%d</title></head><body><article>%s</article></body></html>`,
			i, strings.Repeat(fmt.Sprintf("Unique evidence number %d with verified facts. ", i), 12))
		h.fetcher.setDoc(fmt.Sprintf("https://evidence-%d.example.org/article/%d", i, i), 200, "text/html", body)
	}
	h.search.Count = 3

	h.submit(ctx, url)
	first := h.runNextJob(ctx)
	if first.Status != "succeeded" {
		t.Fatalf("first run status = %q", first.Status)
	}
	load := func() []storage.AnalysisSource {
		s, err := storage.GetSourcesByAnalysis(ctx, h.db, first.ID)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	src1 := load()
	if len(src1) == 0 {
		t.Fatal("expected sources after first run")
	}

	// Simulate crash/lease recovery: requeue the same analysis row and re-run.
	if _, err := h.db.ExecContext(ctx,
		`UPDATE analyses SET status='queued', locked_at=NULL, lock_expires_at=NULL, available_at=$2 WHERE id=$1`,
		first.ID, h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	second := h.runNextJob(ctx)
	if second.ID != first.ID {
		t.Fatal("re-run must reuse the same analysis row")
	}
	src2 := load()

	if len(src2) != len(src1) {
		t.Fatalf("sources after re-run = %d, want %d (re-run duplicated evidence)", len(src2), len(src1))
	}
	seen := map[string]int{}
	for _, s := range src2 {
		seen[s.CanonicalURLHash]++
	}
	for hash, n := range seen {
		if n > 1 {
			t.Fatalf("canonical hash %s appears %d times after re-run", hash, n)
		}
	}
}

func TestIntegration_ContentDedupSkipsMirrors(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/dedup"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	// evidence-0 mirrors the submitted article (identical body) at another URL.
	h.fetcher.setDoc("https://evidence-0.example.org/article/0", 200, "text/html", articleBody)
	// evidence-1 and evidence-2 serve identical body text at different URLs.
	dupBody := `<html><head><title>Alpha</title></head><body><article>` +
		strings.Repeat("Distinct alpha reporting with verified facts and context. ", 12) +
		`</article></body></html>`
	h.fetcher.setDoc("https://evidence-1.example.org/article/1", 200, "text/html", dupBody)
	h.fetcher.setDoc("https://evidence-2.example.org/article/2", 200, "text/html", dupBody)
	// evidence-3 is genuinely distinct.
	h.fetcher.setDoc("https://evidence-3.example.org/article/3", 200, "text/html",
		`<html><head><title>Beta</title></head><body><article>`+
			strings.Repeat("Distinct beta reporting with verified facts and context. ", 12)+
			`</article></body></html>`)
	// evidence-4 is a third distinct body so the read-source minimum is met.
	h.fetcher.setDoc("https://evidence-4.example.org/article/4", 200, "text/html",
		`<html><head><title>Gamma</title></head><body><article>`+
			strings.Repeat("Distinct gamma reporting with verified facts and context. ", 12)+
			`</article></body></html>`)
	h.search.Count = 5

	h.submit(ctx, url)
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("status = %q", done.Status)
	}
	sources, err := storage.GetSourcesByAnalysis(ctx, h.db, done.ID)
	if err != nil {
		t.Fatal(err)
	}
	// No two fetched sources may share a content hash: mirrors of the article
	// and duplicate-body sources must be dropped, not counted as corroboration.
	seen := map[string]string{}
	for _, s := range sources {
		if s.FetchStatus != "fetched" || s.ContentHash == nil {
			continue
		}
		if prev, ok := seen[*s.ContentHash]; ok {
			t.Fatalf("duplicate content hash at %q and %q", prev, s.CanonicalURL)
		}
		seen[*s.ContentHash] = s.CanonicalURL
	}
	// article + evidence-1 + evidence-3 + evidence-4 are distinct; evidence-0
	// (mirror) and evidence-2 (duplicate of evidence-1) are dropped.
	if len(seen) != 4 {
		t.Fatalf("distinct fetched sources = %d, want 4 (article + 3 unique)", len(seen))
	}
}

func TestIntegration_PublisherResearchCachedPerDomain(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url1 := "https://news.example.com/article/pub1"
	url2 := "https://news.example.com/article/pub2" // same domain, different article
	h.fetcher.setDoc(url1, 200, "text/html", articleBody)
	h.fetcher.setDoc(url2, 200, "text/html", articleBody)
	h.programEvidence(3)

	// First analysis on the domain researches the publisher exactly once.
	h.submit(ctx, url1)
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("status = %q", done.Status)
	}
	if h.publisher.Calls != 1 {
		t.Fatalf("publisher research calls = %d, want 1 after first analysis", h.publisher.Calls)
	}

	// The full grounded result is persisted on the domain row.
	dom, err := storage.GetDomainByHost(ctx, h.db, "news.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if dom.PublisherCheckedAt == nil {
		t.Fatal("publisher_checked_at not set after research")
	}
	if dom.PublisherDescription == "" {
		t.Fatal("publisher description not persisted")
	}
	if dom.PublisherLeaning != "center" {
		t.Fatalf("publisher leaning = %q, want center", dom.PublisherLeaning)
	}

	// The response exposes the description and leaning.
	resp, _, err := h.service.GetAnalysis(ctx, done.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resp.PublisherDescription == "" || resp.PublisherLeaning != "center" {
		t.Fatalf("response publisher fields missing: desc=%q leaning=%q",
			resp.PublisherDescription, resp.PublisherLeaning)
	}

	// A second analysis on the SAME domain reuses the cached research.
	h.submit(ctx, url2)
	done2 := h.runNextJob(ctx)
	if done2.Status != "succeeded" {
		t.Fatalf("second status = %q", done2.Status)
	}
	if h.publisher.Calls != 1 {
		t.Fatalf("publisher re-researched on same domain: calls = %d, want 1", h.publisher.Calls)
	}
}

// TestIntegration_InsufficientEvidenceGate exercises the production default
// minimum (pipeline field unset → analysis.MinReadSourcesForVerdict): too few
// read sources rejects as insufficient_evidence and is negative-cached, while
// enough read sources succeeds.
func TestIntegration_InsufficientEvidenceGate(t *testing.T) {
	t.Run("too few read sources rejects", func(t *testing.T) {
		h := newHarness(t)
		h.pipeline.MinReadSources = 0 // production default: MinReadSourcesForVerdict
		ctx := context.Background()
		url := "https://news.example.com/article/gate-few"
		h.fetcher.setDoc(url, 200, "text/html", articleBody)
		h.programEvidence(3) // far below the production minimum

		_, _ = h.submit(ctx, url)
		done := h.runNextJob(ctx)
		if done.Status != "rejected" {
			t.Fatalf("status = %q, want rejected", done.Status)
		}
		if done.RejectionReason == nil || *done.RejectionReason != analysis.ReasonInsufficientEvidence {
			t.Fatalf("reason = %v, want %q", done.RejectionReason, analysis.ReasonInsufficientEvidence)
		}
		wantDetail := fmt.Sprintf("read 3 independent sources, minimum %d required", analysis.MinReadSourcesForVerdict)
		if done.RejectionDetail == nil || *done.RejectionDetail != wantDetail {
			t.Fatalf("detail = %v, want %q", done.RejectionDetail, wantDetail)
		}
		if h.llm.Calls != 0 {
			t.Fatal("Mistral must not be called when evidence is insufficient")
		}
		// Negative-cached: resubmission returns the stored rejection.
		resp2, code2 := h.submit(ctx, url)
		if code2 != 200 || resp2.Status != "cached_rejection" {
			t.Fatalf("resubmit: code=%d status=%q, want 200 cached_rejection", code2, resp2.Status)
		}
		if resp2.RejectionReason == nil || *resp2.RejectionReason != analysis.ReasonInsufficientEvidence {
			t.Fatalf("cached reason = %v", resp2.RejectionReason)
		}
	})

	t.Run("enough read sources succeeds", func(t *testing.T) {
		h := newHarness(t)
		h.pipeline.MinReadSources = 0 // production default
		ctx := context.Background()
		url := "https://news.example.com/article/gate-enough"
		h.fetcher.setDoc(url, 200, "text/html", articleBody)
		h.programEvidence(analysis.MinReadSourcesForVerdict) // exactly the minimum

		_, _ = h.submit(ctx, url)
		done := h.runNextJob(ctx)
		if done.Status != "succeeded" {
			t.Fatalf("status = %q, want succeeded (detail=%v)", done.Status, done.RejectionDetail)
		}
	})
}

func TestIntegration_PublisherFavicon(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	url := "https://news.example.com/article/favicon"
	h.fetcher.setDoc(url, 200, "text/html", articleBody)
	h.programEvidence(3)
	h.submit(ctx, url)
	done := h.runNextJob(ctx)
	if done.Status != "succeeded" {
		t.Fatalf("status = %q", done.Status)
	}

	svc := favicon.NewService(h.fetcher, h.fetcher, favicon.StorageAllowlist{DB: h.db}, h.clock, slog.Default())

	// Known domain but no icon programmed yet: not found, and the failure
	// is cached for the negative TTL.
	res, err := svc.Get(ctx, "news.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if res.Found {
		t.Fatal("expected not found before an icon exists")
	}

	// Program the conventional icon location; after the negative TTL
	// expires it resolves and is served.
	h.fetcher.setDoc("https://news.example.com/favicon.ico", 200, "image/x-icon", "ICONDATA")
	h.clock.Advance(favicon.NegativeTTL + time.Minute)
	res, err = svc.Get(ctx, "news.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || res.ContentType != "image/x-icon" || string(res.Body) != "ICONDATA" {
		t.Fatalf("unexpected icon result: found=%v type=%q", res.Found, res.ContentType)
	}

	// Unknown domain: not found and no target fetch at all.
	before := h.fetcher.totalCalls()
	res, err = svc.Get(ctx, "unknown.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if res.Found {
		t.Fatal("unknown domain must not be served")
	}
	if h.fetcher.totalCalls() != before {
		t.Fatal("unknown domain must not trigger target fetches")
	}

	// Consent-denied domain: known but blacklisted, so not served even
	// after the positive cache entry expires.
	if _, err := h.db.ExecContext(ctx, `UPDATE domains SET consent_state='denied' WHERE canonical_host='news.example.com'`); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(favicon.PositiveTTL + time.Minute)
	res, err = svc.Get(ctx, "news.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if res.Found {
		t.Fatal("consent-denied domain must not be served")
	}
}
