package sites

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// MonitorState is what a website's owner sees of its checks.
type MonitorState struct {
	Enabled      bool       `json:"enabled"`
	State        string     `json:"state"`         // off, starting, up, down, unknown, not_checked
	DownSince    *time.Time `json:"down_since"`    // only if down
	WatchedSince *time.Time `json:"watched_since"` // only if enabled
	LastCheckAt  *time.Time `json:"last_check_at"`
	HTTPStatus   *int       `json:"http_status"`
	ErrorCode    *string    `json:"error_code"`
	ResponseMS   *int       `json:"response_ms"`
	CertExpires  *time.Time `json:"certificate_expires_at"`
	NextReportAt *time.Time `json:"next_report_at"` // only if enabled
	result       *string
}

const (
	stateOff        = "off"
	stateStarting   = "starting"
	stateNotChecked = "not_checked"
)

// settle derives the state. gap is the time without checks after which the last one says nothing about now.
func (m *MonitorState) settle(now time.Time, gap time.Duration) {
	switch {
	case !m.Enabled:
		*m = MonitorState{State: stateOff, LastCheckAt: m.LastCheckAt}
	case m.LastCheckAt == nil || m.LastCheckAt.Before(*m.WatchedSince):
		*m = MonitorState{Enabled: true, State: stateStarting, WatchedSince: m.WatchedSince, NextReportAt: m.NextReportAt}
		if now.Sub(*m.WatchedSince) > gap {
			m.State = stateNotChecked
		}
	case now.Sub(*m.LastCheckAt) > gap:
		m.State, m.DownSince = stateNotChecked, nil
	default:
		m.State = *m.result
		if m.State != checkDown {
			m.DownSince = nil
		}
	}
}

const monitorCols = `COALESCE(m.enabled, false), m.since, m.next_report_at, m.last_check_at, m.last_result, m.http_status,
	m.error_code, m.response_ms, m.cert_expires_at,
	(SELECT o.started_at FROM site_outages o WHERE o.site_id = s.site_id AND o.ended_at IS NULL)`

func (m *MonitorState) fields() []any {
	return []any{&m.Enabled, &m.WatchedSince, &m.NextReportAt, &m.LastCheckAt, &m.result, &m.HTTPStatus, &m.ErrorCode,
		&m.ResponseMS, &m.CertExpires, &m.DownSince}
}

// setMonitoring switches the checks of a website on or off. Nothing happens if they already are.
func setMonitoring(ctx context.Context, tx pgx.Tx, id, zone string, on bool, now time.Time) error {
	var enabled bool
	err := tx.QueryRow(ctx, `SELECT enabled FROM site_monitors WHERE site_id = $1 FOR UPDATE`, id).Scan(&enabled)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if enabled == on {
		return nil
	}
	if on {
		_, err = tx.Exec(ctx, `INSERT INTO site_monitors (site_id, enabled, since, next_check_at, next_report_at)
			VALUES ($1, true, $2, $2, $3)
			ON CONFLICT (site_id) DO UPDATE SET enabled = true, since = $2, next_check_at = $2, next_report_at = $3`,
			id, now, nextWeekly(id, zone, now.Add(24*time.Hour))) // a first week of hours says nothing
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO site_watches (site_id, from_at) VALUES ($1, $2)`, id, now)
		}
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE site_monitors SET enabled = false WHERE site_id = $1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE site_watches SET to_at = $2 WHERE site_id = $1 AND to_at IS NULL`, id, now); err != nil {
		return err
	}
	return closeOutage(ctx, tx, id)
}

// setExpected stores what the start page must contain. A new text is checked at once.
func setExpected(ctx context.Context, tx pgx.Tx, id, text string, now time.Time) error {
	res, err := tx.Exec(ctx, `UPDATE sites SET expected_text = NULLIF($2, '')
		WHERE site_id = $1 AND expected_text IS DISTINCT FROM NULLIF($2, '')`, id, text)
	if err != nil || res.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE site_monitors SET next_check_at = $2 WHERE site_id = $1 AND enabled`, id, now)
	return err
}

// closeOutage ends an open outage whose end nobody saw.
func closeOutage(ctx context.Context, tx pgx.Tx, site string) error {
	_, err := tx.Exec(ctx, `UPDATE site_outages SET ended_at = last_down_at, end_known = false
		WHERE site_id = $1 AND ended_at IS NULL`, site)
	return err
}

type dueCheck struct {
	site, url, text string
	due             time.Time // when the check was due (P1-2: how late it ends)
}

// claimChecks returns websites whose check is due and plans the next one, so that no other process takes
// them. The rhythm is kept; after a pause it starts anew.
func (p *Postgres) claimChecks(ctx context.Context, now time.Time, every time.Duration, n int) ([]dueCheck, error) {
	rows, err := p.pool.Query(ctx, `WITH due AS (
			SELECT site_id, next_check_at FROM site_monitors WHERE enabled AND next_check_at <= $1
			ORDER BY next_check_at LIMIT $3 FOR UPDATE SKIP LOCKED)
		UPDATE site_monitors m SET next_check_at = CASE WHEN m.next_check_at > $1 - $2::interval
			THEN m.next_check_at ELSE $1 END + $2::interval
		FROM due, sites s WHERE m.site_id = due.site_id AND s.site_id = due.site_id
		RETURNING s.site_id::text, s.url, COALESCE(s.expected_text, ''), due.next_check_at`, now, every, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (d dueCheck, err error) {
		return d, r.Scan(&d.site, &d.url, &d.text, &d.due)
	})
}

// saveCheck stores a check and begins, continues or ends an outage. Checks of a website that is no longer
// watched are dropped.
func (p *Postgres) saveCheck(ctx context.Context, site string, at time.Time, r checkResult, gap time.Duration) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE site_monitors SET last_check_at = $2, last_result = $3, http_status = $4, error_code = $5,
				response_ms = $6, cert_expires_at = COALESCE($7, cert_expires_at)
			WHERE site_id = $1 AND enabled AND since <= $2 AND (last_check_at IS NULL OR last_check_at < $2)`,
			site, at, r.Result, r.HTTPStatus, r.ErrorCode, r.ResponseMS, r.CertExpires)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO site_checks (site_id, at, result, http_status, error_code, response_ms)
			VALUES ($1, $2, $3, $4, $5, $6)`, site, at, r.Result, r.HTTPStatus, r.ErrorCode, r.ResponseMS); err != nil {
			return err
		}
		if r.Result == checkUnknown {
			return nil
		}
		var last time.Time
		err = tx.QueryRow(ctx, `SELECT last_down_at FROM site_outages WHERE site_id = $1 AND ended_at IS NULL FOR UPDATE`, site).Scan(&last)
		open := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if open && at.Sub(last) > gap { // nobody looked in between
			if err := closeOutage(ctx, tx, site); err != nil {
				return err
			}
			open = false
		}
		switch {
		case open && r.Result == checkUp:
			_, err = tx.Exec(ctx, `UPDATE site_outages SET ended_at = $2 WHERE site_id = $1 AND ended_at IS NULL`, site, at)
		case open:
			_, err = tx.Exec(ctx, `UPDATE site_outages SET last_down_at = $2, checks = checks + 1
				WHERE site_id = $1 AND ended_at IS NULL`, site, at)
		case r.Result == checkDown:
			_, err = tx.Exec(ctx, `INSERT INTO site_outages (site_id, started_at, last_down_at, http_status, error_code)
				VALUES ($1, $2, $2, $3, $4)`, site, at, r.HTTPStatus, r.ErrorCode)
		default:
			err = nil
		}
		return err
	})
}

// overdueChecks counts watched websites that should have been checked long ago.
func (p *Postgres) overdueChecks(ctx context.Context, before time.Time) (n int, err error) {
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM site_monitors WHERE enabled AND next_check_at < $1`, before).Scan(&n)
	return n, err
}

func (p *Postgres) deleteOldChecks(ctx context.Context, now time.Time) error {
	for q, before := range map[string]time.Time{
		`DELETE FROM site_checks WHERE at < $1`:                          now.Add(-keptChecks),
		`DELETE FROM site_outages WHERE ended_at < $1`:                   now.Add(-keptOutages),
		`DELETE FROM site_watches WHERE to_at < $1`:                      now.Add(-keptChecks),
		`DELETE FROM site_weeks WHERE to_at < $1 AND digest IS NOT NULL`: now.Add(-keptOutages),
	} {
		if _, err := p.pool.Exec(ctx, q, before); err != nil {
			return err
		}
	}
	return nil
}

// ---- what the owner sees ----

// Uptime sums up the checks of a period.
type Uptime struct {
	Up         int  `json:"up"`
	Down       int  `json:"down"`
	Unknown    int  `json:"unknown"`
	Possible   int  `json:"possible"`    // checks that fit into the period while they were switched on
	ResponseMS *int `json:"response_ms"` // median of the successful ones
}

// share is the part of the checks that succeeded, in percent; nil if nothing is known.
func (u Uptime) share() *float64 {
	if u.Up+u.Down == 0 {
		return nil
	}
	return ptr(100 * float64(u.Up) / float64(u.Up+u.Down))
}

type uptimeSlot struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Uptime
}

// Outage is a row of failed checks.
type Outage struct {
	StartedAt  time.Time  `json:"started_at"`
	LastDownAt time.Time  `json:"last_down_at"`
	EndedAt    *time.Time `json:"ended_at"`  // nil: still down as far as is known
	EndKnown   bool       `json:"end_known"` // false: there were no checks when it ended
	Checks     int        `json:"checks"`
	HTTPStatus *int       `json:"http_status"`
	ErrorCode  *string    `json:"error_code"`
}

// uptime sums up [from, to) in n equal slots.
func (p *Postgres) uptime(ctx context.Context, site string, from, to time.Time, n int, every time.Duration) ([]uptimeSlot, error) {
	rows, err := p.pool.Query(ctx, `WITH slots AS (SELECT i, $2::timestamptz + i * (($3::timestamptz - $2::timestamptz) / $4::int) AS from_at,
			$2::timestamptz + (i + 1) * (($3::timestamptz - $2::timestamptz) / $4::int) AS to_at FROM generate_series(0, $4::int - 1) i)
		SELECT s.from_at, s.to_at, count(*) FILTER (WHERE c.result = 'up'), count(*) FILTER (WHERE c.result = 'down'),
			count(*) FILTER (WHERE c.result = 'unknown'),
			COALESCE((SELECT sum(extract(epoch FROM LEAST(s.to_at, w.to_at, now()) - GREATEST(s.from_at, w.from_at)) / extract(epoch FROM $5::interval))
				FROM site_watches w WHERE w.site_id = $1 AND w.from_at < s.to_at AND COALESCE(w.to_at, now()) > s.from_at), 0)::float8,
			percentile_cont(0.5) WITHIN GROUP (ORDER BY c.response_ms) FILTER (WHERE c.result = 'up')
		FROM slots s
		LEFT JOIN site_checks c ON c.site_id = $1 AND c.at >= s.from_at AND c.at < s.to_at
		GROUP BY s.i, s.from_at, s.to_at ORDER BY s.i`, site, from, to, n, every)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (u uptimeSlot, err error) {
		var ms *float64
		var possible float64
		err = r.Scan(&u.From, &u.To, &u.Up, &u.Down, &u.Unknown, &possible, &ms)
		// The rhythm of the checks need not begin with the slot.
		u.Possible = max(int(possible+0.5), u.Up+u.Down+u.Unknown)
		if ms != nil {
			u.ResponseMS = ptr(int(*ms + 0.5))
		}
		u.From, u.To = u.From.UTC(), u.To.UTC()
		return u, err
	})
}

// outages returns the outages that touch [from, to), newest first.
func (p *Postgres) outages(ctx context.Context, site string, from, to time.Time, limit int) ([]Outage, error) {
	rows, err := p.pool.Query(ctx, `SELECT started_at, last_down_at, ended_at, end_known, checks, http_status, error_code
		FROM site_outages WHERE site_id = $1 AND started_at < $3 AND (ended_at IS NULL OR ended_at >= $2)
		ORDER BY started_at DESC LIMIT $4`, site, from, to, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (o Outage, err error) {
		err = r.Scan(&o.StartedAt, &o.LastDownAt, &o.EndedAt, &o.EndKnown, &o.Checks, &o.HTTPStatus, &o.ErrorCode)
		o.EndKnown = o.EndKnown && o.EndedAt != nil
		return o, err
	})
}

// downtime is how long the website was certainly down within [from, to).
func downtime(outages []Outage, from, to time.Time) (sum time.Duration) {
	for _, o := range outages {
		a, b := o.StartedAt, o.LastDownAt
		if o.EndedAt != nil {
			b = *o.EndedAt
		}
		if a.Before(from) {
			a = from
		}
		if b.After(to) {
			b = to
		}
		sum += max(0, b.Sub(a))
	}
	return sum
}
