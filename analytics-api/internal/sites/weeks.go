package sites

// Phase 15.2: the weekly report: an ordinary report every Monday and what got better or worse.

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"math"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/jackc/pgx/v5"
)

// From when on a difference between two weeks is worth a word. The limits are StreamScale's own.
const (
	uptimeStep = 0.1 // percentage points
	slowerPart = 0.2
	answerStep = 100 // ms
	loadStep   = 500 // ms
)

// Digest sums up one week.
type Digest struct {
	Uptime      Uptime       `json:"uptime"`
	Before      *Uptime      `json:"before"` // the week before; nil: not watched then
	Outages     int          `json:"outages"`
	DownSeconds int          `json:"down_seconds"`
	Report      *weekReport  `json:"report"` // nil: the report was deleted or cancelled
	Changes     []weekChange `json:"changes"`
}

type weekReport struct {
	Status   string     `json:"status"`
	Checked  int        `json:"checked_pages"`
	Problems int        `json:"problems"`
	Warnings int        `json:"warnings"`
	Since    *time.Time `json:"compared_with"` // the previous report; nil: nothing to compare with
	New      int        `json:"new"`
	Resolved int        `json:"resolved"`
	PhoneMS  *int64     `json:"phone_ms"` // start page: main content visible on a phone
	PhoneOld *int64     `json:"phone_ms_before"`
}

// weekChange is one thing that got better or worse.
type weekChange struct {
	Item   string   `json:"item"` // uptime, response, load_time, findings
	Change string   `json:"change"`
	Now    float64  `json:"now"`
	Before *float64 `json:"before"`
}

// Week is a site_weeks row.
type Week struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	ReportID *string   `json:"report_id"`
	Digest   *Digest   `json:"digest"` // nil: the week's report is still running
}

// monday returns the beginning of the week that now is in.
func monday(zone string, now time.Time) time.Time {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	l := now.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day()-(int(l.Weekday())+6)%7, 0, 0, 0, 0, loc)
}

// nextWeekly returns when the next weekly report of a website starts: on a Monday between 3 and 5 in its time
// zone, always at the same time, and not with those of all others.
func nextWeekly(site, zone string, now time.Time) time.Time {
	h := fnv.New32a()
	_, _ = h.Write([]byte(site))
	minutes := int(h.Sum32() % 120)
	m := monday(zone, now)
	t := time.Date(m.Year(), m.Month(), m.Day(), 3, minutes, 0, 0, m.Location())
	if !t.After(now) {
		t = time.Date(m.Year(), m.Month(), m.Day()+7, 3, minutes, 0, 0, m.Location())
	}
	return t.UTC()
}

// moveWeekly plans the next weekly report again after the time zone changed; a day's distance keeps the same week
// from being reported twice.
func moveWeekly(ctx context.Context, tx pgx.Tx, site, zone string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE site_monitors SET next_report_at = $2 WHERE site_id = $1 AND enabled`,
		site, nextWeekly(site, zone, now.Add(24*time.Hour)))
	return err
}

// errNotDue: another process was faster, or the checks were switched off.
var errNotDue = errors.New("weekly report not due")

// weekly starts the weekly reports that are due and sums up the weeks whose report has ended.
func (m *Monitor) weekly(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	now := m.time()
	due, err := m.Store.dueWeeks(ctx, now)
	if err != nil {
		return err
	}
	for _, d := range due {
		pages := d.pages
		if pages == 0 {
			pages = m.Pages
		}
		id, err := m.Store.startReport(ctx, d.owner, d.site, "", m.Policy, pages, m.Pages, false, now, m.Timeout,
			func(tx pgx.Tx, report string) error { return planWeek(ctx, tx, d.site, d.zone, report, now) })
		switch {
		case err == nil:
			m.Metrics.start()
			m.Log.Info("weekly site report started", "report_id", id, "site_id", d.site)
		case errors.Is(err, errNotDue), errors.Is(err, ErrNotFound), errors.Is(err, extraction.ErrOwnerGone),
			errors.Is(err, ErrFreeReportUsed), errors.Is(err, ErrUnverified): // P0-2: the checks are about to be switched off
		case errors.Is(err, ErrReportRunning), errors.Is(err, ErrTooManyReports):
			if err := m.Store.postponeWeek(ctx, d.site, now); err != nil {
				return err
			}
		default:
			return err
		}
	}
	open, err := m.Store.openWeeks(ctx)
	if err != nil {
		return err
	}
	for _, w := range open {
		if err := m.Store.sumUp(ctx, w, m.Every); err != nil {
			return err
		}
	}
	return nil
}

type dueWeek struct {
	site, owner, zone string
	pages             int
}

func (p *Postgres) dueWeeks(ctx context.Context, now time.Time) ([]dueWeek, error) {
	rows, err := p.pool.Query(ctx, `SELECT s.site_id::text, s.owner, s.time_zone, COALESCE((SELECT r.page_limit FROM site_reports r
			WHERE r.site_id = s.site_id ORDER BY r.created_at DESC LIMIT 1), 0)
		FROM site_monitors m JOIN sites s USING (site_id)
		WHERE m.enabled AND m.next_report_at <= $1 ORDER BY m.next_report_at LIMIT $2`, now, stepsPerRound)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (d dueWeek, err error) {
		return d, r.Scan(&d.site, &d.owner, &d.zone, &d.pages)
	})
}

// planWeek records the week before now with its report and plans the next one, all with the report itself.
func planWeek(ctx context.Context, tx pgx.Tx, site, zone, report string, now time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE site_monitors SET next_report_at = $3 WHERE site_id = $1 AND enabled AND next_report_at <= $2`,
		site, now, nextWeekly(site, zone, now))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNotDue
	}
	to := monday(zone, now)
	from := time.Date(to.Year(), to.Month(), to.Day()-7, 0, 0, 0, 0, to.Location())
	_, err = tx.Exec(ctx, `INSERT INTO site_weeks (site_id, from_at, to_at, report_id) VALUES ($1, $2, $3, $4)
		ON CONFLICT (site_id, from_at) DO UPDATE SET to_at = $3, report_id = $4, digest = NULL`, site, from.UTC(), to.UTC(), report)
	return err
}

// postponeWeek tries again in 5 minutes, unless another process has just started the report and planned the next.
func (p *Postgres) postponeWeek(ctx context.Context, site string, now time.Time) error {
	_, err := p.pool.Exec(ctx, `UPDATE site_monitors SET next_report_at = $3 WHERE site_id = $1 AND next_report_at <= $2`,
		site, now, now.Add(5*time.Minute))
	return err
}

type openWeek struct {
	site, owner string
	Week
}

// openWeeks returns weeks whose report has ended but that are not summed up.
func (p *Postgres) openWeeks(ctx context.Context) ([]openWeek, error) {
	rows, err := p.pool.Query(ctx, `SELECT s.site_id::text, s.owner, w.from_at, w.to_at, w.report_id::text
		FROM site_weeks w JOIN sites s USING (site_id) LEFT JOIN site_reports r USING (report_id)
		WHERE w.digest IS NULL AND r.status IS DISTINCT FROM 'running' LIMIT $1`, stepsPerRound)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (w openWeek, err error) {
		return w, r.Scan(&w.site, &w.owner, &w.From, &w.To, &w.ReportID)
	})
}

// sumUp writes the digest of a week. Two processes would write the same.
func (p *Postgres) sumUp(ctx context.Context, w openWeek, every time.Duration) error {
	var d Digest
	now, err := p.uptime(ctx, w.site, w.From, w.To, 1, every)
	if err != nil {
		return err
	}
	before, err := p.uptime(ctx, w.site, w.From.Add(-7*24*time.Hour), w.From, 1, every)
	if err != nil {
		return err
	}
	d.Uptime = now[0].Uptime
	if b := before[0].Uptime; b.Up+b.Down > 0 {
		d.Before = &b
	}
	outages, err := p.outages(ctx, w.site, w.From, w.To, 10_000)
	if err != nil {
		return err
	}
	d.Outages, d.DownSeconds = len(outages), int(downtime(outages, w.From, w.To).Seconds())
	if w.ReportID != nil {
		cur, prev, c, err := p.Compare(ctx, w.owner, *w.ReportID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil && cur.Status != reportCancelled && cur.Summary != nil {
			d.Report = newWeekReport(cur, prev, c)
		}
	}
	d.Changes = d.changes()
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `UPDATE site_weeks SET digest = $3 WHERE site_id = $1 AND from_at = $2 AND digest IS NULL
		AND report_id IS NOT DISTINCT FROM $4::uuid`, w.site, w.From, raw, w.ReportID)
	return err
}

func newWeekReport(cur, prev *Report, c Comparison) *weekReport {
	r := &weekReport{Status: cur.Status, Checked: cur.Summary.CheckedPages, Problems: cur.Summary.Severities[sevProblem],
		Warnings: cur.Summary.Severities[sevWarning]}
	url, phone := phoneLoad(cur)
	r.PhoneMS = phone
	if prev != nil {
		r.Since = ptr(prev.CreatedAt.UTC())
		if u, old := phoneLoad(prev); u == url {
			r.PhoneOld = old
		}
		r.New, r.Resolved = changed(c, changeNew), changed(c, changeFixed)
	}
	return r
}

func changed(c Comparison, kind string) int {
	if ch := c.Findings[kind]; ch != nil {
		return ch.Count
	}
	return 0
}

// phoneLoad is the first measured page, usually the start page, and the time until its main content is visible
// on a phone; nil if that was not measured completely.
func phoneLoad(r *Report) (string, *int64) {
	if r.Summary == nil || len(r.Summary.Speed) == 0 {
		return "", nil
	}
	s := r.Summary.Speed[0]
	if s.Phone == nil || s.Phone.ErrorCode != nil || s.Phone.Incomplete {
		return s.URL, nil
	}
	return s.URL, s.Phone.LCP
}

const (
	better = "better"
	worse  = "worse"
)

// changes lists what differs enough from before, worse things first.
func (d Digest) changes() []weekChange {
	var good, bad []weekChange
	add := func(item string, isBetter bool, now float64, before *float64) {
		if isBetter {
			good = append(good, weekChange{item, better, now, before})
		} else {
			bad = append(bad, weekChange{item, worse, now, before})
		}
	}
	slower := func(item string, now, before *float64, step float64) {
		if now == nil || before == nil {
			return
		}
		if diff := *now - *before; math.Abs(diff) >= step && math.Abs(diff) >= slowerPart**before {
			add(item, diff < 0, *now, before)
		}
	}
	if now := d.Uptime.share(); now != nil && d.Before != nil {
		// Rounded: 99.9 and 100 differ by a hair less than 0.1 in a computer.
		if b := d.Before.share(); b != nil && math.Round(math.Abs(*now-*b)*1000) >= uptimeStep*1000 {
			add("uptime", *now > *b, *now, b)
		}
	}
	if d.Before != nil {
		slower("response", number(d.Uptime.ResponseMS), number(d.Before.ResponseMS), answerStep)
	}
	if r := d.Report; r != nil {
		slower("load_time", number(r.PhoneMS), number(r.PhoneOld), loadStep)
		if r.New > 0 {
			add("findings", false, float64(r.New), nil)
		}
		if r.Resolved > 0 {
			add("findings", true, float64(r.Resolved), nil)
		}
	}
	return append(append([]weekChange{}, bad...), good...)
}

func number[T int | int64](v *T) *float64 {
	if v == nil {
		return nil
	}
	return ptr(float64(*v))
}

// weeks returns a website's weekly summaries, newest first.
func (p *Postgres) weeks(ctx context.Context, site string) ([]Week, error) {
	rows, err := p.pool.Query(ctx, `SELECT from_at, to_at, report_id::text, digest FROM site_weeks WHERE site_id = $1
		ORDER BY from_at DESC LIMIT 60`, site)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (w Week, err error) {
		err = r.Scan(&w.From, &w.To, &w.ReportID, &w.Digest)
		w.From, w.To = w.From.UTC(), w.To.UTC()
		return w, err
	})
}
