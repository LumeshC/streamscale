package sites

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/jackc/pgx/v5"
)

// Visitor statistics (Phase 14.2). The stream processor stores the visits and computes the daily totals.
//
// A period within the days whose single visits are kept is counted from them: the numbers are live, and
// visitors are counted once per period. A longer one is added up from daily totals (at most about a minute
// old). Somebody who came on two days is in both, so there is no number of visitors for the period, only per
// day.

const maxStatsDays = 400 // a little more than the 13 months that totals are kept

// dimensions maps the names in the API to those in the database.
var dimensions = map[string]string{"pages": "page", "entry-pages": "entry", "referrers": "referrer", "sources": "source",
	"mediums": "medium", "campaigns": "campaign", "countries": "country", "devices": "device", "browsers": "browser",
	"actions": "action"}

func dimensionNames() string {
	names := make([]string, 0, len(dimensions))
	for n := range dimensions {
		names = append(names, n)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// period is a range of days in the website's time zone, both included.
type period struct {
	site, zone string
	from, to   time.Time // midnight UTC of the dates
	live       bool      // every single visit of it is still there
}

func (p period) days() int { return int(p.to.Sub(p.from).Hours()/24) + 1 }

// newPeriod reads ?from and ?to, the last 7 days if they are missing. Days after today are left out.
func newPeriod(q *httpx.Query, now time.Time, zone string, keptDays int) period {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC // cannot happen: checked when it was stored
	}
	y, m, d := now.In(loc).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	day := func(name string, def time.Time) time.Time {
		s := q.String(name, "")
		if s == "" {
			return def
		}
		t, err := time.Parse(time.DateOnly, s)
		if err != nil {
			q.Fail(name, "must be a date such as 2026-12-31")
			return def
		}
		return t
	}
	p := period{zone: zone, to: day("to", today)}
	if p.to.After(today) {
		p.to = today
	}
	p.from = day("from", p.to.AddDate(0, 0, -6))
	if q.Err() == nil {
		switch {
		case p.from.After(p.to):
			q.Fail("from", "must not be later than to or today")
		case p.days() > maxStatsDays:
			q.Fail("from", fmt.Sprintf("at most %d days", maxStatsDays))
		}
	}
	p.live = !p.from.Before(today.AddDate(0, 0, 1-keptDays))
	return p
}

// numbers are nil where they are not known.
type numbers struct {
	Views     int64    `json:"page_views"`
	Visitors  *int64   `json:"visitors"`
	Returning *int64   `json:"returning_visitors"`
	PerDay    *float64 `json:"visitors_per_day,omitempty"`
}

type dayView struct {
	Day string `json:"day"`
	numbers
}

type statsView struct {
	SiteID   string    `json:"site_id"`
	TimeZone string    `json:"time_zone"`
	From     string    `json:"from"`
	To       string    `json:"to"`
	Totals   numbers   `json:"totals"`
	Days     []dayView `json:"days"`
	Active   int64     `json:"active_visitors"`
}

// span limits site_events to the period; $1 to $4 are the arguments of args.
const span = ` site_id = $1 AND at >= $3::date::timestamp AT TIME ZONE $2 AND at < ($4::date + 1)::timestamp AT TIME ZONE $2 `

func (p period) args(more ...any) []any { return append([]any{p.site, p.zone, p.from, p.to}, more...) }

// countedDays is what averages are divided by: the days of a period from the first one with statistics. A website
// that was connected yesterday would otherwise have almost no visitors per day in the last 30 days.
func (s *Postgres) countedDays(ctx context.Context, p period) (n int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT GREATEST(1, $3::date - GREATEST($2::date, COALESCE(min(day), $3::date)) + 1)
		FROM site_daily WHERE site_id = $1 AND dimension = 'total'`, p.site, p.from, p.to).Scan(&n)
	return n, err
}

// Stats returns the totals and the days of a period.
func (s *Postgres) Stats(ctx context.Context, p period) (statsView, error) {
	v := statsView{SiteID: p.site, TimeZone: p.zone, From: p.from.Format(time.DateOnly), To: p.to.Format(time.DateOnly)}
	type row struct {
		day                    *time.Time // nil: the period
		views, visitors, fresh int64
	}
	// One statement, so that all its numbers are of the same moment.
	q := `SELECT day, views, visitors, new_visitors FROM site_daily
		WHERE site_id = $1 AND $2::text <> '' AND day BETWEEN $3 AND $4 AND dimension = 'total'`
	if p.live {
		q = `SELECT (at AT TIME ZONE $2)::date, count(*) FILTER (WHERE kind = 'pageview'), count(DISTINCT visitor),
			        count(DISTINCT visitor) FILTER (WHERE new_visitor)
			   FROM site_events WHERE` + span + `GROUP BY GROUPING SETS ((), (1))`
	}
	rows, err := s.pool.Query(ctx, q, p.args()...)
	if err != nil {
		return v, err
	}
	got := map[string]row{}
	var sum row
	if _, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (x row, err error) {
		if err = r.Scan(&x.day, &x.views, &x.visitors, &x.fresh); err != nil {
			return x, err
		}
		if x.day == nil {
			sum = x
		} else {
			got[x.day.Format(time.DateOnly)] = x
		}
		return x, nil
	}); err != nil {
		return v, err
	}
	var daily int64
	for d := p.from; !d.After(p.to); d = d.AddDate(0, 0, 1) {
		x := got[d.Format(time.DateOnly)]
		daily += x.visitors
		if !p.live {
			sum.views += x.views
		}
		v.Days = append(v.Days, dayView{Day: d.Format(time.DateOnly), numbers: numbers{Views: x.views,
			Visitors: ptr(x.visitors), Returning: ptr(x.visitors - x.fresh)}})
	}
	counted, err := s.countedDays(ctx, p)
	if err != nil {
		return v, err
	}
	v.Totals = numbers{Views: sum.views, PerDay: ptr(float64(daily) / float64(counted))}
	if p.live {
		v.Totals.Visitors, v.Totals.Returning = ptr(sum.visitors), ptr(sum.visitors-sum.fresh)
	} else if p.days() == 1 {
		v.Totals.Visitors, v.Totals.Returning = v.Days[0].Visitors, v.Days[0].Returning
	}
	err = s.pool.QueryRow(ctx, `SELECT count(DISTINCT visitor) FROM site_events
		WHERE site_id = $1 AND at > now() - interval '5 minutes'`, p.site).Scan(&v.Active)
	return v, err
}

func ptr[T any](v T) *T { return &v }

type valueView struct {
	Value    string   `json:"value"`
	Count    int64    `json:"count"`
	Visitors *int64   `json:"visitors"`
	PerDay   *float64 `json:"visitors_per_day,omitempty"`
}

type valuesView struct {
	From  string      `json:"from"`
	To    string      `json:"to"`
	Data  []valueView `json:"data"`
	Other int64       `json:"other"` // count of all values that are not in data
}

// Values returns the most frequent values of a dimension.
func (s *Postgres) Values(ctx context.Context, p period, dimension string, limit int) (valuesView, error) {
	v := valuesView{From: p.from.Format(time.DateOnly), To: p.to.Format(time.DateOnly), Data: []valueView{}}
	source := `SELECT value, rest, sum(views)::bigint AS n, sum(visitors)::bigint AS visitors FROM site_daily
		WHERE site_id = $1 AND $2::text <> '' AND day BETWEEN $3 AND $4 AND dimension = $5 GROUP BY 1, 2`
	if p.live {
		source = `SELECT value, false AS rest, count(*) FILTER (WHERE is_view) AS n, count(DISTINCT visitor) AS visitors
			FROM site_event_values WHERE dimension = $5 AND` + span + `GROUP BY 1`
	}
	counted, err := s.countedDays(ctx, p)
	if err != nil {
		return v, err
	}
	rows, err := s.pool.Query(ctx, `WITH v AS (`+source+`),
		best AS (SELECT * FROM v WHERE NOT rest ORDER BY n DESC, visitors DESC, value LIMIT $6)
		SELECT value, n, visitors, ((SELECT sum(n) FROM v) - (SELECT sum(n) FROM best))::bigint FROM best
		UNION ALL SELECT NULL, 0, 0, sum(n)::bigint FROM v WHERE NOT EXISTS (SELECT 1 FROM best) HAVING count(*) > 0
		ORDER BY 2 DESC, 3 DESC, 1`, p.args(dimension, limit)...)
	if err != nil {
		return v, err
	}
	var name *string
	var n, visitors int64
	_, err = pgx.ForEachRow(rows, []any{&name, &n, &visitors, &v.Other}, func() error {
		if name == nil {
			return nil
		}
		x := valueView{Value: *name, Count: n}
		if p.live || p.days() == 1 {
			x.Visitors = ptr(visitors)
		} else {
			x.PerDay = ptr(float64(visitors) / float64(counted))
		}
		v.Data = append(v.Data, x)
		return nil
	})
	return v, err
}

// DeleteStats deletes all visits and totals of a website.
func (s *Postgres) DeleteStats(ctx context.Context, owner, id string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if err := extraction.LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		var one int
		// Waits for visits that are being stored and totals that are being computed.
		err := tx.QueryRow(ctx, `SELECT 1 FROM sites WHERE site_id = $1 AND owner = $2 FOR UPDATE`, id, owner).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		for _, q := range []string{`DELETE FROM site_events WHERE site_id = $1`, `DELETE FROM site_daily WHERE site_id = $1`,
			`DELETE FROM site_days_changed WHERE site_id = $1`, `UPDATE sites SET last_visit_at = NULL, visits_limited_at = NULL, visits_spike_at = NULL WHERE site_id = $1`} {
			if _, err := tx.Exec(ctx, q, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (h *Handler) period(r *http.Request, allowed ...string) (period, *httpx.Query, error) {
	s, err := h.site(r)
	if err != nil {
		return period{}, nil, err
	}
	q := httpx.ParseQuery(r, append([]string{"from", "to"}, allowed...)...)
	p := newPeriod(q, time.Now(), s.TimeZone, h.Settings.VisitDays)
	p.site = s.ID
	return p, q, nil
}

func (h *Handler) stats(w http.ResponseWriter, r *http.Request) {
	p, q, err := h.period(r)
	if err == nil {
		err = q.Err()
	}
	var v statsView
	if err == nil {
		v, err = h.Store.Stats(r.Context(), p)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (h *Handler) statsValues(w http.ResponseWriter, r *http.Request) {
	p, q, err := h.period(r, "limit")
	if err != nil {
		fail(w, r, err)
		return
	}
	limit := q.Int("limit", 10, 1, 1000)
	dimension, ok := dimensions[r.PathValue("dimension")]
	if !ok {
		fail(w, r, httpx.NotFound("no such statistic; there are: "+dimensionNames()))
		return
	}
	var v valuesView
	if err = q.Err(); err == nil {
		v, err = h.Store.Values(r.Context(), p, dimension, limit)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (h *Handler) deleteStats(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "site_id")
	if err == nil {
		err = h.Store.DeleteStats(r.Context(), owner(r), id)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
