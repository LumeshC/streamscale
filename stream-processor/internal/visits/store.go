// Package visits stores the visits that websites report (Phase 14) and computes their daily totals.
package visits

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// LockKey is the pg_advisory_lock key that lets one processor at a time compute and clean up.
const LockKey int64 = 7_420_019

const (
	recomputeEvery = time.Minute // the totals of a day that is still changing
	maxValues      = 1000        // values kept per day and dimension; the others are added up
	lastVisitStep  = "10 seconds"
)

// What became of a visit.
const (
	stored      = "stored"
	duplicate   = "duplicate"
	unknownKey  = "unknown_key"
	switchedOff = "switched_off"
	otherHost   = "other_host"
	tooLate     = "too_late"
	overLimit   = "daily_limit"
	malformed   = "malformed"
	failed      = "failed"
)

// Store keeps visits for Days days, today included, and daily totals for Months months.
type Store struct {
	Pool         *pgxpool.Pool
	Days, Months int
	PerDay       int // visits stored per website and day (UTC); 0: no limit
}

// Ping reports whether the database answers.
func (s *Store) Ping(ctx context.Context) error { return s.Pool.Ping(ctx) }

// Add stores a batch in one transaction and marks the days that changed. It returns how many visits had
// which outcome. Repeating a batch changes nothing.
func (s *Store) Add(ctx context.Context, batch []visit.Event) (map[string]int, error) {
	out := map[string]int{}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		clear(out)
		keys := map[string]bool{}
		for _, e := range batch {
			keys[e.Key] = true
		}
		type site struct {
			id, host string
			on       bool
			today    int
		}
		limited, spikes := map[string]bool{}, map[string]bool{}
		sites := map[string]site{}
		// In a fixed order, so that two processors cannot block each other. The lock keeps the website from
		// being deleted, or its data, until this is done.
		rows, err := tx.Query(ctx, `SELECT tracking_key, site_id::text, host, tracking,
				CASE WHEN visits_day = (now() AT TIME ZONE 'UTC')::date THEN visits_today ELSE 0 END FROM sites
			WHERE tracking_key = ANY($1) ORDER BY site_id FOR NO KEY UPDATE`, slices.Collect(maps.Keys(keys)))
		if err != nil {
			return fmt.Errorf("websites: %w", err)
		}
		var key string
		var w site
		if _, err := pgx.ForEachRow(rows, []any{&key, &w.id, &w.host, &w.on, &w.today}, func() error { sites[key] = w; return nil }); err != nil {
			return fmt.Errorf("websites: %w", err)
		}

		var c columns
		for _, e := range batch {
			w, ok := sites[e.Key]
			if e.Spike && ok && w.on && w.host == e.Host {
				spikes[w.id] = true
			}
			switch {
			case !ok:
				out[unknownKey]++
			case !w.on:
				out[switchedOff]++
			case w.host != e.Host:
				out[otherHost]++
			case s.PerDay > 0 && w.today >= s.PerDay:
				out[overLimit]++
				limited[w.id] = true
			default:
				c.add(w.id, e)
				w.today++
				sites[e.Key] = w
			}
		}
		// For the owner's notices; not more often than they say anything new.
		for column, ids := range map[string]map[string]bool{"visits_limited_at": limited, "visits_spike_at": spikes} {
			if len(ids) == 0 {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE sites SET `+column+` = now() WHERE site_id = ANY($1::uuid[])
				AND (`+column+` IS NULL OR `+column+` < now() - interval '10 minutes')`, slices.Sorted(maps.Keys(ids))); err != nil {
				return fmt.Errorf("%s: %w", column, err)
			}
		}
		if len(c.id) == 0 {
			return nil
		}
		var inserted, late int
		// A visit that is older than the kept days (after a very long outage) would turn a complete total
		// into a partial one. One day less than the cleanup keeps, so that the two cannot meet.
		err = tx.QueryRow(ctx, `
			WITH v AS (
				SELECT t.*, s.time_zone, (t.at AT TIME ZONE s.time_zone)::date AS day,
				       (now() AT TIME ZONE s.time_zone)::date - ($17::int - 2) AS first_day
				  FROM unnest($1::uuid[], $2::uuid[], $3::timestamptz[], $4::text[], $5::text[], $6::boolean[], $7::text[], $8::text[],
				              $9::text[], $10::text[], $11::text[], $12::text[], $13::text[], $14::text[], $15::bytea[], $16::boolean[])
				       AS t(event_id, site_id, at, kind, path, entry, referrer, utm_source, utm_medium, utm_campaign,
				            device, browser, country, action, visitor, new_visitor)
				  JOIN sites s USING (site_id)
			), ins AS (
				INSERT INTO site_events (event_id, site_id, at, kind, path, entry, referrer, utm_source, utm_medium, utm_campaign,
				                         device, browser, country, action, visitor, new_visitor)
				SELECT event_id, site_id, at, kind, path, entry, referrer, utm_source, utm_medium, utm_campaign,
				       device, browser, country, action, visitor, new_visitor
				  FROM v WHERE day >= first_day
				    ON CONFLICT (event_id) DO NOTHING
				RETURNING event_id
			), changed AS (
				INSERT INTO site_days_changed (site_id, day)
				SELECT DISTINCT v.site_id, v.day FROM ins JOIN v USING (event_id) ORDER BY 1, 2
				    ON CONFLICT (site_id, day) DO UPDATE SET version = site_days_changed.version + 1
			), seen AS (
				UPDATE sites s SET visits_day = (now() AT TIME ZONE 'UTC')::date,
				       visits_today = n.visits + CASE WHEN s.visits_day = (now() AT TIME ZONE 'UTC')::date THEN s.visits_today ELSE 0 END,
				       last_visit_at = CASE WHEN s.last_visit_at > n.at - interval '`+lastVisitStep+`' THEN s.last_visit_at ELSE n.at END
				  FROM (SELECT v.site_id, max(v.at) AS at, count(*) AS visits FROM ins JOIN v USING (event_id) GROUP BY 1) n
				 WHERE s.site_id = n.site_id
			)
			SELECT (SELECT count(*) FROM ins), (SELECT count(*) FROM v WHERE day < first_day)`,
			c.id, c.site, c.at, c.kind, c.path, c.entry, c.referrer, c.source, c.medium, c.campaign,
			c.device, c.browser, c.country, c.action, c.visitor, c.fresh, s.Days).Scan(&inserted, &late)
		if err != nil {
			return fmt.Errorf("store visits: %w", err)
		}
		out[stored], out[tooLate], out[duplicate] = inserted, late, len(c.id)-inserted-late
		return nil
	})
	return out, err
}

type columns struct {
	id, site, kind, path, referrer, source, medium, campaign, device, browser, country, action []string
	at                                                                                         []time.Time
	entry, fresh                                                                               []bool
	visitor                                                                                    [][]byte
}

func (c *columns) add(site string, e visit.Event) {
	c.id, c.site, c.at, c.kind = append(c.id, e.ID), append(c.site, site), append(c.at, e.Time), append(c.kind, e.Type)
	c.path, c.entry, c.referrer = append(c.path, e.Path), append(c.entry, e.Entry), append(c.referrer, e.Referrer)
	c.source, c.medium, c.campaign = append(c.source, e.Source), append(c.medium, e.Medium), append(c.campaign, e.Campaign)
	c.device, c.browser, c.country = append(c.device, e.Device), append(c.browser, e.Browser), append(c.country, e.Country)
	c.action, c.fresh = append(c.action, e.Action), append(c.fresh, e.New)
	var v []byte
	if e.Visitor != "" {
		v, _ = hex.DecodeString(e.Visitor) // checked by decode
	}
	c.visitor = append(c.visitor, v)
}

// Session is the right to compute and clean up, on its own connection.
type Session struct {
	s    *Store
	conn *pgxpool.Conn
}

// Begin returns ok = false if another processor is at work.
func (s *Store) Begin(ctx context.Context) (sess *Session, ok bool, err error) {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, LockKey).Scan(&ok); err != nil || !ok {
		conn.Release()
		return nil, false, err
	}
	return &Session{s: s, conn: conn}, true, nil
}

// Close gives the right back. If that fails, the connection is closed, which ends it too.
func (s *Session) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, LockKey); err != nil {
		_ = s.conn.Conn().Close(ctx)
	}
	s.conn.Release()
}

// ComputeDay computes the totals of one changed day from its visits; ok is false if none is due.
func (s *Session) ComputeDay(ctx context.Context) (ok bool, err error) {
	start := time.Now()
	var site string
	var day time.Time
	err = pgx.BeginFunc(ctx, s.conn, func(tx pgx.Tx) error {
		var version int64
		err := tx.QueryRow(ctx, `SELECT site_id::text, day, version FROM site_days_changed
			WHERE due_at <= now() ORDER BY due_at LIMIT 1`).Scan(&site, &day, &version)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ok = true
		// Waits for a deletion of the website or its data, and holds one off. New visits are not held up.
		var zone string
		err = tx.QueryRow(ctx, `SELECT time_zone FROM sites WHERE site_id = $1 FOR KEY SHARE`, site).Scan(&zone)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // its changed days went with it
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM site_daily WHERE site_id = $1 AND day = $2`, site, day); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO site_daily (site_id, day, dimension, value, views, visitors, new_visitors)
			SELECT $1, $2, 'total', '', count(*) FILTER (WHERE kind = 'pageview'), count(DISTINCT visitor),
			       count(DISTINCT visitor) FILTER (WHERE new_visitor)
			  FROM site_events
			 WHERE site_id = $1 AND at >= $2::date::timestamp AT TIME ZONE $3 AND at < ($2::date + 1)::timestamp AT TIME ZONE $3
			HAVING count(*) > 0`, site, day, zone); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			WITH v AS MATERIALIZED (
				SELECT dimension, value, visitor, is_view FROM site_event_values
				 WHERE site_id = $1 AND at >= $2::date::timestamp AT TIME ZONE $3 AND at < ($2::date + 1)::timestamp AT TIME ZONE $3
			), ranked AS (
				SELECT dimension, value, row_number() OVER (PARTITION BY dimension
				       ORDER BY count(*) FILTER (WHERE is_view) DESC, value) > $4 AS rest
				  FROM v GROUP BY dimension, value
			)
			INSERT INTO site_daily (site_id, day, dimension, value, rest, views, visitors)
			SELECT $1, $2, dimension, CASE WHEN rest THEN '' ELSE value END, rest,
			       count(*) FILTER (WHERE is_view), count(DISTINCT visitor)
			  FROM v JOIN ranked USING (dimension, value)
			 GROUP BY 3, 4, 5`, site, day, zone, maxValues); err != nil {
			return err
		}
		// A day that takes long is computed less often. If visits arrived meanwhile, it stays marked.
		wait := max(recomputeEvery, 20*time.Since(start))
		if _, err := tx.Exec(ctx, `DELETE FROM site_days_changed WHERE site_id = $1 AND day = $2 AND version = $3`,
			site, day, version); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE site_days_changed SET due_at = now() + $3 WHERE site_id = $1 AND day = $2`, site, day, wait)
		return err
	})
	if err != nil {
		if site != "" { // the other days come first next time
			_, _ = s.conn.Exec(ctx, `UPDATE site_days_changed SET due_at = now() + interval '5 minutes'
				WHERE site_id = $1 AND day = $2`, site, day)
		}
		return false, fmt.Errorf("compute a day: %w", err)
	}
	return ok, nil
}

// DeleteVisits deletes up to limit visits from before the kept days. Whole days of the website's time zone, and only once their totals are computed.
func (s *Session) DeleteVisits(ctx context.Context, limit int) (int64, error) {
	tag, err := s.conn.Exec(ctx, `
		DELETE FROM site_events WHERE event_id = ANY (ARRAY(
			SELECT e.event_id FROM sites s
			  CROSS JOIN LATERAL (
				SELECT event_id FROM site_events e
				 WHERE e.site_id = s.site_id
				   AND e.at < ((now() AT TIME ZONE s.time_zone)::date - ($1::int - 1))::timestamp AT TIME ZONE s.time_zone
				   AND NOT EXISTS (SELECT 1 FROM site_days_changed c
				                    WHERE c.site_id = s.site_id AND c.day = (e.at AT TIME ZONE s.time_zone)::date)
				 LIMIT $2) e
			 LIMIT $2))`, s.s.Days, limit)
	if err != nil {
		return 0, fmt.Errorf("delete old visits: %w", err)
	}
	return tag.RowsAffected(), nil
}

// DeleteTotals deletes daily totals that are older than the kept months.
func (s *Session) DeleteTotals(ctx context.Context) (int64, error) {
	tag, err := s.conn.Exec(ctx, `DELETE FROM site_daily WHERE day < (now() - make_interval(months => $1))::date`, s.s.Months)
	if err != nil {
		return 0, fmt.Errorf("delete old daily totals: %w", err)
	}
	return tag.RowsAffected(), nil
}
