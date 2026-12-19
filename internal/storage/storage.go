// Package storage provides PostgreSQL repositories and transaction helpers.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Open connects to PostgreSQL and returns a handle.
func Open(ctx context.Context, databaseURL string) (*sql.DB, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return db, nil
}

// Migrate applies versioned migrations from dir in lexicographic order. It
// records applied versions in a schema_migrations table so it is safe to run
// on every startup. The root migrations/ directory is the source of truth.
func Migrate(ctx context.Context, db *sql.DB, dir string) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read migrations dir: %w", err)
	}
	var ups []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".up.sql") {
			ups = append(ups, e.Name())
		}
	}
	sort.Strings(ups)
	for _, name := range ups {
		version := strings.TrimSuffix(name, ".up.sql")
		var applied bool
		err := db.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = $1)`, version).Scan(&applied)
		if err != nil {
			return fmt.Errorf("check migration %s: %w", version, err)
		}
		if applied {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("read migration %s: %w", version, err)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(content)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version) VALUES ($1)`, version); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %s: %w", version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", version, err)
		}
	}
	return nil
}

// IsUniqueViolation reports whether err is a PostgreSQL unique-constraint violation.
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return false
}

// --- Domain types shared across repositories ---

type Domain struct {
	ID                  string
	CanonicalHost       string
	RegistrableDomain   string
	ReputationVerdict   string
	ReputationScore     *int
	ReputationCheckedAt *time.Time
	ConsentState        string
	BlacklistReason     *string
	BlacklistedAt       *time.Time
	PolicyVersion       int
	PublisherLeaning    string
	// Grounded publisher-reputation research (PLAN.md §5.4): a one-sentence
	// description, its evidence source, provider, confidence, and when it was
	// last researched. Nullable until a domain is first researched.
	PublisherDescription string
	PublisherEvidenceURL string
	PublisherProvider    string
	PublisherConfidence  string
	PublisherCheckedAt   *time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

type Analysis struct {
	ID                  string
	DomainID            string
	ArticleID           *string
	CanonicalURLHash    string
	CanonicalURL        *string
	Status              string
	Attempts            int
	AvailableAt         time.Time
	LockedAt            *time.Time
	LockExpiresAt       *time.Time
	ErrorCode           *string
	ScannedAt           *time.Time
	AttemptedAt         *time.Time
	StartedAt           *time.Time
	CompletedAt         *time.Time
	Category            *string
	MisinformationLevel *int
	ManipulationLevel   *int
	BiasValue           *int
	BiasApplicable      bool
	RejectionReason     *string
	RejectionMessage    *string
	RejectionDetail     *string
	Rationale           *string
	ContentHash         *string
	EvidenceBundleHash  *string
	AnalyzerVersion     string
	RescanOf            *string
	Title               *string
	CreatedAt           time.Time
}

type URLRejection struct {
	ID                 string
	DomainID           string
	AnalysisID         string
	CanonicalURLHash   string
	CanonicalURL       *string
	ReasonCode         string
	SafeMessage        string
	Detail             *string
	DiagnosticCategory *string
	ContentHash        *string
	AttemptedAt        time.Time
	CreatedAt          time.Time
	SupersededAt       *time.Time
}

type AnalysisSource struct {
	ID               string
	AnalysisID       string
	SourceDomainID   *string
	ArticleID        *string
	CanonicalURL     string
	CanonicalURLHash string
	Position         int
	FetchStatus      string
	ContentHash      *string
	RetrievedAt      *time.Time
	UsedInDecision   bool
	EvidenceRole     string
	Excerpt          *string
}

type AnalysisEvent struct {
	ID         int64
	AnalysisID string
	Sequence   int
	EventType  string
	Payload    []byte
	CreatedAt  time.Time
}
