package sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	"github.com/LumeshC/streamscale/pkg/netguard"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrNotFound: no such website or report, or it belongs to someone else.
	ErrNotFound = errors.New("not found")
	// ErrSiteExists: the user already added this website.
	ErrSiteExists = errors.New("website already added")
	// ErrTooManySites and ErrTooManyReports: a per-user limit is reached.
	ErrTooManySites   = errors.New("too many websites")
	ErrTooManyReports = errors.New("too many running reports")
	// ErrReportRunning: the website already has a running report.
	ErrReportRunning = errors.New("a report is already running")
	// ErrNoChecks: this StreamScale cannot check websites regularly.
	ErrNoChecks = errors.New("regular checks are not set up")
)

// Site is a sites row with its latest report.
type Site struct {
	ID, URL, Host, Name string
	CreatedAt           time.Time
	Latest              *Report

	// Visitor tracking (Phase 14).
	Tracking  bool
	TimeZone  string
	LastVisit *time.Time
	Limited   *time.Time // when a visit was last left out because of the daily limit
	Spike     *time.Time // when one network last sent most of the visits (P2-6)
	Expected  *string    // what the start page must contain (Phase 15.2)
	Business  *string    // what the business is, in the owner's words (Phase 15.3)
	Key       string

	Monitor MonitorState // Phase 15.2
	Verify  Verification // P0-2
}

// Report is a site_reports row with its page counts.
type Report struct {
	ID, SiteID, Status, Host string
	EndReason                *string
	PageLimit                int
	Truncated                bool
	CreatedAt, UpdatedAt     time.Time
	CompletedAt              *time.Time
	Counts                   Counts
	Measuring                int      // pages whose load time is still being measured
	Summary                  *Summary // once the report has ended
}

// Counts are a report's addresses by state. Files are listed, not read.
type Counts struct {
	Found    int `json:"found"`
	Read     int `json:"read"`
	Redirect int `json:"redirected"`
	External int `json:"external"`
	Failed   int `json:"failed"`
	NotRead  int `json:"not_read"`
	Waiting  int `json:"waiting"`
	Files    int `json:"files"`
}

// Page is a site_report_pages row.
type Page struct {
	ID                                      int64
	URL, Kind, Status                       string
	Depth, HTTPStatus, FetchMS              *int
	FinalURL, ContentType, Title, ErrorCode *string
	Bytes                                   *int64
	ReadAt                                  *time.Time
	Redirects                               *int
	LinksIn                                 int
	Facts                                   *facts
}

// Postgres stores websites and reports on the API's read-write pool.
type Postgres struct{ pool *pgxpool.Pool }

func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

func (p *Postgres) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, p.pool, fn)
}

// ownerLock orders the calls of one owner that check a per-user limit before they insert.
func ownerLock(ctx context.Context, tx pgx.Tx, owner string) error {
	if err := extraction.LockOwner(ctx, tx, owner); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7420130))`, owner)
	return err
}

// ---- websites ----

// AddSite stores a website for owner.
// Operators (admins, service keys) count as having verified it.
func (p *Postgres) AddSite(ctx context.Context, owner string, s Site, operator bool) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		if err := ownerLock(ctx, tx, owner); err != nil {
			return err
		}
		var n int
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT count(*), COALESCE(bool_or(host = $2), false) FROM sites WHERE owner = $1`,
			owner, s.Host).Scan(&n, &exists); err != nil {
			return err
		}
		if exists {
			return ErrSiteExists
		}
		if n >= maxSites {
			return ErrTooManySites
		}
		if _, err := tx.Exec(ctx, `INSERT INTO sites (site_id, owner, url, host, name, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)`, s.ID, owner, s.URL, s.Host, s.Name, s.CreatedAt); err != nil {
			return err
		}
		return addVerification(ctx, tx, owner, s.Host, operator, s.CreatedAt)
	})
}

// Sites returns the owner's websites by name, or only the one with the given ID.
func (p *Postgres) Sites(ctx context.Context, owner, id string) ([]Site, error) {
	rows, err := p.pool.Query(ctx, `SELECT s.site_id::text, s.url, s.host, s.name, s.created_at,
			s.tracking, s.time_zone, s.last_visit_at, s.visits_limited_at, s.visits_spike_at, s.expected_text, s.business, s.tracking_key, `+monitorCols+`,
			`+verificationCols+`,
			(SELECT r.report_id::text FROM site_reports r WHERE r.site_id = s.site_id ORDER BY r.created_at DESC LIMIT 1)
		FROM sites s LEFT JOIN site_monitors m USING (site_id)`+joinVerification+` WHERE s.owner = $1 AND ($2 = '' OR s.site_id = NULLIF($2, '')::uuid)
		ORDER BY lower(s.name), s.site_id`, owner, id)
	if err != nil {
		return nil, err
	}
	var ids []string
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Site, error) {
		var s Site
		var rep *string
		err := r.Scan(append(append([]any{&s.ID, &s.URL, &s.Host, &s.Name, &s.CreatedAt, &s.Tracking, &s.TimeZone,
			&s.LastVisit, &s.Limited, &s.Spike, &s.Expected, &s.Business, &s.Key}, append(s.Monitor.fields(), s.Verify.fields()...)...), &rep)...)
		if err == nil && rep != nil {
			ids = append(ids, *rep)
		}
		return s, err
	})
	if err != nil || len(ids) == 0 {
		return out, err
	}
	reps, err := p.reports(ctx, `r.owner = $1 AND r.report_id = ANY($2::uuid[])`, owner, ids)
	if err != nil {
		return nil, err
	}
	bySite := map[string]*Report{}
	for i := range reps {
		bySite[reps[i].SiteID] = &reps[i]
	}
	for i := range out {
		out[i].Latest = bySite[out[i].ID]
	}
	return out, nil
}

// SiteChange holds the settings to change; nil leaves one as it is.
type SiteChange struct {
	Name     *string
	TimeZone *string
	Tracking *bool
	NewKey   bool
	Monitor  *bool   // regular checks (Phase 15.2)
	Expected *string // text of the start page; empty: none
	Business *string // Phase 15.3; empty: none
}

// ChangeSite changes the settings of a website. After NewKey, visits with the old key no longer count.
// With a new time zone, the totals of the kept days are computed again; older totals keep their old days.
func (p *Postgres) ChangeSite(ctx context.Context, owner, id string, c SiteChange, keptDays int) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		var zone string
		err := tx.QueryRow(ctx, `SELECT time_zone FROM sites WHERE site_id = $1 AND owner = $2 FOR UPDATE`, id, owner).Scan(&zone)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE sites SET name = COALESCE($2, name), time_zone = COALESCE($3, time_zone),
				tracking = COALESCE($4, tracking),
				tracking_key = CASE WHEN $5 THEN replace(gen_random_uuid()::text, '-', '') ELSE tracking_key END,
				business = CASE WHEN $6::text IS NULL THEN business ELSE NULLIF($6, '') END
			WHERE site_id = $1`, id, c.Name, c.TimeZone, c.Tracking, c.NewKey, c.Business); err != nil {
			return err
		}
		if c.Monitor != nil && *c.Monitor {
			v, err := lockVerification(ctx, tx, owner, id)
			if err != nil {
				return err
			}
			if !v.Full(time.Now()) {
				return ErrUnverified
			}
		}
		if c.Monitor != nil {
			z := zone
			if c.TimeZone != nil {
				z = *c.TimeZone
			}
			if err := setMonitoring(ctx, tx, id, z, *c.Monitor, time.Now().UTC()); err != nil {
				return err
			}
		}
		if c.Expected != nil {
			if err := setExpected(ctx, tx, id, *c.Expected, time.Now().UTC()); err != nil {
				return err
			}
		}
		if c.TimeZone == nil || *c.TimeZone == zone {
			return nil
		}
		if err := moveWeekly(ctx, tx, id, *c.TimeZone, time.Now().UTC()); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO site_days_changed (site_id, day)
			SELECT $1, (now() AT TIME ZONE $2)::date - n FROM generate_series(0, $3::int - 2) n ORDER BY 2
			    ON CONFLICT (site_id, day) DO UPDATE SET version = site_days_changed.version + 1, due_at = now()`,
			id, *c.TimeZone, keptDays)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "22023" { // PostgreSQL does not know the name
			return httpx.InvalidBody(badZone)
		}
		return err
	})
}

// DeleteSite deletes a website with its reports; pages being read are cancelled.
func (p *Postgres) DeleteSite(ctx context.Context, owner, id string) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		// First, like every other change here: an account deletion locks in this order too.
		if err := extraction.LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM sites WHERE site_id = $1 AND owner = $2 FOR UPDATE`, id, owner).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		// Locking the reports waits for a batch that is being created, so its job is seen below.
		rows, err := tx.Query(ctx, `SELECT report_id::text FROM site_reports WHERE site_id = $1 FOR UPDATE`, id)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, r := range ids {
			if err := endJobs(ctx, tx, r); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM sites WHERE site_id = $1`, id)
		return err
	})
}

// ---- reports ----

const reportCols = `r.report_id::text, r.site_id::text, r.status, r.host, r.end_reason, r.page_limit, r.truncated,
	r.created_at, r.updated_at, r.completed_at, c.found, c.read, c.redirect, c.external, c.failed, c.not_read,
	c.waiting, c.files, c.measuring, r.summary`

func (p *Postgres) reports(ctx context.Context, where string, args ...any) ([]Report, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+reportCols+` FROM site_reports r CROSS JOIN LATERAL (
			SELECT count(*) FILTER (WHERE kind = 'page') AS found,
			       count(*) FILTER (WHERE kind = 'page' AND status = 'read') AS read,
			       count(*) FILTER (WHERE kind = 'page' AND status = 'redirect') AS redirect,
			       count(*) FILTER (WHERE kind = 'page' AND status = 'external') AS external,
			       count(*) FILTER (WHERE kind = 'page' AND status = 'failed') AS failed,
			       count(*) FILTER (WHERE kind = 'page' AND status = 'not_read') AS not_read,
			       count(*) FILTER (WHERE kind = 'page' AND status IN ('pending', 'reading')) AS waiting,
			       count(*) FILTER (WHERE kind = 'file') AS files,
			       count(*) FILTER (WHERE kind = 'browser' AND status IN ('pending', 'reading')) AS measuring
			  FROM site_report_pages WHERE report_id = r.report_id) c
		WHERE `+where+` ORDER BY r.created_at DESC, r.report_id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Report, error) {
		var r Report
		c := &r.Counts
		err := row.Scan(&r.ID, &r.SiteID, &r.Status, &r.Host, &r.EndReason, &r.PageLimit, &r.Truncated, &r.CreatedAt,
			&r.UpdatedAt, &r.CompletedAt, &c.Found, &c.Read, &c.Redirect, &c.External, &c.Failed, &c.NotRead,
			&c.Waiting, &c.Files, &r.Measuring, &r.Summary)
		return r, err
	})
}

// Reports returns a website's reports, newest first (at most reportsPerSite are kept).
func (p *Postgres) Reports(ctx context.Context, owner, siteID string) ([]Report, error) {
	var one int
	err := p.pool.QueryRow(ctx, `SELECT 1 FROM sites WHERE site_id = $1 AND owner = $2`, siteID, owner).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return p.reports(ctx, `r.site_id = $1`, siteID)
}

// GetReport returns one report.
func (p *Postgres) GetReport(ctx context.Context, owner, id string) (*Report, error) {
	rs, err := p.reports(ctx, `r.report_id = $1 AND r.owner = $2`, id, owner)
	if err != nil {
		return nil, err
	}
	if len(rs) == 0 {
		return nil, ErrNotFound
	}
	return &rs[0], nil
}

// Pages returns a report's addresses of one kind (” = all) in the order they were found, after the given page ID.
func (p *Postgres) Pages(ctx context.Context, owner, reportID, kind, status string, after int64, limit int) ([]Page, error) {
	if _, err := p.GetReport(ctx, owner, reportID); err != nil {
		return nil, err
	}
	rows, err := p.pool.Query(ctx, `SELECT page_id, url, kind, status, depth, http_status, fetch_ms, final_url,
			content_type, title, error_code, bytes, read_at, redirects, links_in, facts
		FROM site_report_pages
		WHERE report_id = $1 AND (kind = $2 OR ($2 = '' AND kind NOT IN ('probe', 'browser'))) AND ($3 = '' OR status = $3) AND page_id > $4
		ORDER BY page_id LIMIT $5`, reportID, kind, status, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Page, error) {
		var g Page
		err := r.Scan(&g.ID, &g.URL, &g.Kind, &g.Status, &g.Depth, &g.HTTPStatus, &g.FetchMS, &g.FinalURL,
			&g.ContentType, &g.Title, &g.ErrorCode, &g.Bytes, &g.ReadAt, &g.Redirects, &g.LinksIn, &g.Facts)
		return g, err
	})
}

// StartReport creates a running report with its first addresses and drops the website's oldest ones. pages is 0 for
// the usual number, defaultPages. An unverified website gets one report of at most unverifiedPages pages (P0-2).
func (p *Postgres) StartReport(ctx context.Context, owner, siteID, requestID string, policy netguard.Policy,
	pages, defaultPages int, now time.Time, timeout time.Duration) (string, error) {
	return p.startReport(ctx, owner, siteID, requestID, policy, pages, defaultPages, true, now, timeout, nil)
}

// startReport also runs also in the same transaction, if given. free allows the one report of an unverified
// website; reports StreamScale starts itself (weekly) need a verified one.
func (p *Postgres) startReport(ctx context.Context, owner, siteID, requestID string, policy netguard.Policy,
	pages, defaultPages int, free bool, now time.Time, timeout time.Duration, also func(tx pgx.Tx, report string) error) (string, error) {
	id := uuid.NewString()
	return id, p.inTx(ctx, func(tx pgx.Tx) error {
		if err := ownerLock(ctx, tx, owner); err != nil {
			return err
		}
		var start, host string
		err := tx.QueryRow(ctx, `SELECT url, host FROM sites WHERE site_id = $1 AND owner = $2 FOR UPDATE`,
			siteID, owner).Scan(&start, &host)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		v, err := lockVerification(ctx, tx, owner, siteID)
		if err != nil {
			return err
		}
		full := v.Full(now)
		switch {
		case !full && (!free || v.FreeReport != nil):
			return ErrFreeReportUsed
		case !full && pages > unverifiedPages:
			return ErrUnverified
		case !full && pages == 0:
			pages = min(defaultPages, unverifiedPages)
		case pages == 0:
			pages = defaultPages
		}
		var here, all int
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE site_id = $2), count(*) FROM site_reports
			WHERE owner = $1 AND status = 'running'`, owner, siteID).Scan(&here, &all); err != nil {
			return err
		}
		if here > 0 {
			return ErrReportRunning
		}
		if all >= maxRunning {
			return ErrTooManyReports
		}
		a, err := parseAddress(policy, start)
		if err != nil {
			return fmt.Errorf("stored website address: %w", err)
		}
		a.Kind = kindPage // also when it looks like a file: the user said so
		if _, err := tx.Exec(ctx, `INSERT INTO site_reports (report_id, site_id, owner, host, page_limit, request_id,
				created_at, updated_at, deadline_at)
			VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7, $7, $8)`,
			id, siteID, owner, host, pages, requestID, now, now.Add(timeout)); err != nil {
			return err
		}
		zero := 0
		first := []found{{address: a, Depth: &zero}}
		if sm, err := sitemapOf(policy, a); err == nil {
			first = append(first, found{address: sm})
		}
		if err := insertFound(ctx, tx, id, first); err != nil {
			return err
		}
		if !full {
			if _, err := tx.Exec(ctx, `UPDATE site_verifications v SET free_report_at = $3 FROM sites s
				WHERE s.site_id = $1 AND s.owner = $2 AND v.owner = s.owner AND v.host = s.host`, siteID, owner, now); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM site_reports WHERE site_id = $1 AND status <> 'running' AND report_id NOT IN (
			SELECT report_id FROM site_reports WHERE site_id = $1 ORDER BY created_at DESC, report_id LIMIT $2)`,
			siteID, reportsPerSite)
		if err == nil && also != nil {
			err = also(tx, id)
		}
		return err
	})
}

// CancelReport ends a running report. What was read stays. ended is false if it had already ended.
func (p *Postgres) CancelReport(ctx context.Context, policy netguard.Policy, owner, id string) (ended bool, err error) {
	err = p.inTx(ctx, func(tx pgx.Tx) error {
		// First, like every other change here: an account deletion locks in this order too.
		if err := extraction.LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM site_reports WHERE report_id = $1 AND owner = $2 FOR UPDATE`,
			id, owner).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || status != reportRunning {
			return err
		}
		ended = true
		return finish(ctx, tx, policy, id, reportCancelled, endCancelled)
	})
	return ended && err == nil, err
}

// endJobs cancels what a report is still reading and marks its jobs for the purge. Leases stay: the
// purge waits for a worker that is in the middle of a page.
func endJobs(ctx context.Context, tx pgx.Tx, reportID string) error {
	if _, err := tx.Exec(ctx, `UPDATE extraction_sources s SET status = 'cancelled', updated_at = now()
		FROM extraction_jobs j WHERE j.job_id = s.job_id AND j.report_id = $1
		  AND s.status NOT IN ('succeeded', 'failed', 'cancelled')`, reportID); err != nil {
		return fmt.Errorf("cancel pages: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE extraction_jobs SET status = 'deleting', delete_requested_at = now(),
			delete_reason = 'site_report', updated_at = now()
		WHERE report_id = $1 AND status <> 'deleting'`, reportID); err != nil {
		return fmt.Errorf("end jobs: %w", err)
	}
	return nil
}

// finish ends a report: whatever was not read by now stays unread, and the checks run on the rest.
func finish(ctx context.Context, tx pgx.Tx, policy netguard.Policy, id, status, reason string) error {
	if err := endJobs(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE site_report_pages SET status = 'not_read'
		WHERE report_id = $1 AND status IN ('pending', 'reading')`, id); err != nil {
		return err
	}
	summary, err := saveFindings(ctx, tx, policy, id)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE site_reports SET status = $2, end_reason = $3, summary = $4, completed_at = now(),
		updated_at = now() WHERE report_id = $1`, id, status, reason, summary)
	return err
}

// saveFindings runs the checks over everything the report knows and stores what they find.
func saveFindings(ctx context.Context, tx pgx.Tx, policy netguard.Policy, id string) (*Summary, error) {
	rows, err := tx.Query(ctx, `SELECT page_id, url, url_key, kind, depth, status, http_status, final_url, fetch_ms,
			error_code, redirects, links_in, linked_from, facts
		FROM site_report_pages WHERE report_id = $1 ORDER BY page_id`, id)
	if err != nil {
		return nil, err
	}
	pages, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (auditRow, error) {
		var g auditRow
		err := r.Scan(&g.ID, &g.URL, &g.Key, &g.Kind, &g.Depth, &g.Status, &g.HTTPStatus, &g.FinalURL, &g.FetchMS,
			&g.ErrorCode, &g.Redirects, &g.LinksIn, &g.LinkedFrom, &g.Facts)
		return g, err
	})
	if err != nil {
		return nil, fmt.Errorf("load pages for the checks: %w", err)
	}
	found, summary := audit(policy, pages, time.Now())
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"site_report_findings"},
		[]string{"report_id", "check_id", "severity", "page_id", "details"},
		pgx.CopyFromSlice(len(found), func(i int) ([]any, error) {
			f := found[i]
			var page any
			if f.PageID != 0 {
				page = f.PageID
			}
			if f.Details == nil {
				f.Details = map[string]any{}
			}
			rid, err := uuid.Parse(id)
			return []any{rid, f.Check, checkByID[f.Check].Severity, page, f.Details}, err
		}))
	if err != nil {
		return nil, fmt.Errorf("save findings: %w", err)
	}
	return &summary, nil
}

// Finding is a site_report_findings row with the address it concerns (nil: the whole website).
type Finding struct {
	ID              int64
	Check, Severity string
	URL             *string
	Details         map[string]any
}

// Findings returns an ended report's findings, most important groups first, after the given ID.
// limit 0 returns all.
func (p *Postgres) Findings(ctx context.Context, reportID, check, severity string, after int64, limit int) ([]Finding, error) {
	rows, err := p.pool.Query(ctx, `SELECT f.finding_id, f.check_id, f.severity, g.url, f.details
		FROM site_report_findings f LEFT JOIN site_report_pages g ON g.page_id = f.page_id
		WHERE f.report_id = $1 AND ($2 = '' OR f.check_id = $2) AND ($3 = '' OR f.severity = $3) AND f.finding_id > $4
		ORDER BY f.finding_id LIMIT NULLIF($5, 0)`, reportID, check, severity, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Finding, error) {
		var f Finding
		err := r.Scan(&f.ID, &f.Check, &f.Severity, &f.URL, &f.Details)
		return f, err
	})
}

// ---- the scan ----

// Due returns running reports with something to do: pages came back, none is being read, or time is up.
func (p *Postgres) Due(ctx context.Context) ([]string, error) {
	rows, err := p.pool.Query(ctx, `SELECT r.report_id::text FROM site_reports r
		WHERE r.status = 'running' AND (r.deadline_at <= now()
		  OR NOT EXISTS (SELECT 1 FROM site_report_pages g WHERE g.report_id = r.report_id AND g.status = 'reading')
		  OR EXISTS (SELECT 1 FROM site_report_pages g LEFT JOIN extraction_sources s ON s.source_id = g.source_id
		             WHERE g.report_id = r.report_id AND g.status = 'reading'
		               AND (s.source_id IS NULL OR s.status IN ('succeeded', 'failed', 'cancelled'))))
		ORDER BY r.updated_at LIMIT 200`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Batch is a created extraction job that still has to be dispatched.
type Batch struct {
	Job     extraction.Job
	Sources []extraction.Source
}

// Step is what Advance did.
type Step struct {
	Taken int           // pages whose outcome was taken over
	Batch *Batch        // pages to read next
	End   string        // why the report ended, if it did
	Took  time.Duration // from the start of an ended report
	Pages int           // the report's page limit (P1-2: its objective depends on its size)
}

// Advance moves one report on: it takes over the outcomes of finished pages, adds the addresses they
// link to, and creates the next batch or ends the report. Everything happens in one transaction, so
// a crash at any point neither loses a page nor reads it twice. A report that another API process is
// working on, or that has ended meanwhile, is left alone.
func (p *Postgres) Advance(ctx context.Context, policy netguard.Policy, id string, measured int, now time.Time) (Step, error) {
	var st Step
	err := p.inTx(ctx, func(tx pgx.Tx) error {
		st = Step{}
		var owner string
		err := tx.QueryRow(ctx, `SELECT owner FROM site_reports WHERE report_id = $1`, id).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Before the report's own lock: a user deletion locks in this order too.
		if err := extraction.LockOwner(ctx, tx, owner); errors.Is(err, extraction.ErrOwnerGone) {
			return nil // the report goes with the account
		} else if err != nil {
			return err
		}
		var host, requestID string
		var limit int
		var deadline, started time.Time
		err = tx.QueryRow(ctx, `SELECT host, page_limit, deadline_at, created_at, COALESCE(request_id, '') FROM site_reports
			WHERE report_id = $1 AND status = 'running' FOR UPDATE SKIP LOCKED`, id).Scan(&host, &limit, &deadline, &started, &requestID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		st.Took, st.Pages = now.Sub(started), limit
		if !now.Before(deadline) {
			if st.End, err = endAtDeadline(ctx, tx, id); err != nil {
				return err
			}
			return finish(ctx, tx, policy, id, reportCompleted, st.End)
		}
		outcomes, refused, startOpen, err := loadOutcomes(ctx, tx, id)
		if err != nil {
			return err
		}
		startAgain, err := readAgain(ctx, tx, refused)
		if err != nil {
			return err
		}
		startOpen = startOpen || startAgain
		if startOpen {
			// Until the start page has answered, it is not certain which host the website is on.
			outcomes = nil
		}
		var fs []found
		var links []link
		for _, o := range outcomes {
			v := judge(policy, host, o)
			if v.Host != "" {
				host = v.Host
				if _, err := tx.Exec(ctx, `UPDATE site_reports SET host = $2 WHERE report_id = $1`, id, host); err != nil {
					return err
				}
			}
			page, err := saveOutcome(ctx, tx, id, o, v)
			if err != nil {
				return err
			}
			if page != 0 && o.Row.Kind == kindPage {
				for _, f := range v.Found {
					if f.Kind == kindPage || f.Kind == kindFile {
						links = append(links, link{page, f.Key})
					}
				}
			}
			if o.Start && v.Status != pageRead && v.Status != pageRedirect {
				st.End = endStartPage
			}
			fs = append(fs, v.Found...)
		}
		st.Taken = len(outcomes) + len(refused)
		if st.End != "" {
			return finish(ctx, tx, policy, id, reportFailed, st.End)
		}
		if err := addFound(ctx, tx, id, fs); err != nil {
			return err
		}
		if err := countLinks(ctx, tx, id, links); err != nil {
			return err
		}
		if st.Taken > 0 {
			if err := retireJobs(ctx, tx, id); err != nil {
				return err
			}
		}
		s := state{Limit: limit}
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'reading'),
				count(*) FILTER (WHERE kind IN ('page', 'file') AND source_id IS NOT NULL AND status <> 'not_read')
			FROM site_report_pages WHERE report_id = $1`, id).Scan(&s.Reading, &s.Used); err != nil {
			return err
		}
		if s.Pending, err = loadRows(ctx, tx, id, `AND status = 'pending'`); err != nil {
			return err
		}
		switch {
		case startAgain: // before anything else
			s.Pending = slices.DeleteFunc(s.Pending, func(r row) bool { return !isStart(r) })
		case startOpen && s.Reading > 0:
			return nil // everything else waits for the start page
		}
		read, end := next(s)
		measure := false
		if end != "" {
			// Everything was read. The most important pages are measured before the report ends.
			if read, err = addMeasurements(ctx, tx, id, measured); err != nil {
				return err
			}
			if measure = len(read) > 0; !measure {
				st.End = end
				return finish(ctx, tx, policy, id, reportCompleted, end)
			}
		}
		if len(read) > 0 {
			if st.Batch, err = createBatch(ctx, tx, id, owner, requestID, read, measure, now); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE site_reports SET updated_at = now(), batches = batches + $2 WHERE report_id = $1`,
			id, min(len(read), 1))
		return err
	})
	if err != nil {
		return Step{}, err
	}
	return st, nil
}

// addMeasurements adds the rows that measure up to n pages in a browser: the start page and the pages that
// most pages link to, without those that customers rarely open. Nothing once it has been done.
func addMeasurements(ctx context.Context, tx pgx.Tx, id string, n int) ([]row, error) {
	if n <= 0 {
		return nil, nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO site_report_pages (report_id, url, url_key, path_key, kind, depth, status)
		SELECT $1, COALESCE(g.final_url, g.url), g.url_key, g.path_key, 'browser', g.depth, 'pending'
		FROM site_report_pages g
		WHERE g.report_id = $1 AND g.kind = 'page' AND g.status = 'read' AND g.facts IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM site_report_pages WHERE report_id = $1 AND kind = 'browser')
		  AND (g.depth = 0 OR (g.facts->>'noindex' IS DISTINCT FROM 'true' AND NOT EXISTS (
			SELECT 1 FROM site_report_pages l, jsonb_each_text(l.facts->'customer'->'links') t
			WHERE l.report_id = $1 AND l.kind = 'page' AND t.key IN ('privacy', 'terms', 'legal') AND t.value = g.url)))
		ORDER BY g.depth = 0 DESC NULLS LAST, g.links_in DESC, g.depth NULLS LAST, g.page_id LIMIT $2`, id, n)
	if err != nil {
		return nil, fmt.Errorf("add measurements: %w", err)
	}
	return loadRows(ctx, tx, id, `AND kind = 'browser' AND status = 'pending'`)
}

// endAtDeadline tells why a report ends whose time is up. If only measurements were left, its pages had
// been read as far as they would ever be.
func endAtDeadline(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var measuring, waiting bool
	err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or(kind = 'browser'), false),
			COALESCE(bool_or(kind = 'page' AND status = 'pending'), false)
		FROM site_report_pages WHERE report_id = $1`, id).Scan(&measuring, &waiting)
	switch {
	case err != nil:
		return "", err
	case !measuring:
		return endTimeLimit, nil
	case waiting:
		return endPageLimit, nil
	}
	return endAllRead, nil
}

// isStart reports whether an address is the start page: only it is ever read at depth 0. What it
// redirects to counts as read at once.
func isStart(r row) bool { return r.Kind == kindPage && r.Depth != nil && *r.Depth == 0 }

// readAgain puts pages back that StreamScale's own limit for the website refused: the website was
// never asked, so this says nothing about the page. The report's time limit bounds the repetitions.
func readAgain(ctx context.Context, tx pgx.Tx, refused []row) (start bool, err error) {
	if len(refused) == 0 {
		return false, nil
	}
	ids := make([]int64, len(refused))
	for i, r := range refused {
		ids[i] = r.ID
		start = start || isStart(r)
	}
	_, err = tx.Exec(ctx, `UPDATE site_report_pages SET status = 'pending', source_id = NULL WHERE page_id = ANY($1)`, ids)
	return start, err
}

// loadOutcomes returns what has come back since the last step, the start page first, and the pages
// that StreamScale itself refused to ask for. startOpen: the start page has not answered yet.
func loadOutcomes(ctx context.Context, tx pgx.Tx, id string) (out []outcome, refused []row, startOpen bool, err error) {
	rows, err := tx.Query(ctx, `SELECT g.page_id, g.url, g.url_key, g.kind, g.depth, g.source_id::text,
			s.status, s.final_url, s.source_type, s.content_type, s.last_error_code, a.http_status, a.fetch_ms,
			a.bytes_fetched, r.title, r.metadata->'sitemaps', r.metadata->'audit'
		FROM site_report_pages g
		LEFT JOIN extraction_sources s ON s.source_id = g.source_id
		LEFT JOIN extraction_results r ON r.source_id = g.source_id
		LEFT JOIN LATERAL (SELECT http_status, fetch_ms, bytes_fetched FROM extraction_attempts
			WHERE source_id = g.source_id ORDER BY attempt DESC LIMIT 1) a ON true
		WHERE g.report_id = $1 AND g.status = 'reading'
		ORDER BY g.depth NULLS LAST, g.page_id`, id)
	if err != nil {
		return nil, nil, false, err
	}
	var sources []string
	at := map[string]int{}
	for rows.Next() {
		var o outcome
		var status, sourceType *string
		var sitemaps []byte
		if err := rows.Scan(&o.Row.ID, &o.Row.URL, &o.Row.Key, &o.Row.Kind, &o.Row.Depth, &o.Row.Source, &status,
			&o.FinalURL, &sourceType, &o.ContentType, &o.ErrorCode, &o.HTTPStatus, &o.FetchMS, &o.Bytes, &o.Title,
			&sitemaps, &o.Facts); err != nil {
			rows.Close()
			return nil, nil, false, err
		}
		o.Start = isStart(o.Row)
		switch {
		case status == nil || *status == contract.SourceCancelled:
		case *status == contract.SourceSucceeded:
			o.Succeeded = true
			o.HTML = isHTML(sourceType)
			o.ErrorCode = nil
		case *status == contract.SourceFailed && o.ErrorCode != nil && *o.ErrorCode == "egress_rate_limited" &&
			o.Row.Kind != kindBrowser: // a measurement is not worth waiting for
			refused = append(refused, o.Row)
			continue
		case *status == contract.SourceFailed:
			o.Failed = true
		default:
			startOpen = startOpen || o.Start
			continue // still being read
		}
		if o.Start && sitemaps != nil {
			if err := json.Unmarshal(sitemaps, &o.Sitemaps); err != nil {
				rows.Close()
				return nil, nil, false, fmt.Errorf("sitemaps of the start page: %w", err)
			}
		}
		if o.Succeeded {
			at[*o.Row.Source] = len(out)
			sources = append(sources, *o.Row.Source)
		}
		out = append(out, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil || startOpen || len(sources) == 0 {
		return out, refused, startOpen, err
	}
	rows, err = tx.Query(ctx, `SELECT source_id::text, url FROM extracted_links
		WHERE source_id = ANY($1::uuid[]) AND kind IN ('anchor', 'next', 'prev') ORDER BY source_id, position`, sources)
	if err != nil {
		return nil, nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var src, u string
		if err := rows.Scan(&src, &u); err != nil {
			return nil, nil, false, err
		}
		o := &out[at[src]]
		o.Links = append(o.Links, u)
	}
	return out, refused, false, rows.Err()
}

// saveOutcome stores what became of one address and, for a redirect, of the page it leads to. It
// returns the row that holds the content; 0 if that page is read separately.
func saveOutcome(ctx context.Context, tx pgx.Tx, id string, o outcome, v verdict) (int64, error) {
	var redirects *int
	own := o.Facts // facts belong to the page they describe
	if o.Facts != nil {
		redirects = &o.Facts.Redirects
		o.Facts.ExternalLinks = v.External
	}
	if v.Status != pageRead {
		own = nil
	}
	if _, err := tx.Exec(ctx, `UPDATE site_report_pages SET status = $2, kind = $3, http_status = $4, final_url = $5,
			content_type = $6, title = $7, fetch_ms = $8, bytes = $9, error_code = $10, redirects = $11,
			facts = $12, read_at = now()
		WHERE page_id = $1`, o.Row.ID, v.Status, v.Kind, o.HTTPStatus, o.FinalURL, o.ContentType, o.Title, o.FetchMS,
		o.Bytes, o.ErrorCode, redirects, own); err != nil {
		return 0, fmt.Errorf("save page: %w", err)
	}
	if v.Target == nil {
		return o.Row.ID, nil
	}
	t := v.Target
	// A page that is already read, or being read, stays as it is.
	var page int64
	err := tx.QueryRow(ctx, `INSERT INTO site_report_pages AS g (report_id, url, url_key, path_key, kind, depth,
			status, http_status, final_url, content_type, title, fetch_ms, bytes, facts, read_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'read', $7, $2, $8, $9, $10, $11, $12, now())
		ON CONFLICT (report_id, md5(url_key), kind) DO UPDATE SET status = 'read', http_status = EXCLUDED.http_status,
			final_url = EXCLUDED.final_url, content_type = EXCLUDED.content_type, title = EXCLUDED.title,
			fetch_ms = EXCLUDED.fetch_ms, bytes = EXCLUDED.bytes, facts = EXCLUDED.facts, read_at = EXCLUDED.read_at,
			depth = LEAST(g.depth, EXCLUDED.depth)
		WHERE g.status = 'pending' RETURNING page_id`, id, t.URL, t.Key, t.Path, t.Kind, o.Row.Depth, o.HTTPStatus,
		o.ContentType, o.Title, o.FetchMS, o.Bytes, o.Facts).Scan(&page)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("save redirect target: %w", err)
	}
	return page, nil
}

// link is a link from a page (by row) to an address of the website (by key).
type link struct {
	from int64
	to   string
}

// countLinks notes for every linked address how many pages link to it, and the first of them.
func countLinks(ctx context.Context, tx pgx.Tx, id string, links []link) error {
	if len(links) == 0 {
		return nil
	}
	from, to := make([]int64, len(links)), make([]string, len(links))
	for i, l := range links {
		from[i], to[i] = l.from, l.to
	}
	_, err := tx.Exec(ctx, `UPDATE site_report_pages g
		SET links_in = g.links_in + u.n, linked_from = (g.linked_from || u.ids)[1:$4]
		FROM (SELECT key, count(DISTINCT page) AS n, array_agg(DISTINCT page) AS ids
		      FROM unnest($2::bigint[], $3::text[]) AS l(page, key) GROUP BY key) u
		WHERE g.report_id = $1 AND md5(g.url_key) = md5(u.key) AND g.url_key = u.key AND g.kind IN ('page', 'file')`,
		id, from, to, maxLinkedFrom)
	if err != nil {
		return fmt.Errorf("count links: %w", err)
	}
	return nil
}

func loadRows(ctx context.Context, tx pgx.Tx, id, filter string) ([]row, error) {
	rows, err := tx.Query(ctx, `SELECT page_id, url, url_key, path_key, kind, depth, status FROM site_report_pages
		WHERE report_id = $1 `+filter+` ORDER BY page_id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var g row
		err := r.Scan(&g.ID, &g.URL, &g.Key, &g.Path, &g.Kind, &g.Depth, &g.Status)
		return g, err
	})
}

// addFound adds new addresses to the report and shortens the distance of waiting ones.
func addFound(ctx context.Context, tx pgx.Tx, id string, fs []found) error {
	if len(fs) == 0 {
		return nil
	}
	rows, err := loadRows(ctx, tx, id, "")
	if err != nil {
		return err
	}
	insert, closer, truncated := newKnown(rows).merge(fs)
	if err := insertFound(ctx, tx, id, insert); err != nil {
		return err
	}
	for pid, d := range closer {
		if _, err := tx.Exec(ctx, `UPDATE site_report_pages SET depth = $2 WHERE page_id = $1`, pid, d); err != nil {
			return err
		}
	}
	if truncated {
		_, err = tx.Exec(ctx, `UPDATE site_reports SET truncated = true WHERE report_id = $1`, id)
	}
	return err
}

func insertFound(ctx context.Context, tx pgx.Tx, id string, fs []found) error {
	if len(fs) == 0 {
		return nil
	}
	n := len(fs)
	urls, keys, paths, kinds := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	depths := make([]*int, n)
	for i, f := range fs {
		urls[i], keys[i], paths[i], kinds[i], depths[i] = f.URL, f.Key, f.Path, f.Kind, f.Depth
	}
	_, err := tx.Exec(ctx, `INSERT INTO site_report_pages (report_id, url, url_key, path_key, kind, depth, status)
		SELECT $1, u.url, u.key, u.path, u.kind, u.depth, CASE WHEN u.kind = 'file' THEN 'not_read' ELSE 'pending' END
		FROM unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::int[]) WITH ORDINALITY
		     AS u(url, key, path, kind, depth, n)
		ORDER BY u.n
		ON CONFLICT (report_id, md5(url_key), kind) DO NOTHING`, id, urls, keys, paths, kinds, depths)
	if err != nil {
		return fmt.Errorf("add addresses: %w", err)
	}
	return nil
}

// retireJobs marks the batches whose pages were all taken over for the purge: the report keeps the
// facts, the extraction's own copy (files, text, links) is no longer needed.
func retireJobs(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `UPDATE extraction_jobs j SET status = 'deleting', delete_requested_at = now(),
			delete_reason = 'site_report', updated_at = now()
		WHERE j.report_id = $1 AND j.status <> 'deleting' AND NOT EXISTS (
			SELECT 1 FROM extraction_sources s JOIN site_report_pages g ON g.source_id = s.source_id AND g.status = 'reading'
			WHERE s.job_id = j.job_id AND g.report_id = $1)`, id)
	if err != nil {
		return fmt.Errorf("retire jobs: %w", err)
	}
	return nil
}

// createBatch stores the extraction job that reads the given addresses.
func createBatch(ctx context.Context, tx pgx.Tx, id, owner, requestID string, read []row, measure bool,
	now time.Time) (*Batch, error) {
	b := &Batch{Job: extraction.Job{ID: uuid.NewString(), Owner: owner, APIKeyID: contract.SiteReportCredential,
		RequestHash: "site-report", Status: contract.JobQueued, Profile: "generic", RenderMode: "auto",
		Options:     contract.Options{Measure: measure},
		SourceCount: len(read), RequestID: requestID, CreatedAt: now, UpdatedAt: now, ReportID: id}}
	pages, sources := make([]int64, len(read)), make([]string, len(read))
	for i, r := range read {
		// No document key: the page is always fetched, and it does not become one of the user's documents.
		b.Sources = append(b.Sources, extraction.Source{ID: uuid.NewString(), JobID: b.Job.ID, Position: i,
			SubmittedURL: r.URL, NormalizedURL: r.URL, Status: contract.SourcePendingDispatch, MaxAttempts: maxAttempts,
			CreatedAt: now, UpdatedAt: now, CanonicalURL: r.URL, Refresh: true})
		pages[i], sources[i] = r.ID, b.Sources[i].ID
	}
	if _, _, err := extraction.InsertJob(ctx, tx, b.Job, b.Sources, 0); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE site_report_pages g SET status = 'reading', source_id = u.source
		FROM unnest($1::bigint[], $2::uuid[]) AS u(page, source) WHERE g.page_id = u.page`, pages, sources); err != nil {
		return nil, fmt.Errorf("assign pages: %w", err)
	}
	return b, nil
}
