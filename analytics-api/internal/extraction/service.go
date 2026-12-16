package extraction

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	intelcontract "github.com/LumeshC/streamscale/pkg/intelligence/contract"
	"github.com/google/uuid"
)

// Topics are the extraction topic names.
type Topics struct {
	Jobs, Retry, Completed, Failed, Processed, DLQ string
	// Phase 12.1: sources for the document workers. Empty: they use Jobs and Retry.
	Documents, DocumentsRetry string
}

// job returns the topic for an attempt at a source.
func (t Topics) job(document, retry bool) string {
	switch {
	case document && retry && t.DocumentsRetry != "":
		return t.DocumentsRetry
	case document && !retry && t.Documents != "":
		return t.Documents
	case retry:
		return t.Retry
	}
	return t.Jobs
}

// Settings are the service's behavioural knobs.
type Settings struct {
	MaxAttempts   int
	RetryBase     time.Duration
	RetryMax      time.Duration
	SweepInterval time.Duration
	DispatchGrace time.Duration
	Topics        Topics
	// Phase 10: reuse window for recent results (0 = always fetch) and the configuration
	// version that is part of every document's identity.
	Freshness     time.Duration
	ConfigVersion string
	// Phase 10.2: retention and cleanup of unreferenced objects.
	Lifecycle Lifecycle
	// Phase 10.3: sources and jobs unchanged for this long are stale (default 1 h).
	StaleAfter time.Duration
}

// Service implements submission and dispatch on top of Store and Publisher.
type Service struct {
	Store     Store
	Publisher Publisher // nil when Kafka is disabled: sources stay pending_dispatch
	Objects   Objects   // nil when S3 is not configured: purge deletes rows only
	Settings  Settings
	Log       *slog.Logger
	Now       func() time.Time
	NewID     func() string

	cleanup cleanupState

	// Phase 11 metrics; nil = not recorded.
	Metrics *Metrics
}

func (s *Service) staleAfter() time.Duration {
	if s.Settings.StaleAfter > 0 {
		return s.Settings.StaleAfter
	}
	return time.Hour
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) newID() string {
	if s.NewID != nil {
		return s.NewID()
	}
	return uuid.NewString()
}

// SubmitResult is what POST /v1/extractions returns.
type SubmitResult struct {
	Job      *Job
	Sources  []Source
	Replayed bool // idempotent replay of an earlier submission
	Conflict bool // same Idempotency-Key, different body
}

// Submit persists the job and sources, then dispatches them. A Kafka failure
// after the commit is not a client error: sources stay pending_dispatch and
// the sweeper dispatches them later.
// Submit persists the job for owner (a principal ID) and dispatches it.
// credential records which key/session submitted it (audit, Kafka api_key_id).
func (s *Service) Submit(ctx context.Context, owner, credential, requestID string, sub *Submission) (*SubmitResult, error) {
	now := s.now()
	job := Job{
		ID: s.newID(), Owner: owner, APIKeyID: credential, IdempotencyKey: sub.IdempotencyKey, RequestHash: sub.RequestHash,
		Status: contract.JobQueued, Profile: sub.Profile, RenderMode: sub.RenderMode, Options: sub.Options, AI: sub.AI,
		SourceCount: len(sub.URLs), RequestID: requestID, CreatedAt: now, UpdatedAt: now,
	}
	sources := make([]Source, len(sub.URLs))
	for i := range sub.URLs {
		canon := CanonicalURL(sub.NormalizedURLs[i])
		sources[i] = Source{
			ID: s.newID(), JobID: job.ID, Position: i, SubmittedURL: sub.URLs[i],
			NormalizedURL: sub.NormalizedURLs[i], Status: contract.SourcePendingDispatch,
			MaxAttempts: s.Settings.MaxAttempts, CreatedAt: now, UpdatedAt: now,
			CanonicalURL: canon, ConfigVersion: s.Settings.ConfigVersion, Refresh: sub.Refresh,
			DocumentKey: DocumentKey(owner, canon, sub.Profile, sub.RenderMode, sub.Options.OCR, s.Settings.ConfigVersion),
		}
	}
	existing, created, err := s.Store.CreateJob(ctx, job, sources, s.Settings.Freshness)
	if err != nil {
		return nil, err
	}
	if !created {
		if existing.RequestHash != sub.RequestHash {
			return &SubmitResult{Conflict: true}, nil
		}
		j, srcs, err := s.Store.GetJob(ctx, owner, existing.ID)
		if err != nil {
			return nil, err
		}
		return &SubmitResult{Job: j, Sources: srcs, Replayed: true}, nil
	}

	if s.Publisher != nil {
		s.Dispatch(ctx, job, sources)
		s.requestAIForReused(ctx, job, sources)
	}
	// Reused and joined sources were completed or linked in the database: return what is
	// stored (job status and version fields), not the in-memory draft.
	if slices.ContainsFunc(sources, func(x Source) bool { return x.ReusedFrom != nil || x.JoinedSource != nil }) {
		if j, srcs, err := s.Store.GetJob(ctx, owner, job.ID); err == nil {
			return &SubmitResult{Job: j, Sources: srcs}, nil
		}
	}
	return &SubmitResult{Job: &job, Sources: sources}, nil
}

// Dispatch publishes the first attempt of a committed job's sources and marks them queued (also in
// sources). A failure is only logged: they stay pending_dispatch and the sweeper dispatches them.
// Sources that reuse a result or wait for another extraction are left out.
func (s *Service) Dispatch(ctx context.Context, job Job, sources []Source) {
	if s.Publisher == nil {
		return
	}
	var msgs []Outgoing
	var ids []string
	for _, src := range sources {
		if src.Status == contract.SourcePendingDispatch {
			msgs = append(msgs, s.jobMessage(job, src, 1, nil, nil))
			ids = append(ids, src.ID)
		}
	}
	if len(msgs) == 0 {
		return
	}
	if err := s.Publisher.Publish(ctx, msgs); err != nil {
		s.Log.Warn("extraction dispatch failed; sweeper will retry", "job_id", job.ID, "sources", len(msgs), "err", err)
		return
	}
	if err := s.Store.MarkDispatched(ctx, ids, s.now()); err != nil {
		// Messages are out; marking failed. The worker accepts pending_dispatch sources, so this
		// only delays status display.
		s.Log.Warn("mark dispatched failed", "job_id", job.ID, "err", err)
		return
	}
	for i := range sources {
		if sources[i].Status == contract.SourcePendingDispatch {
			sources[i].Status = contract.SourceQueued
		}
	}
}

// requestAIForSwept asks for AI features on followers the sweeper completed (their leader's
// worker did not see them, so no extraction.processed event was published for them).
func (s *Service) requestAIForSwept(ctx context.Context, done []FollowerDone) {
	var msgs []Outgoing
	for _, f := range done {
		if !f.Succeeded || !f.JobHasAI {
			continue
		}
		m := intelcontract.NewRequest(f.JobID, f.SourceID, f.JobID, "", s.now())
		msgs = append(msgs, Outgoing{Topic: intelcontract.TopicRequests, Key: f.SourceID, Value: mustMarshal(m),
			Headers: headers(intelcontract.TypeRequest, "")})
	}
	if len(msgs) > 0 {
		if err := s.Publisher.Publish(ctx, msgs); err != nil {
			s.Log.Warn("AI requests for recovered sources not published", "err", err)
		}
	}
}

// requestAIForReused asks for the job's AI features on reused sources: they never produce
// an extraction.processed event, which is what normally triggers AI work.
func (s *Service) requestAIForReused(ctx context.Context, job Job, sources []Source) {
	if job.AI == nil {
		return
	}
	var msgs []Outgoing
	for _, src := range sources {
		if src.ReusedFrom == nil {
			continue
		}
		m := intelcontract.NewRequest(job.ID, src.ID, job.ID, job.RequestID, s.now())
		msgs = append(msgs, Outgoing{Topic: intelcontract.TopicRequests, Key: src.ID, Value: mustMarshal(m),
			Headers: headers(intelcontract.TypeRequest, job.RequestID)})
	}
	if len(msgs) > 0 {
		if err := s.Publisher.Publish(ctx, msgs); err != nil {
			s.Log.Warn("AI requests for reused sources not published", "job_id", job.ID, "err", err)
		}
	}
}

func headers(msgType, requestID string) map[string]string {
	h := map[string]string{"schema_version": strconv.Itoa(contract.SchemaVersion), "message_type": msgType}
	if requestID != "" {
		h["request_id"] = requestID
	}
	return h
}

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only plain structs are marshaled here
	}
	return b
}

func (s *Service) jobPayload(job Job, src Source, attempt int, notBefore *time.Time, prev *contract.ErrorRef) contract.JobMessage {
	return contract.JobMessage{
		Envelope:      contract.NewEnvelope(contract.TypeJob, job.ID, src.ID, attempt, job.RequestID, s.now()),
		URL:           src.SubmittedURL,
		NormalizedURL: src.NormalizedURL,
		Profile:       job.Profile,
		RenderMode:    job.RenderMode,
		Options:       job.Options,
		MaxAttempts:   src.MaxAttempts,
		SubmittedAt:   job.CreatedAt.UTC(),
		APIKeyID:      job.APIKeyID,
		NotBefore:     notBefore,
		PreviousError: prev,
	}
}

func (s *Service) jobMessage(job Job, src Source, attempt int, notBefore *time.Time, prev *contract.ErrorRef) Outgoing {
	topic := s.Settings.Topics.job(contract.IsDocument(src.NormalizedURL, job.Options), notBefore != nil)
	return Outgoing{Topic: topic, Key: src.ID, Value: mustMarshal(s.jobPayload(job, src, attempt, notBefore, prev)),
		Headers: headers(contract.TypeJob, job.RequestID)}
}

// retryDelay applies H5 with ±20% jitter.
func (s *Service) retryDelay(attempt int) time.Duration {
	d := contract.RetryDelay(attempt, s.Settings.RetryBase, s.Settings.RetryMax)
	j := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(d) * j)
}

// decideLease: a lost worker is a transient failure of attempt n.
func (s *Service) decideLease(ps PendingSource, now time.Time) LeaseDecision {
	d := LeaseDecision{Message: "worker lease expired before the attempt finished"}
	if ps.Attempts < ps.MaxAttempts {
		d.Retry = true
		d.NextAttemptAt = now.Add(s.retryDelay(ps.Attempts))
	}
	return d
}

// leaseMessages builds the H3 step-10 messages for a worker_lost failure.
func (s *Service) leaseMessages(ps PendingSource, d LeaseDecision, jobStatus string, now time.Time) []Outgoing {
	job, n := ps.Job, ps.Attempts
	errObj := contract.Error{Code: "worker_lost", Class: contract.ClassTransient, Message: d.Message, Retryable: d.Retry}
	failed := contract.AttemptFailed{
		Envelope:  contract.NewEnvelope(contract.TypeAttemptFailed, job.ID, ps.ID, n, job.RequestID, now),
		Error:     errObj,
		WillRetry: d.Retry,
	}
	if d.Retry {
		next := d.NextAttemptAt.UTC()
		failed.NextAttemptAt = &next
	}
	out := []Outgoing{{Topic: s.Settings.Topics.Failed, Key: ps.ID, Value: mustMarshal(failed),
		Headers: headers(contract.TypeAttemptFailed, job.RequestID)}}
	if d.Retry {
		next := d.NextAttemptAt.UTC()
		out = append(out, s.jobMessage(job, ps.Source, n+1, &next,
			&contract.ErrorRef{Code: "worker_lost", Class: contract.ClassTransient}))
		return out
	}
	proc := contract.SourceProcessed{
		Envelope:    contract.NewEnvelope(contract.TypeSourceProcessed, job.ID, ps.ID, n, job.RequestID, now),
		FinalStatus: contract.SourceFailed,
		Error:       &errObj,
		Attempts:    n,
		JobStatus:   jobStatus,
	}
	jm := s.jobPayload(job, ps.Source, n, nil, nil)
	out = append(out, Outgoing{Topic: s.Settings.Topics.Processed, Key: ps.ID, Value: mustMarshal(proc),
		Headers: headers(contract.TypeSourceProcessed, job.RequestID)})
	if job.APIKeyID == contract.SiteReportCredential {
		return out // the report shows the page as failed; there is nothing to replay
	}
	out = append(out,
		Outgoing{Topic: s.Settings.Topics.DLQ, Key: ps.ID, Value: mustMarshal(jm), Headers: map[string]string{
			"dlq.reason": "retries_exhausted", "dlq.kind": contract.ClassTransient,
			"dlq.failure_class": contract.ClassTransient, "dlq.original_topic": s.Settings.Topics.job(contract.IsDocument(ps.NormalizedURL, job.Options), false),
			"dlq.partition": "-1", "dlq.offset": "-1", "dlq.attempts": strconv.Itoa(n),
			"dlq.error": "worker_lost", "dlq.job_id": job.ID, "dlq.source_id": ps.ID,
		}})
	return out
}

// Sweeper is the subset of Postgres the sweeper needs.
type Sweeper interface {
	WithLeaderLock(ctx context.Context, fn func(ctx context.Context) error) (bool, error)
	SweepPendingDispatch(ctx context.Context, grace time.Duration, limit int,
		build func(PendingSource) Outgoing, publish func(context.Context, []Outgoing) error) (int, error)
	SweepExpiredLeases(ctx context.Context, limit int,
		decide func(PendingSource, time.Time) LeaseDecision,
		build func(PendingSource, LeaseDecision, string, time.Time) []Outgoing,
		publish func(context.Context, []Outgoing) error) (int, error)
}

// Retry re-queues failed sources (all, or sourceIDs) with a fresh attempt budget.
func (s *Service) Retry(ctx context.Context, owner, jobID string, sourceIDs []string) (*Job, []Source, error) {
	if s.Publisher == nil {
		return nil, nil, errors.New("dispatch is unavailable (Kafka disabled)")
	}
	job, retried, err := s.Store.Retry(ctx, owner, jobID, sourceIDs, s.Settings.MaxAttempts)
	if err != nil {
		return nil, nil, err
	}
	s.Metrics.retried(len(retried))
	msgs := make([]Outgoing, len(retried))
	ids := make([]string, len(retried))
	for i, src := range retried {
		msgs[i] = s.jobMessage(*job, src, src.Attempts+1, nil, nil)
		ids[i] = src.ID
	}
	if err := s.Publisher.Publish(ctx, msgs); err != nil {
		// Committed as pending_dispatch: the sweeper re-dispatches after the grace period.
		s.Log.Warn("retry dispatch failed; sweeper will retry", "job_id", jobID, "sources", len(ids), "err", err)
	} else if err := s.Store.MarkDispatched(ctx, ids, s.now()); err != nil {
		s.Log.Warn("mark dispatched failed", "job_id", jobID, "err", err)
	}
	return s.Store.GetJob(ctx, owner, jobID)
}

// Purger deletes jobs marked deleting (Phase 8).
type Purger interface {
	SweepDeleted(ctx context.Context, limit int, deleteObjects ObjectDeleter) (int, error)
}

// ObjectDeleter removes a job's objects: everything under prefix plus extra keys, except keep.
type ObjectDeleter func(ctx context.Context, prefix string, extra []string, keep map[string]bool) error

// FollowerDone is a waiting source the sweeper completed from its leader's outcome.
type FollowerDone struct {
	SourceID, JobID string
	Succeeded       bool
	JobHasAI        bool
}

// FollowerSweeper finishes or releases sources waiting for another extraction (Phase 10).
type FollowerSweeper interface {
	SweepFollowers(ctx context.Context, grace time.Duration) (completed []FollowerDone, released int, err error)
}

// SweepOnce runs one leader-elected sweep (H6, plus Phase 8 purge). Returns counts handled.
func (s *Service) SweepOnce(ctx context.Context, sw Sweeper) (dispatched, recovered int, err error) {
	_, err = sw.WithLeaderLock(ctx, func(ctx context.Context) error {
		if fs, ok := sw.(FollowerSweeper); ok {
			done, released, err := fs.SweepFollowers(ctx, s.Settings.DispatchGrace)
			if len(done) > 0 || released > 0 {
				s.Log.Info("waiting sources recovered", "completed", len(done), "released", released)
				s.Metrics.swept("followers_completed", len(done))
				s.Metrics.swept("followers_released", released)
			}
			if err != nil {
				return err
			}
			if s.Publisher != nil && len(done) > 0 {
				s.requestAIForSwept(ctx, done)
			}
		}
		if pg, ok := sw.(Purger); ok {
			var del ObjectDeleter
			if s.Objects != nil {
				del = s.Objects.DeleteExcept
			}
			n, err := pg.SweepDeleted(ctx, 20, del)
			if n > 0 {
				s.Log.Info("extraction jobs purged", "jobs", n)
				s.Metrics.swept("purged", n)
			}
			if err != nil {
				return err
			}
		}
		if ls, ok := sw.(LifecycleStore); ok && s.cleanupDue(s.now()) {
			// Failures are logged and reported (LastCleanup); they never stop dispatch.
			s.RunCleanup(ctx, ls)
		}
		if s.Publisher == nil {
			return nil
		}
		for {
			n, err := sw.SweepPendingDispatch(ctx, s.Settings.DispatchGrace, 100,
				// attempts+1: 1 for new submissions, n+1 for retried sources.
				func(ps PendingSource) Outgoing { return s.jobMessage(ps.Job, ps.Source, ps.Attempts+1, nil, nil) },
				s.Publisher.Publish)
			dispatched += n
			if err != nil || n < 100 {
				if err != nil {
					return err
				}
				break
			}
		}
		if ss, ok := sw.(StaleSweeper); ok {
			n, err := ss.SweepStale(ctx, s.staleAfter(), 100,
				func(ps PendingSource) Outgoing { return s.jobMessage(ps.Job, ps.Source, ps.Attempts+1, nil, nil) },
				s.Publisher.Publish)
			if n > 0 {
				s.Log.Warn("stale sources re-dispatched", "sources", n)
				s.Metrics.swept("stale_recovered", n)
			}
			if err != nil {
				return err
			}
			if n, err := ss.RecomputeStaleJobs(ctx, s.staleAfter(), 100); err != nil {
				return err
			} else if n > 0 {
				s.Log.Warn("stale job status recomputed", "jobs", n)
				s.Metrics.swept("stale_jobs", n)
			}
		}
		for {
			n, err := sw.SweepExpiredLeases(ctx, 100, s.decideLease, s.leaseMessages, s.Publisher.Publish)
			recovered += n
			if err != nil {
				return err
			}
			if n < 100 {
				return nil
			}
		}
	})
	return dispatched, recovered, err
}

// RunSweeper sweeps every SweepInterval until ctx ends.
func (s *Service) RunSweeper(ctx context.Context, sw Sweeper) {
	t := time.NewTicker(s.Settings.SweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sctx, cancel := context.WithTimeout(ctx, s.Settings.SweepInterval)
			t0 := time.Now()
			d, r, err := s.SweepOnce(sctx, sw)
			cancel()
			s.Metrics.sweepDone(time.Since(t0), err)
			s.Metrics.swept("dispatched", d)
			s.Metrics.swept("lease_expired", r)
			if err != nil {
				s.Log.Warn("extraction sweep failed", "err", err)
			} else if d > 0 || r > 0 {
				s.Log.Info("extraction sweep", "dispatched", d, "recovered_leases", r)
			}
		}
	}
}
