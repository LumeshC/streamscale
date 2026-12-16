package extraction

// Phase 10.3: dead letters. The DLQ recorder consumes extraction.dlq and intelligence.dlq
// and stores every message in dead_letters (idempotent on topic/partition/offset). Admins
// list, replay or discard them (API and CLI).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/segmentio/kafka-go"
)

// MaxDeadLetterPayload is the largest payload stored per dead letter.
const MaxDeadLetterPayload = 64 << 10

// Dead-letter states.
const (
	DLOpen      = "open"
	DLReplayed  = "replayed"
	DLDiscarded = "discarded"
)

// ErrDeadLetterResolved means the dead letter was already replayed or discarded.
var ErrDeadLetterResolved = errors.New("dead letter already resolved")

// ErrNotReplayable means a dead letter has neither a failed source to re-queue nor a
// complete payload with its original topic to republish.
var ErrNotReplayable = errors.New("dead letter cannot be replayed")

// DeadLetter is a dead_letters row.
type DeadLetter struct {
	ID               int64             `json:"id"`
	Topic            string            `json:"topic"`
	Partition        int               `json:"partition"`
	Offset           int64             `json:"offset"`
	OriginalTopic    *string           `json:"original_topic"`
	Reason           string            `json:"reason"`
	FailureClass     *string           `json:"failure_class"`
	Error            *string           `json:"error"`
	Attempts         *int              `json:"attempts"`
	JobID            *string           `json:"job_id"`
	SourceID         *string           `json:"source_id"`
	MessageKey       *string           `json:"message_key"`
	Payload          []byte            `json:"-"`
	PayloadTruncated bool              `json:"payload_truncated"`
	Headers          map[string]string `json:"headers"`
	MessageTime      *time.Time        `json:"message_time"`
	RecordedAt       time.Time         `json:"recorded_at"`
	Status           string            `json:"status"`
	ResolvedAt       *time.Time        `json:"resolved_at"`
	ResolvedBy       *string           `json:"resolved_by"`
	Resolution       *string           `json:"resolution"`
}

// DeadLetterFromMessage converts a DLQ message (headers set by the workers and the sweeper:
// dlq.reason, dlq.failure_class, dlq.error, dlq.attempts, dlq.job_id, dlq.source_id,
// dlq.original_topic).
func DeadLetterFromMessage(m kafka.Message) DeadLetter {
	h := make(map[string]string, len(m.Headers))
	for _, kv := range m.Headers {
		h[httpx.CleanText(kv.Key, 200)] = httpx.CleanText(string(kv.Value), MaxDeadLetterPayload)
	}
	opt := func(k string, max int) *string {
		v := strings.TrimSpace(h[k])
		if v == "" {
			return nil
		}
		v = httpx.CleanText(v, max)
		return &v
	}
	id := func(k string) *string {
		if u, err := uuid.Parse(h[k]); err == nil {
			s := u.String()
			return &s
		}
		return nil
	}
	dl := DeadLetter{Topic: m.Topic, Partition: m.Partition, Offset: m.Offset, Headers: h,
		OriginalTopic: opt("dlq.original_topic", 200), FailureClass: opt("dlq.failure_class", 40),
		Error: opt("dlq.error", 2000), JobID: id("dlq.job_id"), SourceID: id("dlq.source_id")}
	if dl.FailureClass == nil {
		dl.FailureClass = opt("dlq.kind", 40)
	}
	dl.Reason = "unknown"
	if r := opt("dlq.reason", 100); r != nil {
		dl.Reason = *r
	}
	if n, err := strconv.Atoi(h["dlq.attempts"]); err == nil {
		dl.Attempts = &n
	}
	if len(m.Key) > 0 {
		k := httpx.CleanText(string(m.Key), 200)
		dl.MessageKey = &k
	}
	if !m.Time.IsZero() {
		t := m.Time.UTC()
		dl.MessageTime = &t
	}
	dl.Payload = m.Value
	if len(dl.Payload) > MaxDeadLetterPayload {
		dl.Payload, dl.PayloadTruncated = dl.Payload[:MaxDeadLetterPayload], true
	}
	return dl
}

// DeadLetterStore persists dead letters (Postgres).
type DeadLetterStore interface {
	RecordDeadLetter(ctx context.Context, dl DeadLetter) error
}

// DLQRecorder consumes the DLQ topics into dead_letters.
type DLQRecorder struct {
	Brokers []string
	GroupID string
	Topics  []string
	Store   DeadLetterStore
	Log     *slog.Logger
	Metrics *Metrics // Phase 11; nil = not recorded
}

// refusesData reports that PostgreSQL rejected the values themselves (class 22 data exception,
// class 54 limit, check or not-null violation): storing them again can never work.
func refusesData(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (strings.HasPrefix(pe.Code, "22") || strings.HasPrefix(pe.Code, "54") ||
		pe.Code == "23514" || pe.Code == "23502")
}

// minimal keeps only what is always storable: where the message is and its payload bytes.
func (d DeadLetter) minimal() DeadLetter {
	note := "some fields of this message could not be stored; see the message in its topic"
	return DeadLetter{Topic: d.Topic, Partition: d.Partition, Offset: d.Offset, Reason: "unknown", Error: &note,
		Payload: d.Payload, PayloadTruncated: d.PayloadTruncated, Headers: map[string]string{}}
}

// store records dl and returns what was stored. Outages are retried with a back-off (never
// skipped). A record PostgreSQL refuses is stored in its minimal form, so that one odd message
// cannot stop the recording of every later one. False: ctx ended.
func (r *DLQRecorder) store(ctx context.Context, dl DeadLetter, backoff func(int) bool) (DeadLetter, bool) {
	reduced := false
	for n := 0; ; n++ {
		err := r.Store.RecordDeadLetter(ctx, dl)
		if err == nil {
			return dl, true
		}
		if refusesData(err) && !reduced {
			r.Log.Error("dlq recorder: record refused; storing its minimal form", "topic", dl.Topic,
				"partition", dl.Partition, "offset", dl.Offset, "err", err)
			dl, reduced = dl.minimal(), true
			continue
		}
		r.Log.Warn("dlq recorder: store failed; retrying", "topic", dl.Topic, "offset", dl.Offset, "err", err)
		if !backoff(n) {
			return dl, false
		}
	}
}

// Run consumes until ctx ends. A message is committed only after it was stored.
func (r *DLQRecorder) Run(ctx context.Context) {
	rd := kafka.NewReader(kafka.ReaderConfig{
		Dialer: conn.KafkaDialer(), Brokers: r.Brokers, GroupID: r.GroupID, GroupTopics: r.Topics,
		MinBytes: 1, MaxBytes: 4 << 20, MaxWait: time.Second, StartOffset: kafka.FirstOffset,
	})
	defer func() { _ = rd.Close() }()
	backoff := func(n int) bool {
		d := time.Duration(1<<min(n, 5)) * time.Second
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	fails := 0
	for {
		m, err := rd.FetchMessage(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.Log.Warn("dlq recorder: fetch failed", "err", err)
			fails++
			if !backoff(fails) {
				return
			}
			continue
		}
		fails = 0
		dl, ok := r.store(ctx, DeadLetterFromMessage(m), backoff)
		if !ok {
			return
		}
		r.Metrics.recorded(dl)
		r.Log.Info("dead letter recorded", "topic", m.Topic, "partition", m.Partition, "offset", m.Offset,
			"reason", dl.Reason)
		if err := rd.CommitMessages(ctx, m); err != nil && ctx.Err() == nil {
			// Re-delivery after a restart is harmless: recording is idempotent.
			r.Log.Warn("dlq recorder: commit failed", "err", err)
		}
	}
}

// ---- Postgres ----

const deadLetterCols = `id, topic, kafka_partition, kafka_offset, original_topic, reason, failure_class, error,
	attempts, job_id::text, source_id::text, message_key, payload, payload_truncated, headers, message_time,
	recorded_at, status, resolved_at, resolved_by, resolution`

func scanDeadLetter(row pgx.Row) (*DeadLetter, error) {
	var d DeadLetter
	var hdr []byte
	err := row.Scan(&d.ID, &d.Topic, &d.Partition, &d.Offset, &d.OriginalTopic, &d.Reason, &d.FailureClass,
		&d.Error, &d.Attempts, &d.JobID, &d.SourceID, &d.MessageKey, &d.Payload, &d.PayloadTruncated, &hdr,
		&d.MessageTime, &d.RecordedAt, &d.Status, &d.ResolvedAt, &d.ResolvedBy, &d.Resolution)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(hdr, &d.Headers)
	return &d, nil
}

// RecordDeadLetter stores a DLQ message once. Job and source references are kept only if
// they still exist (the row then goes with them when they are deleted).
func (p *Postgres) RecordDeadLetter(ctx context.Context, dl DeadLetter) error {
	hdr, _ := json.Marshal(dl.Headers)
	_, err := p.pool.Exec(ctx, `INSERT INTO dead_letters (topic, kafka_partition, kafka_offset, original_topic,
			reason, failure_class, error, attempts, job_id, source_id, message_key, payload, payload_truncated,
			headers, message_time)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8,
			(SELECT job_id FROM extraction_jobs WHERE job_id = $9::uuid),
			(SELECT source_id FROM extraction_sources WHERE source_id = $10::uuid),
			$11, $12, $13, $14, $15)
		ON CONFLICT (topic, kafka_partition, kafka_offset) DO NOTHING`,
		dl.Topic, dl.Partition, dl.Offset, dl.OriginalTopic, dl.Reason, dl.FailureClass, dl.Error, dl.Attempts,
		dl.JobID, dl.SourceID, dl.MessageKey, dl.Payload, dl.PayloadTruncated, hdr, dl.MessageTime)
	return err
}

// DeadLetterFilter narrows a listing.
type DeadLetterFilter struct {
	Status string // "" = all
	Reason string
	Topic  string
	Before int64 // cursor: ids below this
}

// ListDeadLetters returns dead letters, newest first.
func (p *Postgres) ListDeadLetters(ctx context.Context, f DeadLetterFilter, limit int) ([]DeadLetter, error) {
	q := `SELECT ` + deadLetterCols + ` FROM dead_letters WHERE true`
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		q += fmt.Sprintf(" AND "+cond, len(args))
	}
	if f.Status != "" {
		add("status = $%d", f.Status)
	}
	if f.Reason != "" {
		add("reason = $%d", f.Reason)
	}
	if f.Topic != "" {
		add("topic = $%d", f.Topic)
	}
	if f.Before > 0 {
		add("id < $%d", f.Before)
	}
	args = append(args, limit)
	q += fmt.Sprintf(" ORDER BY id DESC LIMIT $%d", len(args))
	rows, err := p.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeadLetter
	for rows.Next() {
		d, err := scanDeadLetter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// DeadLetterCount is the number of dead letters per status and reason.
type DeadLetterCount struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
	Count  int64  `json:"count"`
}

// DeadLetterCounts groups dead letters by status and reason.
func (p *Postgres) DeadLetterCounts(ctx context.Context) ([]DeadLetterCount, error) {
	rows, err := p.pool.Query(ctx, `SELECT status, reason, count(*) FROM dead_letters
		GROUP BY status, reason ORDER BY status, count(*) DESC, reason`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeadLetterCount{}
	for rows.Next() {
		var c DeadLetterCount
		if err := rows.Scan(&c.Status, &c.Reason, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetDeadLetter returns one dead letter.
func (p *Postgres) GetDeadLetter(ctx context.Context, id int64) (*DeadLetter, error) {
	return scanDeadLetter(p.pool.QueryRow(ctx, `SELECT `+deadLetterCols+` FROM dead_letters WHERE id = $1`, id))
}

// ReplayPlan is what a replay does.
type ReplayPlan struct {
	Mode       string // "requeued" | "already_recovered" | "republished"
	Resolution string
	Job        *Job
	Source     *Source
	Republish  *Outgoing
}

// ReplayDeadLetter resolves an open dead letter in one transaction:
//   - with a source that is still failed: the source is re-queued with a fresh attempt budget
//     (like POST …/retry) and dispatched after commit (the sweeper re-dispatches if that fails);
//   - with a source that is no longer failed (retried or recovered meanwhile): only resolved;
//   - without a source: the complete original payload is republished to its original topic
//     before commit (at-least-once; consumers are idempotent).
//
// Concurrent replays of the same dead letter: the row lock makes the second one see it
// resolved (ErrDeadLetterResolved).
func (p *Postgres) ReplayDeadLetter(ctx context.Context, id int64, actor string, extraAttempts int,
	publish func(context.Context, []Outgoing) error) (*ReplayPlan, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	dl, err := scanDeadLetter(tx.QueryRow(ctx, `SELECT `+deadLetterCols+` FROM dead_letters WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return nil, err
	}
	if dl.Status != DLOpen {
		return nil, ErrDeadLetterResolved
	}
	plan := &ReplayPlan{}
	switch {
	case dl.SourceID != nil:
		src, err := scanSource(tx.QueryRow(ctx, `SELECT `+sourceColumns+` FROM extraction_sources s
			WHERE s.source_id = $1 FOR UPDATE`, *dl.SourceID))
		if err != nil {
			return nil, err
		}
		job, err := scanJob(tx.QueryRow(ctx, `SELECT `+jobColumns+` FROM extraction_jobs WHERE job_id = $1`, src.JobID))
		if err != nil {
			return nil, err
		}
		if src.Status != "failed" || job.Status == "deleting" {
			plan.Mode = "already_recovered"
			plan.Resolution = "source is no longer failed (" + src.Status + "); nothing re-queued"
			break
		}
		newMax := min(src.Attempts+extraAttempts, MaxAttemptsCap)
		if src.Attempts >= MaxAttemptsCap {
			return nil, ErrRetryLimit
		}
		if _, err := tx.Exec(ctx, `UPDATE extraction_sources SET status = 'pending_dispatch', max_attempts = $2,
			next_attempt_at = NULL, completed_at = NULL, updated_at = now() WHERE source_id = $1`,
			src.ID, newMax); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `SELECT extraction_recompute_job($1)`, src.JobID); err != nil {
			return nil, err
		}
		src.Status, src.MaxAttempts = "pending_dispatch", newMax
		plan.Mode, plan.Job, plan.Source = "requeued", job, &src
		plan.Resolution = fmt.Sprintf("source re-queued (attempt %d of %d)", src.Attempts+1, newMax)
	case dl.OriginalTopic != nil && !dl.PayloadTruncated:
		hs := map[string]string{"dlq.replayed_from": strconv.FormatInt(dl.ID, 10)}
		for k, v := range dl.Headers {
			if !strings.HasPrefix(k, "dlq.") {
				hs[k] = v
			}
		}
		key := ""
		if dl.MessageKey != nil {
			key = *dl.MessageKey
		}
		out := Outgoing{Topic: *dl.OriginalTopic, Key: key, Value: dl.Payload, Headers: hs}
		if err := publish(ctx, []Outgoing{out}); err != nil {
			return nil, fmt.Errorf("republish: %w", err)
		}
		plan.Mode, plan.Republish = "republished", &out
		plan.Resolution = "payload republished to " + *dl.OriginalTopic
	default:
		return nil, ErrNotReplayable
	}
	if _, err := tx.Exec(ctx, `UPDATE dead_letters SET status = 'replayed', resolved_at = now(), resolved_by = $2,
		resolution = $3 WHERE id = $1`, id, actor, plan.Resolution); err != nil {
		return nil, err
	}
	if err := insertEvent(ctx, tx, "dlq_replayed", dl.JobID, dl.SourceID, actor,
		map[string]any{"dead_letter_id": id, "mode": plan.Mode, "reason": dl.Reason}); err != nil {
		return nil, err
	}
	return plan, tx.Commit(ctx)
}

// DiscardDeadLetter marks an open dead letter as discarded (kept for the record).
func (p *Postgres) DiscardDeadLetter(ctx context.Context, id int64, actor, note string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	dl, err := scanDeadLetter(tx.QueryRow(ctx, `SELECT `+deadLetterCols+` FROM dead_letters WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return err
	}
	if dl.Status != DLOpen {
		return ErrDeadLetterResolved
	}
	res := "discarded"
	if note != "" {
		res = "discarded: " + note
	}
	if _, err := tx.Exec(ctx, `UPDATE dead_letters SET status = 'discarded', resolved_at = now(), resolved_by = $2,
		resolution = $3 WHERE id = $1`, id, actor, res); err != nil {
		return err
	}
	if err := insertEvent(ctx, tx, "dlq_discarded", dl.JobID, dl.SourceID, actor,
		map[string]any{"dead_letter_id": id, "reason": dl.Reason, "note": note}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func insertEvent(ctx context.Context, tx pgx.Tx, kind string, jobID, sourceID *string, actor string,
	detail map[string]any) error {
	b, _ := json.Marshal(detail)
	_, err := tx.Exec(ctx, `INSERT INTO extraction_events (kind, job_id, source_id, actor, detail)
		VALUES ($1, (SELECT job_id FROM extraction_jobs WHERE job_id = $2::uuid),
		        (SELECT source_id FROM extraction_sources WHERE source_id = $3::uuid), $4, $5)`,
		kind, jobID, sourceID, actor, b)
	return err
}

// ---- Service ----

// DeadLetterAdmin is implemented by Postgres.
type DeadLetterAdmin interface {
	ListDeadLetters(ctx context.Context, f DeadLetterFilter, limit int) ([]DeadLetter, error)
	DeadLetterCounts(ctx context.Context) ([]DeadLetterCount, error)
	GetDeadLetter(ctx context.Context, id int64) (*DeadLetter, error)
	ReplayDeadLetter(ctx context.Context, id int64, actor string, extraAttempts int,
		publish func(context.Context, []Outgoing) error) (*ReplayPlan, error)
	DiscardDeadLetter(ctx context.Context, id int64, actor, note string) error
}

// ReplayDeadLetter replays a dead letter and dispatches a re-queued source right away.
func (s *Service) ReplayDeadLetter(ctx context.Context, da DeadLetterAdmin, id int64, actor string) (*ReplayPlan, error) {
	publish := func(context.Context, []Outgoing) error { return errors.New("dispatch is unavailable (Kafka disabled)") }
	if s.Publisher != nil {
		publish = s.Publisher.Publish
	}
	plan, err := da.ReplayDeadLetter(ctx, id, actor, s.Settings.MaxAttempts, publish)
	if err != nil {
		return nil, err
	}
	s.Log.Info("dead letter replayed", "id", id, "mode", plan.Mode, "actor", actor)
	s.Metrics.resolved("replayed")
	if plan.Mode == "requeued" {
		s.Metrics.retried(1)
	}
	if plan.Mode == "requeued" && s.Publisher != nil {
		msg := s.jobMessage(*plan.Job, *plan.Source, plan.Source.Attempts+1, nil, nil)
		if err := s.Publisher.Publish(ctx, []Outgoing{msg}); err != nil {
			s.Log.Warn("replay dispatch failed; sweeper will dispatch", "source_id", plan.Source.ID, "err", err)
		} else if err := s.Store.MarkDispatched(ctx, []string{plan.Source.ID}, s.now()); err != nil {
			s.Log.Warn("mark dispatched failed", "source_id", plan.Source.ID, "err", err)
		}
	}
	return plan, nil
}

// PayloadView renders a payload for admins: JSON as JSON, UTF-8 text as text, else nothing.
func PayloadView(b []byte) any {
	if json.Valid(b) {
		return json.RawMessage(b)
	}
	if utf8.Valid(b) {
		return string(b)
	}
	return nil
}
