package extraction

// Phase 10.2: data lifecycle. Retention policies (all off by default, decision D2) and the
// cleanup of stored objects no result references any more. Runs inside the sweeper's
// leader lock, at most every CleanupInterval.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/jackc/pgx/v5"
)

// ObjectsPrefix holds content-addressed objects (shared by every result of one owner).
const ObjectsPrefix = "extraction/v1/objects/"

// Lifecycle is the retention configuration. Zero values keep everything.
type Lifecycle struct {
	RawDays         int           // delete raw files of results older than this
	VersionsKeep    int           // keep only the newest N version records per document
	ResultsDays     int           // delete whole jobs created longer ago than this
	CleanupInterval time.Duration // how often the cleanup runs
	Grace           time.Duration // unreferenced objects are deleted only after this
}

// CleanupReport is what one cleanup run did.
type CleanupReport struct {
	At              time.Time `json:"at"`
	JobsExpired     int       `json:"jobs_expired"`
	RawExpired      int       `json:"raw_files_expired"`
	VersionsPruned  int       `json:"versions_pruned"`
	ObjectsDeleted  int       `json:"objects_deleted"`
	BytesFreed      int64     `json:"bytes_freed"`
	LegacyDeleted   int       `json:"legacy_objects_deleted"`
	Error           string    `json:"error,omitempty"`
	DurationSeconds float64   `json:"duration_seconds"`
}

// LifecycleStore is the persistence the cleanup needs (implemented by Postgres).
type LifecycleStore interface {
	ExpireJobs(ctx context.Context, before time.Time, limit int) (int, error)
	ExpireRaw(ctx context.Context, before time.Time, limit int) (legacyUnreferenced []string, n int, err error)
	PruneVersions(ctx context.Context, keep, limit int) (int, error)
	ClaimGarbage(ctx context.Context, grace time.Duration, limit int) (keys []string, bytes int64, err error)
	FinishGarbage(ctx context.Context, keys []string) error
}

type cleanupState struct {
	mu   sync.Mutex
	last CleanupReport
	next time.Time
}

// LastCleanup returns the most recent cleanup report of this API process.
func (s *Service) LastCleanup() CleanupReport {
	s.cleanup.mu.Lock()
	defer s.cleanup.mu.Unlock()
	return s.cleanup.last
}

// cleanupDue reports whether a cleanup run should start now (and books the next one).
func (s *Service) cleanupDue(now time.Time) bool {
	s.cleanup.mu.Lock()
	defer s.cleanup.mu.Unlock()
	if now.Before(s.cleanup.next) {
		return false
	}
	iv := s.Settings.Lifecycle.CleanupInterval
	if iv <= 0 {
		iv = time.Hour
	}
	s.cleanup.next = now.Add(iv)
	return true
}

// RunCleanup applies the retention policies and deletes unreferenced objects.
func (s *Service) RunCleanup(ctx context.Context, ls LifecycleStore) CleanupReport {
	start := s.now()
	rep := CleanupReport{At: start}
	lc := s.Settings.Lifecycle
	fail := func(step string, err error) CleanupReport {
		rep.Error = fmt.Sprintf("%s: %v", step, err)
		rep.DurationSeconds = s.now().Sub(start).Seconds()
		s.Log.Warn("cleanup failed", "step", step, "err", err)
		s.recordCleanup(rep)
		return rep
	}
	if lc.ResultsDays > 0 {
		for {
			n, err := ls.ExpireJobs(ctx, start.AddDate(0, 0, -lc.ResultsDays), 100)
			rep.JobsExpired += n
			if err != nil {
				return fail("expire jobs", err)
			}
			if n < 100 {
				break
			}
		}
	}
	if lc.RawDays > 0 {
		for {
			legacy, n, err := ls.ExpireRaw(ctx, start.AddDate(0, 0, -lc.RawDays), 500)
			rep.RawExpired += n
			if err != nil {
				return fail("expire raw files", err)
			}
			// Files stored before content addressing are not in the object registry: delete
			// them directly once no result references them.
			if len(legacy) > 0 && s.Objects != nil {
				if err := s.Objects.DeleteKeys(ctx, legacy); err != nil {
					return fail("delete legacy raw files", err)
				}
				rep.LegacyDeleted += len(legacy)
			}
			if n < 500 {
				break
			}
		}
	}
	if lc.VersionsKeep > 0 {
		for {
			n, err := ls.PruneVersions(ctx, lc.VersionsKeep, 1000)
			rep.VersionsPruned += n
			if err != nil {
				return fail("prune versions", err)
			}
			if n < 1000 {
				break
			}
		}
	}
	if s.Objects != nil {
		grace := lc.Grace
		if grace <= 0 {
			grace = time.Hour
		}
		for {
			keys, bytes, err := ls.ClaimGarbage(ctx, grace, 500)
			if err != nil {
				return fail("claim unreferenced objects", err)
			}
			if len(keys) == 0 {
				break
			}
			if err := s.Objects.DeleteKeys(ctx, keys); err != nil {
				// The rows stay 'deleting'; the next run retries them.
				return fail("delete unreferenced objects", err)
			}
			if err := ls.FinishGarbage(ctx, keys); err != nil {
				return fail("forget deleted objects", err)
			}
			rep.ObjectsDeleted += len(keys)
			rep.BytesFreed += bytes
			if len(keys) < 500 {
				break
			}
		}
	}
	rep.DurationSeconds = s.now().Sub(start).Seconds()
	if rep.JobsExpired+rep.RawExpired+rep.VersionsPruned+rep.ObjectsDeleted+rep.LegacyDeleted > 0 {
		s.Log.Info("cleanup finished", "jobs_expired", rep.JobsExpired, "raw_files_expired", rep.RawExpired,
			"versions_pruned", rep.VersionsPruned, "objects_deleted", rep.ObjectsDeleted, "bytes_freed", rep.BytesFreed,
			"legacy_objects_deleted", rep.LegacyDeleted)
	}
	s.recordCleanup(rep)
	return rep
}

func (s *Service) recordCleanup(rep CleanupReport) {
	s.Metrics.cleaned(rep)
	s.cleanup.mu.Lock()
	s.cleanup.last = rep
	s.cleanup.mu.Unlock()
}

// ---- Postgres ----

// ExpireJobs starts the two-phase delete (Phase 8) for jobs created before the cutoff.
func (p *Postgres) ExpireJobs(ctx context.Context, before time.Time, limit int) (int, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `UPDATE extraction_jobs SET status = 'deleting', delete_requested_at = now(),
			delete_reason = 'retention', updated_at = now()
		WHERE job_id IN (SELECT job_id FROM extraction_jobs WHERE status <> 'deleting' AND created_at < $1
		                 ORDER BY created_at LIMIT $2 FOR UPDATE SKIP LOCKED)
		RETURNING job_id::text`, before, limit)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE extraction_sources SET status = 'cancelled', updated_at = now()
			WHERE job_id = ANY($1::uuid[]) AND status <> 'cancelled'`, ids); err != nil {
			return 0, err
		}
	}
	return len(ids), tx.Commit(ctx)
}

// ExpireRaw clears raw-file references of results extracted before the cutoff. It returns
// the legacy (pre-content-addressing) keys that no result references any more; registered
// objects are left to the garbage collection.
func (p *Postgres) ExpireRaw(ctx context.Context, before time.Time, limit int) ([]string, int, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `WITH c AS (
			SELECT source_id, raw_object_key AS k FROM extraction_results
			 WHERE raw_object_key IS NOT NULL AND extracted_at < $1
			 ORDER BY extracted_at LIMIT $2 FOR UPDATE SKIP LOCKED)
		UPDATE extraction_results r SET raw_object_key = NULL, raw_expired_at = now()
		  FROM c WHERE r.source_id = c.source_id
		RETURNING c.k`, before, limit)
	if err != nil {
		return nil, 0, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, 0, err
	}
	var legacy []string
	seen := map[string]bool{}
	for _, k := range keys {
		if strings.HasPrefix(k, ObjectsPrefix) || seen[k] {
			continue
		}
		seen[k] = true
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM extraction_results WHERE raw_object_key = $1)`,
			k).Scan(&used); err != nil {
			return nil, 0, err
		}
		if !used {
			legacy = append(legacy, k)
		}
	}
	return legacy, len(keys), tx.Commit(ctx)
}

// PruneVersions deletes version records beyond the newest keep per document. The content of
// a pruned version stays as long as its job exists; only the history entry goes.
func (p *Postgres) PruneVersions(ctx context.Context, keep, limit int) (int, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM extraction_versions v USING (
			SELECT document_id, version FROM (
				SELECT document_id, version,
				       row_number() OVER (PARTITION BY document_id ORDER BY version DESC) AS rn
				  FROM extraction_versions) x
			 WHERE x.rn > $1 LIMIT $2) old
		WHERE v.document_id = old.document_id AND v.version = old.version`, keep, limit)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// ClaimGarbage marks objects that no result references and nobody touched within grace as
// 'deleting' (and picks up earlier claims whose deletion did not finish).
func (p *Postgres) ClaimGarbage(ctx context.Context, grace time.Duration, limit int) ([]string, int64, error) {
	rows, err := p.pool.Query(ctx, `UPDATE extraction_objects o SET state = 'deleting'
		WHERE o.object_key IN (
			SELECT c.object_key FROM extraction_objects c
			 WHERE (c.state <> 'deleting' AND c.last_referenced_at < now() - make_interval(secs => $1)
			        OR c.state = 'deleting' AND c.last_referenced_at < now() - make_interval(secs => $1 * 2))
			   AND NOT EXISTS (SELECT 1 FROM extraction_results r WHERE r.raw_object_key = c.object_key)
			   AND NOT EXISTS (SELECT 1 FROM extraction_results r WHERE r.text_object_key = c.object_key)
			   AND NOT EXISTS (SELECT 1 FROM extraction_results r WHERE r.structured_object_key = c.object_key)
			 ORDER BY c.last_referenced_at LIMIT $2 FOR UPDATE SKIP LOCKED)
		RETURNING o.object_key, o.size_bytes`, grace.Seconds(), limit)
	if err != nil {
		return nil, 0, err
	}
	var keys []string
	var total int64
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return nil, 0, err
		}
		keys = append(keys, k)
		total += n
	}
	rows.Close()
	return keys, total, rows.Err()
}

// FinishGarbage forgets objects whose files were deleted.
func (p *Postgres) FinishGarbage(ctx context.Context, keys []string) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM extraction_objects WHERE object_key = ANY($1) AND state = 'deleting'`, keys)
	return err
}

// StorageReport summarizes stored objects and pending deletions (admin view).
type StorageReport struct {
	Objects           int64 `json:"objects"`
	Bytes             int64 `json:"bytes"`
	PendingUploads    int64 `json:"pending_uploads"`
	BeingDeleted      int64 `json:"being_deleted"`
	Unreferenced      int64 `json:"unreferenced"`
	UnreferencedBytes int64 `json:"unreferenced_bytes"`
	JobsDeleting      int64 `json:"jobs_deleting"`
	RawFilesExpired   int64 `json:"raw_files_expired"`
	Documents         int64 `json:"documents"`
	Versions          int64 `json:"versions"`
}

// Storage computes the storage report.
func (p *Postgres) Storage(ctx context.Context) (*StorageReport, error) {
	var r StorageReport
	err := p.pool.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE state = 'live'), coalesce(sum(size_bytes) FILTER (WHERE state = 'live'), 0),
			count(*) FILTER (WHERE state = 'pending'), count(*) FILTER (WHERE state = 'deleting'),
			count(*) FILTER (WHERE state = 'live' AND NOT EXISTS (SELECT 1 FROM extraction_results x
				WHERE o.object_key IN (x.raw_object_key, x.text_object_key, x.structured_object_key))),
			coalesce(sum(size_bytes) FILTER (WHERE state = 'live' AND NOT EXISTS (SELECT 1 FROM extraction_results x
				WHERE o.object_key IN (x.raw_object_key, x.text_object_key, x.structured_object_key))), 0),
			(SELECT count(*) FROM extraction_jobs WHERE status = 'deleting'),
			(SELECT count(*) FROM extraction_results WHERE raw_expired_at IS NOT NULL),
			(SELECT count(*) FROM extraction_documents),
			(SELECT count(*) FROM extraction_versions)
		FROM extraction_objects o`).Scan(&r.Objects, &r.Bytes, &r.PendingUploads, &r.BeingDeleted, &r.Unreferenced,
		&r.UnreferencedBytes, &r.JobsDeleting, &r.RawFilesExpired, &r.Documents, &r.Versions)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// StorageReporter is implemented by Postgres.
type StorageReporter interface {
	Storage(ctx context.Context) (*StorageReport, error)
}

// storage serves GET /v1/admin/storage: admin users only.
func (h *Handler) storage(w http.ResponseWriter, r *http.Request) {
	if p := auth.FromContext(r.Context()); p == nil || p.Role != "admin" {
		httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden, "admin role required"))
		return
	}
	sr, ok := h.Service.Store.(StorageReporter)
	if !ok {
		httpx.WriteError(w, r, httpx.Unavailable("storage report is unavailable", nil))
		return
	}
	rep, err := sr.Storage(r.Context())
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	lc := h.Service.Settings.Lifecycle
	var last *CleanupReport
	if c := h.Service.LastCleanup(); !c.At.IsZero() {
		last = &c
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"storage": rep,
		"retention": map[string]any{
			"raw_days": lc.RawDays, "results_days": lc.ResultsDays, "versions_keep": lc.VersionsKeep,
			"cleanup_interval_s": int(lc.CleanupInterval.Seconds()), "grace_s": int(lc.Grace.Seconds()),
		},
		"last_cleanup": last,
	})
}
