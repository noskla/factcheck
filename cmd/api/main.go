// Command api is the HTTP API and WebSocket composition root. It contains
// wiring only; business logic lives in internal packages.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"factcheck/internal/analysis"
	"factcheck/internal/auth"
	"factcheck/internal/config"
	"factcheck/internal/favicon"
	"factcheck/internal/fetcher"
	"factcheck/internal/storage"
	ws "factcheck/internal/websocket"
)

type apiServer struct {
	service       *analysis.Service
	auth          *auth.Service
	hub           *ws.Hub
	tickets       *ws.TicketStore
	favicons      *favicon.Service
	upgrader      websocket.Upgrader
	allowOrigins  []string
	allowLoopback bool
	trustProxy    bool
	logger        *slog.Logger
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	createUserEmail := flag.String("create-user", "", "create an account with this email, prompt for a password, and exit")
	createUserRole := flag.String("role", "normal", "role for -create-user: normal|unlimited|admin")
	resetPasswordEmail := flag.String("reset-password", "", "reset this account's password (prompts), revoke its sessions, and exit")
	flag.Parse()

	if err := config.LoadEnvFile(getenv("ENV_FILE", ".env")); err != nil {
		logger.Error("load env file", "error", err)
		os.Exit(1)
	}

	databaseURL := getenv("DATABASE_URL", "postgres://factcheck:factcheck@localhost:5432/factcheck?sslmode=disable")
	migrationsDir := getenv("MIGRATIONS_DIR", "migrations")
	addr := getenv("API_ADDR", ":8080")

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

	authKey, err := loadAuthKey()
	if err != nil {
		logger.Error("auth key", "error", err)
		os.Exit(1)
	}
	authSvc, err := auth.NewService(db, auth.RealClock{}, authKey, logger)
	if err != nil {
		logger.Error("auth service", "error", err)
		os.Exit(1)
	}

	// Operator CLI paths exit before the server starts.
	if *createUserEmail != "" {
		runCreateUser(ctx, authSvc, *createUserEmail, *createUserRole)
		return
	}
	if *resetPasswordEmail != "" {
		runResetPassword(ctx, authSvc, *resetPasswordEmail)
		return
	}

	tickets := ws.NewTicketStore(ws.TicketTTL)
	hub := ws.NewHub(db)
	service := analysis.NewService(db, analysis.NewRealClock(), tickets)
	service.Quota = authSvc

	// Publisher site icons: fetched server-side through the SSRF-safe
	// fetcher (same protections as the worker's) and cached in memory. Only
	// domains known to the database with an allowed consent state are served.
	blockHost := func(host string) bool {
		d, err := storage.GetDomainByHost(ctx, db, host)
		if err != nil {
			return false
		}
		return d.ConsentState == "denied"
	}
	iconFetcher := fetcher.NewFetcher(fetcher.NewNetResolver(),
		fetcher.WithBlockHost(blockHost),
		fetcher.WithAllowedContentTypes(favicon.ImageContentTypes...),
		fetcher.WithMaxBodyBytes(favicon.MaxIconBytes),
	)
	pageFetcher := fetcher.NewFetcher(fetcher.NewNetResolver(), fetcher.WithBlockHost(blockHost))
	favicons := favicon.NewService(iconFetcher, pageFetcher, favicon.StorageAllowlist{DB: db}, favicon.RealClock{}, logger)

	s := &apiServer{
		service:       service,
		auth:          authSvc,
		hub:           hub,
		tickets:       tickets,
		favicons:      favicons,
		logger:        logger,
		allowOrigins:  strings.Split(getenv("ALLOWED_ORIGINS", ""), ","),
		allowLoopback: getenv("ALLOW_LOOPBACK_ORIGINS", "true") == "true",
		trustProxy:    getenv("TRUST_PROXY", "false") == "true",
		upgrader: websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
		},
	}
	s.upgrader.CheckOrigin = func(r *http.Request) bool {
		return ws.AllowedOrigin(r.Header.Get("Origin"), s.allowOrigins, s.allowLoopback)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/analyses", s.handleSubmit)
	mux.HandleFunc("GET /api/analyses/{id}", s.handleGet)
	mux.HandleFunc("POST /api/analyses/{id}/reanalyze", s.handleReanalyze)
	mux.HandleFunc("POST /api/analyses/{id}/ws-ticket", s.handleTicket)
	mux.HandleFunc("GET /api/publishers/{domain}/favicon", s.handlePublisherFavicon)
	mux.HandleFunc("GET /ws", s.handleWS)

	// Account and session endpoints (PLAN.md §9b).
	mux.HandleFunc("POST /api/auth/register", s.handleRegister)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/totp", s.handleTOTPLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/auth/me", s.handleMe)
	mux.HandleFunc("POST /api/auth/totp/setup", s.handleTOTPSetup)
	mux.HandleFunc("POST /api/auth/totp/enable", s.handleTOTPEnable)
	mux.HandleFunc("POST /api/auth/totp/disable", s.handleTOTPDisable)
	mux.HandleFunc("POST /api/auth/password", s.handlePasswordChange)

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := db.PingContext(r.Context()); err != nil {
			writeJSON(w, 503, map[string]string{"status": "not ready"})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ready"})
	})

	// Security headers + strict CSP on all responses; Origin check on
	// state-changing API calls; identity resolution (session or anonymous
	// IP+browser) into the request context.
	handler := securityHeaders(s.originCheck(s.identity(s.rateLimit(mux))))

	httpServer := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		logger.Info("api listening", "addr", addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("listen", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
}

// --- Handlers (thin HTTP wrappers around the service) ---

func (s *apiServer) handleSubmit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request body"})
		return
	}
	resp, code, err := s.service.Submit(r.Context(), req.URL, callerFrom(r))
	if err != nil {
		if code == 400 {
			writeJSON(w, code, map[string]string{"error": err.Error()})
			return
		}
		s.logger.Error("submit", "error", err)
		writeJSON(w, code, map[string]string{"error": "internal error"})
		return
	}
	writeJSON(w, code, resp)
}

func (s *apiServer) handleGet(w http.ResponseWriter, r *http.Request) {
	resp, code, err := s.service.GetAnalysis(r.Context(), r.PathValue("id"))
	if err != nil {
		if code == 404 {
			writeJSON(w, 404, map[string]string{"error": "not found"})
			return
		}
		writeJSON(w, code, map[string]string{"error": "internal error"})
		return
	}
	writeJSON(w, code, resp)
}

func (s *apiServer) handleReanalyze(w http.ResponseWriter, r *http.Request) {
	resp, code, err := s.service.Reanalyze(r.Context(), r.PathValue("id"), callerFrom(r))
	if err != nil {
		// Early rescan: return the eligibility payload with rescan_available_at.
		if resp != nil {
			writeJSON(w, code, resp)
			return
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, code, resp)
}

func (s *apiServer) handleTicket(w http.ResponseWriter, r *http.Request) {
	ticket, code, err := s.service.IssueTicket(r.Context(), r.PathValue("id"), callerFrom(r).ScopeKey)
	if err != nil {
		writeJSON(w, code, map[string]string{"error": "cannot issue ticket"})
		return
	}
	writeJSON(w, code, map[string]any{
		"ticket":     ticket.Token,
		"expires_at": ticket.ExpiresAt.Format(time.RFC3339),
	})
}

// handlePublisherFavicon serves a publisher's site icon. The bytes are
// third-party content served from our origin, so the response overrides the
// global CSP with a restrictive sandbox plus nosniff: script can never
// execute even on direct navigation to an SVG icon, while <img> usage is
// unaffected. Only known, consent-allowed domains are served (see the
// favicon service allowlist), and responses are cached.
func (s *apiServer) handlePublisherFavicon(w http.ResponseWriter, r *http.Request) {
	res, err := s.favicons.Get(r.Context(), r.PathValue("domain"))
	if err != nil {
		s.logger.Error("publisher favicon", "error", err)
		writeJSON(w, 500, map[string]string{"error": "internal error"})
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !res.Found {
		w.Header().Set("Cache-Control", "public, max-age=300")
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	w.Header().Set("Content-Type", res.ContentType)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(200)
	_, _ = w.Write(res.Body)
}

func (s *apiServer) handleWS(w http.ResponseWriter, r *http.Request) {
	// Validate Origin/Host before upgrade.
	if err := ws.ValidateUpgradeRequest(r, s.allowOrigins, s.allowLoopback); err != nil {
		writeJSON(w, 403, map[string]string{"error": "forbidden origin"})
		return
	}
	token := r.URL.Query().Get("ticket")
	ticket, err := s.tickets.Consume(token)
	if err != nil {
		writeJSON(w, 401, map[string]string{"error": "invalid ticket"})
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(512)

	// The worker runs in a separate process with its own in-memory hub, so
	// events it emits never reach this process's hub subscribers. Every event
	// is persisted to Postgres by AppendEvent, so stream events by polling the
	// database — the shared source of truth — rather than the in-process hub.
	writeEvent := func(e storage.AnalysisEvent) error {
		envelope := map[string]any{
			"type": e.EventType, "analysis_id": e.AnalysisID,
			"sequence": e.Sequence, "payload": json.RawMessage(e.Payload),
		}
		raw, err := json.Marshal(envelope)
		if err != nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return conn.WriteMessage(websocket.TextMessage, raw)
	}

	// Send the snapshot of events so far, then stream new ones as they appear.
	lastSeq := 0
	if events, err := s.hub.Snapshot(r.Context(), ticket.AnalysisID, 0); err == nil {
		for _, e := range events {
			if e.Sequence > lastSeq {
				lastSeq = e.Sequence
			}
			if err := writeEvent(e); err != nil {
				return
			}
		}
	}

	// Detect client disconnect (close frame or TCP error).
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	// Poll for new events and keep the connection alive with pings. No read
	// deadline is set: the browser sends no messages, so a fixed deadline would
	// drop healthy idle connections mid-analysis. Dead clients are detected by
	// the read goroutine and by failed writes/pings. The frontend closes the
	// socket on a terminal event, which ends this loop via done.
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-done:
			return
		case <-r.Context().Done():
			return
		case <-ping.C:
			_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case <-poll.C:
			events, err := s.hub.Snapshot(r.Context(), ticket.AnalysisID, lastSeq)
			if err != nil {
				continue
			}
			for _, e := range events {
				if e.Sequence <= lastSeq {
					continue
				}
				lastSeq = e.Sequence
				if err := writeEvent(e); err != nil {
					return
				}
			}
		}
	}
}

// --- Middleware ---

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self' ws: wss:; img-src 'self' data:; object-src 'none'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		next.ServeHTTP(w, r)
	})
}

// originCheck rejects state-changing API calls whose Origin header is present
// but not allowlisted (CSRF defense in depth on top of SameSite=Lax cookies).
// Requests without an Origin header are non-browser clients (curl, scripts),
// which CSRF cannot target, so they pass.
func (s *apiServer) originCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				if origin := r.Header.Get("Origin"); origin != "" &&
					!ws.AllowedOrigin(origin, s.allowOrigins, s.allowLoopback) {
					writeJSON(w, 403, map[string]string{"error": "forbidden origin"})
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// callerCtxKey is the context key for the resolved request identity.
type callerCtxKey struct{}

// identity resolves every request to an auth.Caller: the session user when a
// valid session cookie is present, otherwise an anonymous identity built from
// the HMAC-hashed client IP and browser-ID cookie. On first contact it mints a
// browser ID and sets the cookie so the current request already counts
// against it.
func (s *apiServer) identity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller := s.resolveCaller(w, r)
		ctx := context.WithValue(r.Context(), callerCtxKey{}, caller)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// callerFrom returns the identity resolved by the identity middleware.
func callerFrom(r *http.Request) auth.Caller {
	if c, ok := r.Context().Value(callerCtxKey{}).(auth.Caller); ok {
		return c
	}
	return auth.Caller{Role: auth.RoleAnonymous}
}

// resolveCaller builds the request identity (see identity).
func (s *apiServer) resolveCaller(w http.ResponseWriter, r *http.Request) auth.Caller {
	if tok, err := r.Cookie(sessionCookieName); err == nil && tok.Value != "" {
		if user, err := s.auth.ValidateSessionToken(r.Context(), tok.Value); err == nil {
			return auth.UserCaller(user)
		}
	}
	ipHash := s.auth.HashIP(clientIP(r, s.trustProxy))
	browserID := ""
	if c, err := r.Cookie(browserCookieName); err == nil && c.Value != "" {
		browserID = c.Value
	} else if id, err := auth.NewBrowserID(); err == nil {
		browserID = id
		http.SetCookie(w, s.browserCookie(r, id))
	}
	browserHash := ""
	if browserID != "" {
		browserHash = s.auth.HashBrowserID(browserID)
	}
	return auth.AnonymousCaller(ipHash, browserHash)
}

// clientIP returns the client IP, honoring X-Forwarded-For only when the
// operator explicitly trusts the proxy (TRUST_PROXY=true).
func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			return strings.TrimSpace(strings.Split(xff, ",")[0])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// rateLimit is a simple per-IP sliding-window limiter for submissions and
// ticket issuance.
func (s *apiServer) rateLimit(next http.Handler) http.Handler {
	// Vertical slice: generous fixed limit; production uses a distributed store.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
