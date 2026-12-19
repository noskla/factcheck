// Command worker is the single-worker composition root. It analyzes one URL at
// a time. Wiring only; pipeline logic lives in internal/analysis.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"factcheck/internal/analysis"
	"factcheck/internal/config"
	"factcheck/internal/fetcher"
	"factcheck/internal/llm"
	"factcheck/internal/queue"
	"factcheck/internal/reputation"
	"factcheck/internal/search"
	"factcheck/internal/storage"
	ws "factcheck/internal/websocket"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Load .env when present (existing environment wins). Secrets are never
	// logged.
	if err := config.LoadEnvFile(getenv("ENV_FILE", ".env")); err != nil {
		logger.Error("load env file", "error", err)
		os.Exit(1)
	}

	databaseURL := getenv("DATABASE_URL", "postgres://factcheck:factcheck@localhost:5432/factcheck?sslmode=disable")
	migrationsDir := getenv("MIGRATIONS_DIR", "migrations")
	pollInterval := 500 * time.Millisecond

	db, err := storage.Open(ctx, databaseURL)
	if err != nil {
		logger.Error("open database", "error", err)
		os.Exit(1)
	}
	defer db.Close()
	if err := storage.Migrate(ctx, db, migrationsDir); err != nil {
		logger.Error("migrate", "error", err)
		os.Exit(1)
	}

	// Recover stale running jobs on startup (explicit lease expiration).
	q := queue.New(db)
	if n, err := q.RecoverStale(ctx, time.Now().UTC()); err != nil {
		logger.Error("recover stale", "error", err)
	} else if n > 0 {
		logger.Info("recovered stale jobs", "count", n)
	}

	// Provider wiring. PROVIDERS=fake (default) uses deterministic local
	// fakes; PROVIDERS=real constructs production adapters from environment
	// credentials.
	useFakes := getenv("PROVIDERS", "fake") != "real"
	var repProvider reputation.LookupProvider
	var pubProvider reputation.PublisherProvider
	var searchProvider search.Provider
	var llmProvider llm.Provider
	allowUnknownReputation := false
	if useFakes {
		repProvider = &reputation.FakeLookup{}
		pubProvider = &reputation.FakePublisher{}
		searchProvider = &search.FakeProvider{Count: 5}
		llmProvider = &llm.FakeProvider{Mode: "ok"}
		logger.Info("using fake providers (local development)")
	} else {
		var err error
		llmProvider, err = llm.NewMistralProvider(os.Getenv("MISTRAL_API_KEY"), os.Getenv("MISTRAL_MODEL"))
		if err != nil {
			logger.Error("mistral provider", "error", err)
			os.Exit(1)
		}
		searchProvider, err = search.NewStaanProvider(os.Getenv("STAAN_AI_API_KEY"), os.Getenv("STAAN_MARKET"))
		if err != nil {
			logger.Error("staan provider", "error", err)
			os.Exit(1)
		}
		if key := os.Getenv("URLSCAN_IO_API_KEY"); key != "" {
			repProvider, err = reputation.NewUrlscanProvider(key)
			if err != nil {
				logger.Error("urlscan provider", "error", err)
				os.Exit(1)
			}
			logger.Info("using urlscan.io reputation lookups")
		} else {
			// DEVELOPMENT ONLY fail-open, per explicit decision: no
			// reputation provider is configured, so unknown verdicts proceed
			// with a warning on every fetch. Never deploy this way.
			repProvider = reputation.DevFailOpenLookup{}
			allowUnknownReputation = true
			logger.Warn("SECURITY WARNING: URLSCAN_IO_API_KEY is not set; dev fail-open reputation is ENABLED. Do not use in production.")
		}
		logger.Info("using real providers (Mistral + Staan.AI)")
	}

	// SSRF-safe fetcher with the system resolver. The domain blacklist is
	// enforced inside the fetch boundary via WithBlockHost.
	blockHost := func(host string) bool {
		d, err := storage.GetDomainByHost(ctx, db, host)
		if err != nil {
			return false
		}
		return d.ConsentState == "denied"
	}
	fetcherInstance := fetcher.NewFetcher(fetcher.NewNetResolver(), fetcher.WithBlockHost(blockHost))

	if !useFakes {
		// Research publisher reputation online on a domain's first appearance,
		// grounded in fetched evidence (PLAN.md §5.4). Composes the same search,
		// fetch, and LLM providers the pipeline uses.
		pubProvider = analysis.NewResearchPublisher(searchProvider, fetcherInstance, llmProvider)
		logger.Info("publisher reputation research enabled")
	}

	hub := ws.NewHub(db)
	pipeline := &analysis.Pipeline{
		DB:                     db,
		Fetcher:                fetcherInstance,
		Reputation:             repProvider,
		Publisher:              pubProvider,
		Search:                 searchProvider,
		LLM:                    llmProvider,
		Clock:                  analysis.NewRealClock(),
		Logger:                 logger,
		MaxLLMAttempts:         3,
		AllowUnknownReputation: allowUnknownReputation,
	}

	logger.Info("worker started", "poll_interval", pollInterval)
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			logger.Info("worker stopping")
			return
		case <-ticker.C:
			now := time.Now().UTC()
			a, err := q.Claim(ctx, now)
			if errors.Is(err, queue.ErrEmpty) {
				continue
			}
			if err != nil {
				logger.Error("claim", "error", err)
				continue
			}
			logger.Info("claimed analysis", "id", a.ID, "url_hash", a.CanonicalURLHash[:12])
			if err := pipeline.Run(ctx, a, hub); err != nil {
				logger.Error("pipeline", "id", a.ID, "error", err)
			}
		}
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

var _ = net.IPv4len // keep net import for resolver wiring clarity
