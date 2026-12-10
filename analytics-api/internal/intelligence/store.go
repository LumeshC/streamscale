package intelligence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/LumeshC/streamscale/pkg/intelligence/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound means the job (or source) does not exist for this owner, or is being deleted.
var ErrNotFound = errors.New("not found")

// SourceRef is a source of a job.
type SourceRef struct {
	ID       string
	Position int
	URL      string
	Status   string
}

// Run is the latest AI run for one (source, feature).
type Run struct {
	RunID         string
	SourceID      string
	Feature       string
	Status        string
	Attempts      int
	MaxAttempts   int
	Provider      string
	Model         string
	PromptVersion string
	Output        json.RawMessage
	ErrorCode     *string
	ErrorClass    *string
	ErrorMessage  *string
	ModelCalls    int
	InputTokens   int64
	OutputTokens  int64
	DurationMS    *int64
	NextAttemptAt time.Time
	CreatedAt     time.Time
	CompletedAt   *time.Time
}

// JobAI is everything the AI status routes show for a job.
type JobAI struct {
	Options *contract.Options
	Sources []SourceRef
	Runs    []Run
}

// UsageRow is one day of one model's usage.
type UsageRow struct {
	Day          time.Time
	Provider     string
	Model        string
	Runs         int64
	Succeeded    int64
	Failed       int64
	ModelCalls   int64
	InputTokens  int64
	OutputTokens int64
}

// Store is the persistence boundary (fakes in unit tests).
type Store interface {
	// MergeOptions adds features to the job's AI options and returns the merged
	// options and the sources that already have a result (they need a request).
	MergeOptions(ctx context.Context, owner, jobID string, add contract.Options) (*contract.Options, []SourceRef, error)
	JobAI(ctx context.Context, owner, jobID, sourceID string) (*JobAI, error)
	Usage(ctx context.Context, owner string, since time.Time) ([]UsageRow, error)
}

// Postgres implements Store.
type Postgres struct{ pool *pgxpool.Pool }

// NewPostgres returns a Store over the pool.
func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

func decodeOptions(raw []byte) (*contract.Options, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var o contract.Options
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, fmt.Errorf("ai_options: %w", err)
	}
	return &o, nil
}

func (p *Postgres) MergeOptions(ctx context.Context, owner, jobID string, add contract.Options) (*contract.Options, []SourceRef, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT ai_options FROM extraction_jobs
		WHERE job_id = $1 AND owner = $2 AND status <> 'deleting' FOR UPDATE`, jobID, owner).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	cur, err := decodeOptions(raw)
	if err != nil {
		return nil, nil, err
	}
	merged := add
	if cur != nil {
		merged = cur.Merge(add)
	}
	merged.Version = contract.OptionsVersion
	b, err := json.Marshal(merged)
	if err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE extraction_jobs SET ai_options = $2, updated_at = now() WHERE job_id = $1`,
		jobID, b); err != nil {
		return nil, nil, err
	}
	// Read after the update: a source finishing concurrently is either seen here
	// or sees the new options when its extraction.processed event is handled.
	rows, err := tx.Query(ctx, `SELECT s.source_id::text, s.position, s.submitted_url, s.status
		FROM extraction_sources s JOIN extraction_results r ON r.source_id = s.source_id
		WHERE s.job_id = $1 AND s.status = 'succeeded' ORDER BY s.position`, jobID)
	if err != nil {
		return nil, nil, err
	}
	srcs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SourceRef, error) {
		var s SourceRef
		return s, r.Scan(&s.ID, &s.Position, &s.URL, &s.Status)
	})
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return &merged, srcs, nil
}

func (p *Postgres) JobAI(ctx context.Context, owner, jobID, sourceID string) (*JobAI, error) {
	var raw []byte
	err := p.pool.QueryRow(ctx, `SELECT ai_options FROM extraction_jobs
		WHERE job_id = $1 AND owner = $2 AND status <> 'deleting'`, jobID, owner).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	opts, err := decodeOptions(raw)
	if err != nil {
		return nil, err
	}
	var src any
	if sourceID != "" {
		src = sourceID
	}
	rows, err := p.pool.Query(ctx, `SELECT source_id::text, position, submitted_url, status FROM extraction_sources
		WHERE job_id = $1 AND ($2::uuid IS NULL OR source_id = $2::uuid) ORDER BY position`, jobID, src)
	if err != nil {
		return nil, err
	}
	srcs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SourceRef, error) {
		var s SourceRef
		return s, r.Scan(&s.ID, &s.Position, &s.URL, &s.Status)
	})
	if err != nil {
		return nil, err
	}
	if sourceID != "" && len(srcs) == 0 {
		return nil, ErrNotFound
	}
	// Latest run per (source, feature): a new model or prompt version is a new run.
	rows, err = p.pool.Query(ctx, `SELECT DISTINCT ON (source_id, feature)
			run_id::text, source_id::text, feature, status, attempts, max_attempts, provider, model, prompt_version,
			output, error_code, error_class, error_message, model_calls, input_tokens, output_tokens, duration_ms,
			next_attempt_at, created_at, completed_at
		FROM ai_runs WHERE job_id = $1 AND ($2::uuid IS NULL OR source_id = $2::uuid)
		ORDER BY source_id, feature, created_at DESC`, jobID, src)
	if err != nil {
		return nil, err
	}
	runs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Run, error) {
		var x Run
		var out []byte
		err := r.Scan(&x.RunID, &x.SourceID, &x.Feature, &x.Status, &x.Attempts, &x.MaxAttempts, &x.Provider, &x.Model,
			&x.PromptVersion, &out, &x.ErrorCode, &x.ErrorClass, &x.ErrorMessage, &x.ModelCalls, &x.InputTokens,
			&x.OutputTokens, &x.DurationMS, &x.NextAttemptAt, &x.CreatedAt, &x.CompletedAt)
		if len(out) > 0 {
			x.Output = out
		}
		return x, err
	})
	if err != nil {
		return nil, err
	}
	return &JobAI{Options: opts, Sources: srcs, Runs: runs}, nil
}

func (p *Postgres) Usage(ctx context.Context, owner string, since time.Time) ([]UsageRow, error) {
	var o any
	if owner != "" {
		o = owner
	}
	rows, err := p.pool.Query(ctx, `SELECT (created_at AT TIME ZONE 'UTC')::date AS day, provider, model,
			count(*), count(*) FILTER (WHERE status = 'succeeded'), count(*) FILTER (WHERE status = 'failed'),
			coalesce(sum(model_calls), 0), coalesce(sum(input_tokens), 0), coalesce(sum(output_tokens), 0)
		FROM ai_runs WHERE created_at >= $1 AND ($2::text IS NULL OR owner = $2)
		GROUP BY 1, 2, 3 ORDER BY 1 DESC, 2, 3`, since, o)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (UsageRow, error) {
		var u UsageRow
		return u, r.Scan(&u.Day, &u.Provider, &u.Model, &u.Runs, &u.Succeeded, &u.Failed, &u.ModelCalls,
			&u.InputTokens, &u.OutputTokens)
	})
}
