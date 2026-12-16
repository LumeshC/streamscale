package extraction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	intelcontract "github.com/LumeshC/streamscale/pkg/intelligence/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned when a job/source/result does not exist or is
// owned by another API key (callers map both to 404).
var ErrNotFound = errors.New("not found")

// ErrOwnerGone means the submitting user account was deleted meanwhile (Phase 10.2).
var ErrOwnerGone = errors.New("account no longer exists")

// Job is an extraction_jobs row.
type Job struct {
	ID             string
	Owner          string // principal: "user:<uuid>" or "key:<env key id>"
	APIKeyID       string // credential used to submit (audit)
	IdempotencyKey string
	RequestHash    string
	Status         string
	Profile        string
	RenderMode     string
	Options        contract.Options
	AI             *intelcontract.Options // Phase 9 AI features; nil = none
	SourceCount    int
	Succeeded      int
	Failed         int
	RequestID      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	CompletedAt    *time.Time

	// Phase 13: ReportID marks a job that reads pages for a website report. Only InsertJob uses it;
	// every query of this package leaves such jobs out of what users see.
	ReportID string
}

// Source is an extraction_sources row (plus whether a result exists).
type Source struct {
	ID               string
	JobID            string
	Position         int
	SubmittedURL     string
	NormalizedURL    string
	Status           string
	Attempts         int
	MaxAttempts      int
	SourceType       *string
	ContentType      *string
	FinalURL         *string
	LastErrorCode    *string
	LastErrorClass   *string
	LastErrorMessage *string
	NextAttemptAt    *time.Time
	CompletedAt      *time.Time
	HasResult        bool
	CreatedAt        time.Time
	UpdatedAt        time.Time

	// Phase 10: document identity and versioning.
	DocumentKey   string
	CanonicalURL  string
	ConfigVersion string
	Refresh       bool
	DocumentID    *string
	Version       *int
	ChangeKind    *string // first | changed | unchanged | reused
	ReusedFrom    *string // the source whose result this one shares
	JoinedSource  *string // the in-flight source this one waits for (status waiting)
}

// ResultRow is an extraction_results row.
type ResultRow struct {
	SourceID            string
	JobID               string
	Attempt             int
	SchemaVersion       string
	Status              string
	SourceType          string
	ContentType         string
	Profile             string
	Title               *string
	TextExcerpt         *string
	TextLength          int64
	StructuredData      json.RawMessage
	Metadata            json.RawMessage
	Warnings            json.RawMessage
	LinkCount           int
	ContentHash         string
	BytesFetched        int64
	RawObjectKey        *string // nil once the raw-file retention expired it (Phase 10.2)
	RawExpiredAt        *time.Time
	ResultObjectKey     string
	TextObjectKey       *string
	StructuredObjectKey *string
	ConnectorName       string
	ConnectorVersion    string
	ExtractedAt         time.Time
}

// Link is an extracted_links row.
type Link struct {
	URL  string  `json:"url"`
	Text *string `json:"text"`
	Rel  *string `json:"rel"`
	Kind string  `json:"kind"`
}

// JobCursor is the keyset position for listing jobs (newest first).
type JobCursor struct {
	CreatedAt time.Time `json:"c"`
	JobID     string    `json:"j"`
}

// Outgoing is one Kafka message to publish.
type Outgoing struct {
	Topic   string
	Key     string
	Value   []byte
	Headers map[string]string
}

// Store is the extraction persistence boundary (fakes in unit tests).
type Store interface {
	// CreateJob inserts a job and its sources (pending_dispatch). If the
	// (api key, idempotency key) pair exists, it returns the existing job and
	// created=false without inserting anything.
	// CreateJob stores the job and its sources. With freshness > 0, a source whose document
	// was fetched within that window reuses the result; one whose document is being
	// extracted joins that extraction (status waiting). It updates sources[i] in place.
	CreateJob(ctx context.Context, job Job, sources []Source, freshness time.Duration) (existing *Job, created bool, err error)
	MarkDispatched(ctx context.Context, sourceIDs []string, at time.Time) error
	GetJob(ctx context.Context, owner, jobID string) (*Job, []Source, error)
	ListJobs(ctx context.Context, owner string, f JobFilter, after *JobCursor, limit int) ([]Job, error)
	GetResult(ctx context.Context, owner, jobID, sourceID string) (*ResultRow, []Link, error)
	// Phase 8.
	ResultSummaries(ctx context.Context, owner, jobID string) ([]SourceSummary, error)
	// Retry returns the job and the sources it moved to pending_dispatch.
	Retry(ctx context.Context, owner, jobID string, sourceIDs []string, extraAttempts int) (*Job, []Source, error)
	RequestDelete(ctx context.Context, owner, jobID string, at time.Time) error
	Search(ctx context.Context, owner string, q SearchQuery) ([]SearchHit, error)
	Ping(ctx context.Context) error
}

// Postgres implements Store (and the sweeper operations) on the write pool.
type Postgres struct{ pool *pgxpool.Pool }

// NewPostgres wraps a read-write pool. It must only touch extraction tables.
func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

func (p *Postgres) Ping(ctx context.Context) error { return p.pool.Ping(ctx) }

// jobCols lists extraction_jobs columns, qualified with alias a (e.g. "j.").
func jobCols(a string) string {
	return fmt.Sprintf(`%[1]sjob_id::text, %[1]sowner, %[1]sapi_key_id, COALESCE(%[1]sidempotency_key,''), %[1]srequest_hash,
	%[1]sstatus, %[1]sprofile, %[1]srender_mode, %[1]soptions, %[1]ssource_count, %[1]ssucceeded_count,
	%[1]sfailed_count, COALESCE(%[1]srequest_id,''), %[1]screated_at, %[1]supdated_at, %[1]scompleted_at,
	%[1]sai_options`, a)
}

var jobColumns = jobCols("")

func scanJob(row pgx.Row) (*Job, error) {
	var j Job
	var opts, ai []byte
	if err := row.Scan(&j.ID, &j.Owner, &j.APIKeyID, &j.IdempotencyKey, &j.RequestHash, &j.Status, &j.Profile,
		&j.RenderMode, &opts, &j.SourceCount, &j.Succeeded, &j.Failed, &j.RequestID,
		&j.CreatedAt, &j.UpdatedAt, &j.CompletedAt, &ai); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(opts, &j.Options)
	var err error
	if j.AI, err = decodeAI(ai); err != nil {
		return nil, err
	}
	return &j, nil
}

// decodeAI parses extraction_jobs.ai_options (NULL = no AI). Every scanner of jobCols uses it.
func decodeAI(raw []byte) (*intelcontract.Options, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var o intelcontract.Options
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, fmt.Errorf("ai_options: %w", err)
	}
	return &o, nil
}

func (p *Postgres) CreateJob(ctx context.Context, job Job, sources []Source, freshness time.Duration) (*Job, bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	existing, created, err := InsertJob(ctx, tx, job, sources, freshness)
	if err != nil || !created {
		return existing, false, err
	}
	return nil, true, tx.Commit(ctx)
}

// LockOwner keeps the owner's account from being deleted until tx ends. A user deletion locks the
// user row FOR UPDATE: whatever tx creates either commits first (and is deleted with the account)
// or sees the account gone (ErrOwnerGone). Take it before any other lock.
func LockOwner(ctx context.Context, tx pgx.Tx, owner string) error {
	uid, ok := strings.CutPrefix(owner, "user:")
	if !ok {
		return nil // a service key
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM users WHERE user_id = $1 FOR KEY SHARE`, uid).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrOwnerGone
	}
	return err
}

// InsertJob is CreateJob inside the caller's transaction, which the caller commits.
func InsertJob(ctx context.Context, tx pgx.Tx, job Job, sources []Source, freshness time.Duration) (*Job, bool, error) {
	if err := LockOwner(ctx, tx, job.Owner); err != nil {
		return nil, false, err
	}

	opts, _ := json.Marshal(job.Options)
	var idem any
	if job.IdempotencyKey != "" {
		idem = job.IdempotencyKey
	}
	var reqID any
	if job.RequestID != "" {
		reqID = job.RequestID
	}
	var ai any
	if job.AI != nil {
		b, err := json.Marshal(job.AI)
		if err != nil {
			return nil, false, err
		}
		ai = b
	}
	purpose, reportID := "user", any(nil)
	if job.ReportID != "" {
		purpose, reportID = "site_report", job.ReportID
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO extraction_jobs (job_id, owner, api_key_id, idempotency_key, request_hash, status, profile,
			render_mode, options, source_count, request_id, created_at, updated_at, ai_options, purpose, report_id)
		VALUES ($1, $11, $2, $3, $4, 'queued', $5, $6, $7, $8, $9, $10, $10, $12, $13, $14)
		ON CONFLICT (owner, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING`,
		job.ID, job.APIKeyID, idem, job.RequestHash, job.Profile, job.RenderMode, opts,
		len(sources), reqID, job.CreatedAt, job.Owner, ai, purpose, reportID)
	if err != nil {
		return nil, false, fmt.Errorf("insert job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		existing, err := scanJob(tx.QueryRow(ctx, `SELECT `+jobColumns+` FROM extraction_jobs
			WHERE owner = $1 AND idempotency_key = $2`, job.Owner, job.IdempotencyKey))
		if err != nil {
			return nil, false, fmt.Errorf("load idempotent job: %w", err)
		}
		return existing, false, nil
	}

	if err := planSources(ctx, tx, job.Owner, sources, freshness); err != nil {
		return nil, false, err
	}
	n := len(sources)
	ids, subs, norms := make([]string, n), make([]string, n), make([]string, n)
	pos := make([]int32, n)
	statuses, keys, canons, cfgs := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	refresh := make([]bool, n)
	joined := make([]*string, n)
	for i, s := range sources {
		ids[i], pos[i], subs[i], norms[i] = s.ID, int32(s.Position), s.SubmittedURL, s.NormalizedURL
		statuses[i], keys[i], canons[i], cfgs[i], refresh[i] = s.Status, s.DocumentKey, s.CanonicalURL, s.ConfigVersion, s.Refresh
		joined[i] = s.JoinedSource
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO extraction_sources (source_id, job_id, position, submitted_url, normalized_url,
			status, max_attempts, created_at, updated_at, document_key, canonical_url, config_version, refresh,
			joined_source_id)
		SELECT u.id, $1, u.pos, u.sub, u.norm, u.status, $6, $7, $7, NULLIF(u.dkey, ''), NULLIF(u.canon, ''),
		       NULLIF(u.cfg, ''), u.refresh, u.joined
		FROM unnest($2::uuid[], $3::int[], $4::text[], $5::text[], $8::text[], $9::text[], $10::text[], $11::text[],
		            $12::bool[], $13::uuid[])
		     AS u(id, pos, sub, norm, status, dkey, canon, cfg, refresh, joined)`,
		job.ID, ids, pos, subs, norms, sources[0].MaxAttempts, job.CreatedAt, statuses, keys, canons, cfgs,
		refresh, joined); err != nil {
		return nil, false, fmt.Errorf("insert sources: %w", err)
	}
	reused := false
	for i := range sources {
		src := &sources[i]
		if src.ReusedFrom == nil {
			continue
		}
		reused = true
		if _, err := tx.Exec(ctx, `SELECT extraction_copy_result($1, $2)`, *src.ReusedFrom, src.ID); err != nil {
			return nil, false, fmt.Errorf("reuse result: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE extraction_sources t SET status = 'succeeded', source_type = f.source_type,
				content_type = f.content_type, final_url = f.final_url, document_id = f.document_id,
				version = f.version, change_kind = 'reused', reused_from_source_id = f.source_id,
				completed_at = $3, updated_at = $3
			FROM extraction_sources f WHERE t.source_id = $1 AND f.source_id = $2`,
			src.ID, *src.ReusedFrom, job.CreatedAt); err != nil {
			return nil, false, fmt.Errorf("mark reused: %w", err)
		}
		src.HasResult = true
		src.CompletedAt = &job.CreatedAt
	}
	if reused || slices.ContainsFunc(sources, func(s Source) bool { return s.Status == contract.SourceWaiting }) {
		if _, err := tx.Exec(ctx, `SELECT extraction_recompute_job($1)`, job.ID); err != nil {
			return nil, false, err
		}
	}
	return nil, true, nil
}

func (p *Postgres) MarkDispatched(ctx context.Context, sourceIDs []string, at time.Time) error {
	_, err := p.pool.Exec(ctx, `
		UPDATE extraction_sources SET status = 'queued', dispatched_at = $2, updated_at = $2
		WHERE source_id = ANY($1::uuid[]) AND status = 'pending_dispatch'`, sourceIDs, at)
	return err
}

const sourceColumns = `s.source_id::text, s.job_id::text, s.position, s.submitted_url, s.normalized_url,
	s.status, s.attempts, s.max_attempts, s.source_type, s.content_type, s.final_url, s.last_error_code,
	s.last_error_class, s.last_error_message, s.next_attempt_at, s.completed_at,
	EXISTS (SELECT 1 FROM extraction_results r WHERE r.source_id = s.source_id), s.created_at, s.updated_at`

// sourceVersionColumns are read only by queries that scan with scanSourceFull.
const sourceVersionColumns = `s.document_id::text, s.version, s.change_kind, s.reused_from_source_id::text,
	s.joined_source_id::text`

func scanSourceFull(row pgx.Row) (Source, error) {
	var s Source
	err := row.Scan(&s.ID, &s.JobID, &s.Position, &s.SubmittedURL, &s.NormalizedURL, &s.Status,
		&s.Attempts, &s.MaxAttempts, &s.SourceType, &s.ContentType, &s.FinalURL, &s.LastErrorCode,
		&s.LastErrorClass, &s.LastErrorMessage, &s.NextAttemptAt, &s.CompletedAt, &s.HasResult,
		&s.CreatedAt, &s.UpdatedAt, &s.DocumentID, &s.Version, &s.ChangeKind, &s.ReusedFrom, &s.JoinedSource)
	return s, err
}

func scanSource(row pgx.Row) (Source, error) {
	var s Source
	err := row.Scan(&s.ID, &s.JobID, &s.Position, &s.SubmittedURL, &s.NormalizedURL, &s.Status,
		&s.Attempts, &s.MaxAttempts, &s.SourceType, &s.ContentType, &s.FinalURL, &s.LastErrorCode,
		&s.LastErrorClass, &s.LastErrorMessage, &s.NextAttemptAt, &s.CompletedAt, &s.HasResult,
		&s.CreatedAt, &s.UpdatedAt)
	return s, err
}

func (p *Postgres) GetJob(ctx context.Context, owner, jobID string) (*Job, []Source, error) {
	j, err := scanJob(p.pool.QueryRow(ctx, `SELECT `+jobColumns+` FROM extraction_jobs
		WHERE job_id = $1 AND owner = $2 AND status <> 'deleting' AND purpose = 'user'`, jobID, owner))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	rows, err := p.pool.Query(ctx, `SELECT `+sourceColumns+`, `+sourceVersionColumns+` FROM extraction_sources s
		WHERE s.job_id = $1 ORDER BY s.position`, jobID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		s, err := scanSourceFull(rows)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, s)
	}
	return j, out, rows.Err()
}

// JobFilter narrows ListJobs (zero values = no filter).
type JobFilter struct {
	Status      string
	CreatedFrom *time.Time
	CreatedTo   *time.Time
}

func (p *Postgres) ListJobs(ctx context.Context, owner string, f JobFilter, after *JobCursor, limit int) ([]Job, error) {
	q := `SELECT ` + jobColumns + ` FROM extraction_jobs WHERE owner = $1 AND status <> 'deleting' AND purpose = 'user'`
	args := []any{owner}
	if f.Status != "" {
		args = append(args, f.Status)
		q += fmt.Sprintf(` AND status = $%d`, len(args))
	}
	if f.CreatedFrom != nil {
		args = append(args, *f.CreatedFrom)
		q += fmt.Sprintf(` AND created_at >= $%d`, len(args))
	}
	if f.CreatedTo != nil {
		args = append(args, *f.CreatedTo)
		q += fmt.Sprintf(` AND created_at < $%d`, len(args))
	}
	if after != nil {
		args = append(args, after.CreatedAt, after.JobID)
		q += fmt.Sprintf(` AND (created_at, job_id) < ($%d, $%d::uuid)`, len(args)-1, len(args))
	}
	q += fmt.Sprintf(` ORDER BY created_at DESC, job_id DESC LIMIT %d`, limit)
	rows, err := p.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}

func (p *Postgres) GetResult(ctx context.Context, owner, jobID, sourceID string) (*ResultRow, []Link, error) {
	var r ResultRow
	var structured []byte
	err := p.pool.QueryRow(ctx, `
		SELECT r.source_id::text, r.job_id::text, r.attempt, r.schema_version, r.status, r.source_type,
			r.content_type, r.profile, r.title, r.text_excerpt, r.text_length, r.structured_data,
			r.metadata, r.warnings, r.link_count, r.content_hash, r.bytes_fetched, r.raw_object_key,
			r.result_object_key, r.text_object_key, r.structured_object_key, r.connector_name,
			r.connector_version, r.extracted_at, r.raw_expired_at
		FROM extraction_results r JOIN extraction_jobs j ON j.job_id = r.job_id
		WHERE r.source_id = $1 AND r.job_id = $2 AND j.owner = $3 AND j.status <> 'deleting' AND j.purpose = 'user'`,
		sourceID, jobID, owner).Scan(
		&r.SourceID, &r.JobID, &r.Attempt, &r.SchemaVersion, &r.Status, &r.SourceType, &r.ContentType,
		&r.Profile, &r.Title, &r.TextExcerpt, &r.TextLength, &structured, &r.Metadata, &r.Warnings,
		&r.LinkCount, &r.ContentHash, &r.BytesFetched, &r.RawObjectKey, &r.ResultObjectKey,
		&r.TextObjectKey, &r.StructuredObjectKey, &r.ConnectorName, &r.ConnectorVersion, &r.ExtractedAt, &r.RawExpiredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if structured != nil {
		r.StructuredData = structured
	}
	rows, err := p.pool.Query(ctx, `SELECT url, anchor_text, rel, kind FROM extracted_links
		WHERE source_id = $1 ORDER BY position`, sourceID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var links []Link
	for rows.Next() {
		var l Link
		if err := rows.Scan(&l.URL, &l.Text, &l.Rel, &l.Kind); err != nil {
			return nil, nil, err
		}
		links = append(links, l)
	}
	return &r, links, rows.Err()
}

// ---- sweeper (H6) ----

// sweeperLockKey elects one sweeping replica at a time.
const sweeperLockKey int64 = 7_420_018

// WithLeaderLock runs fn only if this process wins the sweeper advisory lock.
func (p *Postgres) WithLeaderLock(ctx context.Context, fn func(ctx context.Context) error) (bool, error) {
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, sweeperLockKey).Scan(&got); err != nil {
		return false, err
	}
	if !got {
		return false, nil
	}
	defer func() { _, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, sweeperLockKey) }()
	return true, fn(ctx)
}

// PendingSource is a source awaiting (re-)dispatch, with its job's settings.
type PendingSource struct {
	Source
	Job Job
}

// SweepPendingDispatch publishes job messages for sources stuck in
// pending_dispatch longer than grace, then marks them queued. Publishing
// happens before commit: if the commit fails, the next sweep republishes the
// same deterministic message IDs (duplicates are discarded by the worker).
func (p *Postgres) SweepPendingDispatch(ctx context.Context, grace time.Duration, limit int,
	build func(PendingSource) Outgoing, publish func(context.Context, []Outgoing) error) (int, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT `+sourceColumns+`, `+jobCols("j.")+`
		FROM extraction_sources s JOIN extraction_jobs j ON j.job_id = s.job_id
		WHERE s.status = 'pending_dispatch' AND s.updated_at < now() - make_interval(secs => $1)
		ORDER BY s.updated_at LIMIT $2 FOR UPDATE OF s SKIP LOCKED`, grace.Seconds(), limit)
	if err != nil {
		return 0, err
	}
	var pending []PendingSource
	for rows.Next() {
		ps, err := scanPending(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		pending = append(pending, ps)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(pending) == 0 {
		return 0, err
	}
	msgs := make([]Outgoing, 0, len(pending))
	ids := make([]string, 0, len(pending))
	for _, ps := range pending {
		msgs = append(msgs, build(ps))
		ids = append(ids, ps.ID)
	}
	if err := publish(ctx, msgs); err != nil {
		return 0, fmt.Errorf("publish: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE extraction_sources SET status = 'queued', dispatched_at = now(),
		updated_at = now() WHERE source_id = ANY($1::uuid[])`, ids); err != nil {
		return 0, err
	}
	return len(pending), tx.Commit(ctx)
}

// LeaseDecision is the sweeper's outcome for one expired lease.
type LeaseDecision struct {
	Retry         bool
	NextAttemptAt time.Time
	Message       string
}

// SweepExpiredLeases records a worker_lost failed attempt for every source
// whose worker lease expired, schedules a retry or fails the source, and
// publishes the resulting messages (before commit, as above).
func (p *Postgres) SweepExpiredLeases(ctx context.Context, limit int,
	decide func(PendingSource, time.Time) LeaseDecision,
	build func(ps PendingSource, d LeaseDecision, jobStatus string, now time.Time) []Outgoing,
	publish func(context.Context, []Outgoing) error) (int, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT `+sourceColumns+`, `+jobCols("j.")+`
		FROM extraction_sources s JOIN extraction_jobs j ON j.job_id = s.job_id
		WHERE s.status = 'running' AND s.lease_expires_at < now()
		ORDER BY s.lease_expires_at LIMIT $1 FOR UPDATE OF s SKIP LOCKED`, limit)
	if err != nil {
		return 0, err
	}
	var expired []PendingSource
	for rows.Next() {
		ps, err := scanPending(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		expired = append(expired, ps)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(expired) == 0 {
		return 0, err
	}
	now := time.Now().UTC()
	var msgs []Outgoing
	for _, ps := range expired {
		d := decide(ps, now)
		if _, err := tx.Exec(ctx, `
			INSERT INTO extraction_attempts (source_id, attempt, worker_id, outcome, error_code, error_class,
				error_message, kafka_topic, kafka_partition, kafka_offset, started_at, finished_at)
			VALUES ($1, $2, 'sweeper', 'failed', 'worker_lost', 'transient', $3, 'sweeper', -1, -1, $4, $4)
			ON CONFLICT (source_id, attempt) DO NOTHING`, ps.ID, ps.Attempts, d.Message, now); err != nil {
			return 0, fmt.Errorf("insert attempt: %w", err)
		}
		status, completed, next := contract.SourceFailed, &now, (*time.Time)(nil)
		if d.Retry {
			status, completed, next = contract.SourceRetryScheduled, nil, &d.NextAttemptAt
		}
		if _, err := tx.Exec(ctx, `
			UPDATE extraction_sources SET status = $2, lease_owner = NULL, lease_expires_at = NULL,
				last_error_code = 'worker_lost', last_error_class = 'transient', last_error_message = $3,
				next_attempt_at = $4, completed_at = $5, updated_at = now()
			WHERE source_id = $1`, ps.ID, status, d.Message, next, completed); err != nil {
			return 0, fmt.Errorf("update source: %w", err)
		}
		var jobStatus string
		if err := tx.QueryRow(ctx, `SELECT extraction_recompute_job($1)`, ps.JobID).Scan(&jobStatus); err != nil {
			return 0, fmt.Errorf("recompute job: %w", err)
		}
		msgs = append(msgs, build(ps, d, jobStatus, now)...)
	}
	if err := publish(ctx, msgs); err != nil {
		return 0, fmt.Errorf("publish: %w", err)
	}
	return len(expired), tx.Commit(ctx)
}

func scanPending(rows pgx.Rows) (PendingSource, error) {
	var ps PendingSource
	var opts, ai []byte
	j := &ps.Job
	err := rows.Scan(&ps.ID, &ps.JobID, &ps.Position, &ps.SubmittedURL, &ps.NormalizedURL, &ps.Status,
		&ps.Attempts, &ps.MaxAttempts, &ps.SourceType, &ps.ContentType, &ps.FinalURL, &ps.LastErrorCode,
		&ps.LastErrorClass, &ps.LastErrorMessage, &ps.NextAttemptAt, &ps.CompletedAt, &ps.HasResult,
		&ps.CreatedAt, &ps.UpdatedAt,
		&j.ID, &j.Owner, &j.APIKeyID, &j.IdempotencyKey, &j.RequestHash, &j.Status, &j.Profile, &j.RenderMode, &opts,
		&j.SourceCount, &j.Succeeded, &j.Failed, &j.RequestID, &j.CreatedAt, &j.UpdatedAt, &j.CompletedAt, &ai)
	if err != nil {
		return ps, err
	}
	_ = json.Unmarshal(opts, &j.Options)
	j.AI, err = decodeAI(ai)
	return ps, err
}

// planSources decides, per source, whether to fetch, reuse a fresh result or join an
// in-flight extraction of the same document. Document keys are locked (sorted, so
// concurrent submissions never deadlock) for the rest of the transaction, which makes
// concurrent duplicate submissions see each other.
func planSources(ctx context.Context, tx pgx.Tx, owner string, sources []Source, freshness time.Duration) error {
	keys := make([]string, 0, len(sources))
	for _, s := range sources {
		if s.DocumentKey != "" {
			keys = append(keys, s.DocumentKey)
		}
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	for _, k := range keys {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7420010))`, k); err != nil {
			return fmt.Errorf("lock document: %w", err)
		}
	}
	firstInJob := map[string]string{} // document key -> source fetching it in this submission
	for i := range sources {
		src := &sources[i]
		src.Status = contract.SourcePendingDispatch
		if src.DocumentKey == "" {
			continue
		}
		if !src.Refresh && freshness > 0 {
			var from string
			err := tx.QueryRow(ctx, `SELECT s.source_id::text
				FROM extraction_documents d
				JOIN extraction_sources s ON s.document_id = d.document_id AND s.version = d.latest_version
				JOIN extraction_jobs j ON j.job_id = s.job_id
				WHERE d.owner = $1 AND d.document_key = $2
				  AND d.last_checked_at > now() - make_interval(secs => $3)
				  AND s.status = 'succeeded' AND j.status <> 'deleting'
				  AND EXISTS (SELECT 1 FROM extraction_results r WHERE r.source_id = s.source_id)
				ORDER BY s.completed_at DESC LIMIT 1`, owner, src.DocumentKey, freshness.Seconds()).Scan(&from)
			if err == nil {
				src.ReusedFrom = &from
				src.Status = contract.SourceSucceeded
				continue
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("find fresh result: %w", err)
			}
		}
		if !src.Refresh {
			if leader, ok := firstInJob[src.DocumentKey]; ok {
				src.JoinedSource, src.Status = &leader, contract.SourceWaiting
				continue
			}
			var leader string
			err := tx.QueryRow(ctx, `SELECT s.source_id::text FROM extraction_sources s
				JOIN extraction_jobs j ON j.job_id = s.job_id
				WHERE s.document_key = $2 AND j.owner = $1 AND j.status <> 'deleting'
				  AND s.status IN ('pending_dispatch', 'queued', 'running', 'retry_scheduled')
				ORDER BY s.created_at LIMIT 1`, owner, src.DocumentKey).Scan(&leader)
			if err == nil {
				src.JoinedSource, src.Status = &leader, contract.SourceWaiting
				continue
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("find in-flight extraction: %w", err)
			}
		}
		if _, ok := firstInJob[src.DocumentKey]; !ok {
			firstInJob[src.DocumentKey] = src.ID
		}
	}
	return nil
}
