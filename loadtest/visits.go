package main

import (
	"context"
	"crypto/md5" //nolint:gosec // makes test cookies, protects nothing
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// siteHost is a website of a run. The websites exist only as rows in the database.
func siteHost(run string, i int) string { return fmt.Sprintf("s%d.%s.load.test", i, run) }

type visitsResult struct {
	Test        string  `json:"test"`
	Run         string  `json:"run"`
	Started     string  `json:"started"`
	Seconds     float64 `json:"seconds"`
	Sites       int     `json:"websites"`
	Addresses   int     `json:"addresses"`
	Concurrency int     `json:"concurrency"`
	TargetRate  int     `json:"target_rate"`
	Answered    int64   `json:"answered"` // 204, which the collector always says
	Failed      int64   `json:"failed"`   // no or another answer
	FirstError  string  `json:"first_error,omitempty"`
	PerSec      float64 `json:"answered_per_s"`
	Visitors    int     `json:"visitors"` // different cookies in answered requests, per website, added up
	Latency     Dist    `json:"latency"`
}

// runVisits sends page views of made-up websites to the collector, as their visitors' browsers would
// through a reverse proxy: the addresses are in X-Forwarded-For, from 198.18.0.0/15 (RFC 2544, for such tests).
func runVisits(args []string) (any, error) {
	fs := flag.NewFlagSet("visits", flag.ExitOnError)
	base := fs.String("url", env("COLLECTOR_URL", "http://localhost:8084"), "collector")
	run := fs.String("run", "", "run ID (required)")
	sites := fs.Int("sites", 1, "websites")
	addresses := fs.Int("addresses", 20000, "different IP addresses, at most 131072")
	rate := fs.Int("rate", 0, "visits per second (0 = as fast as answered)")
	duration := fs.Duration("duration", time.Minute, "how long")
	conc := fs.Int("concurrency", 32, "concurrent clients")
	unknown := fs.Bool("unknown-keys", false, "every visit names a website that does not exist")
	consent := fs.Float64("consent", 0.5, "fraction of visits with a cookie")
	_ = fs.Parse(args)
	if *run == "" || *addresses < 1 || *addresses > 1<<17 {
		return nil, fmt.Errorf("-run is required, and -addresses 1..131072")
	}
	ctx := context.Background()
	db, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close(ctx)
	var keys []string
	for i := range *sites {
		var key string
		err := db.QueryRow(ctx, `INSERT INTO sites (site_id, owner, url, host, name)
			SELECT gen_random_uuid(), 'user:' || user_id, 'https://' || $2::text || '/', $2::text, left($2::text, 100) FROM users WHERE email = $1
			RETURNING tracking_key`, env("LOADTEST_EMAIL", ""), siteHost(*run, i)).Scan(&key)
		if err != nil {
			return nil, fmt.Errorf("website %d: %w", i, err)
		}
		keys = append(keys, key)
	}

	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *conc, MaxConnsPerHost: *conc}}
	res := visitsResult{Test: "visits", Run: *run, Sites: *sites, Addresses: *addresses, Concurrency: *conc, TargetRate: *rate}
	start := time.Now()
	end := start.Add(*duration)
	res.Started = start.UTC().Format(time.RFC3339Nano)
	var tick chan struct{}
	if *rate > 0 { // what is late is sent late, so an outage of the collector shows
		tick = make(chan struct{}, *rate)
		go func() {
			defer close(tick)
			for n := 0; ; n++ {
				at := start.Add(time.Duration(n) * time.Second / time.Duration(*rate))
				if at.After(end) {
					return
				}
				time.Sleep(time.Until(at))
				tick <- struct{}{}
			}
		}()
	}
	var mu sync.Mutex
	var all []time.Duration
	seen := map[string]bool{}
	net0 := netip.MustParseAddr("198.18.0.0").As4()
	var wg sync.WaitGroup
	for range *conc {
		wg.Go(func() {
			var lat []time.Duration
			mine := map[string]bool{}
			var failed int64
			var first string
			for {
				if tick != nil {
					if _, ok := <-tick; !ok {
						break
					}
				} else if !time.Now().Before(end) {
					break
				}
				s := rand.IntN(*sites)
				m := map[string]any{"k": keys[s], "t": "pageview", "u": fmt.Sprintf("https://%s/p%d", siteHost(*run, s), rand.IntN(50)), "r": "search.example"}
				cookie := ""
				if rand.Float64() < *consent {
					sum := md5.Sum(fmt.Appendf(nil, "%s/%d/%d", *run, s, rand.IntN(1000))) //nolint:gosec // as above
					cookie = hex.EncodeToString(sum[:])
					m["v"] = cookie
				}
				if *unknown {
					m["k"] = fmt.Sprintf("%016x%016x", rand.Uint64(), rand.Uint64())
				}
				body, _ := json.Marshal(m)
				req, _ := http.NewRequest(http.MethodPost, *base+"/collect", strings.NewReader(string(body)))
				a := rand.IntN(*addresses)
				ip := netip.AddrFrom4([4]byte{net0[0], net0[1] + byte(a>>16), byte(a >> 8), byte(a)})
				req.Header.Set("X-Forwarded-For", ip.String())
				req.Header.Set("Origin", "https://"+siteHost(*run, s))
				req.Header.Set("Content-Type", "text/plain")
				req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
				t0 := time.Now()
				resp, err := client.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				if err != nil || resp.StatusCode != http.StatusNoContent {
					failed++
					if first == "" && err != nil {
						first = err.Error()
					} else if first == "" {
						first = resp.Status
					}
					if tick == nil {
						time.Sleep(50 * time.Millisecond)
					}
					continue
				}
				lat = append(lat, time.Since(t0))
				if cookie != "" {
					mine[cookie] = true
				}
			}
			mu.Lock()
			defer mu.Unlock()
			all = append(all, lat...)
			res.Failed += failed
			if res.FirstError == "" {
				res.FirstError = first
			}
			for c := range mine {
				seen[c] = true
			}
		})
	}
	wg.Wait()
	secs := time.Since(start).Seconds()
	res.Seconds, res.Answered, res.Visitors = round(secs), int64(len(all)), len(seen)
	res.PerSec, res.Latency = round(float64(len(all))/secs), dist(all)
	return res, nil
}

type visitsStoredResult struct {
	Test        string  `json:"test"`
	Run         string  `json:"run"`
	Expected    int64   `json:"expected"`
	Stored      int64   `json:"stored"`
	APIViews    int64   `json:"api_page_views"`
	APIVisitors int64   `json:"api_visitors"`
	DailyViews  int64   `json:"daily_total_page_views"`
	WaitedSec   float64 `json:"waited_s"`
	Complete    bool    `json:"complete"`
}

// runVisitsStored waits until the visits of a run are stored, and compares them with what the API tells the
// owner and with the daily totals. Without -expect it waits until no more arrive.
func runVisitsStored(args []string) (any, error) {
	fs := flag.NewFlagSet("visits-stored", flag.ExitOnError)
	base := fs.String("base", env("API_URL", "http://localhost:8082"), "API base URL")
	run := fs.String("run", "", "run ID (required)")
	expect := fs.Int64("expect", -1, "visits; -1: unknown")
	visitors := fs.Int64("visitors", -1, "visitors, per website and added up; -1: unknown")
	timeout := fs.Duration("timeout", 5*time.Minute, "give up after")
	_ = fs.Parse(args)
	if *run == "" {
		return nil, fmt.Errorf("-run is required")
	}
	ctx := context.Background()
	db, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close(ctx)
	rows, err := db.Query(ctx, `SELECT site_id::text FROM sites WHERE host LIKE '%.' || $1 || '.load.test'`, *run)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return nil, fmt.Errorf("no websites of run %s (%w)", *run, err)
	}
	res := visitsStoredResult{Test: "visits-stored", Run: *run, Expected: *expect}
	start := time.Now()
	for last, still := int64(-1), 0; still < 5; time.Sleep(2 * time.Second) { // 10 s without a change
		if err := db.QueryRow(ctx, `SELECT count(*) FROM site_events WHERE site_id = ANY($1::uuid[])`, ids).Scan(&res.Stored); err != nil {
			return res, err
		}
		if still++; res.Stored != last || *expect > res.Stored {
			last, still = res.Stored, 0
		}
		if time.Since(start) > *timeout {
			break
		}
	}
	for res.DailyViews != res.Stored && time.Since(start) < *timeout+3*time.Minute { // computed at most once a minute
		if err := db.QueryRow(ctx, `SELECT COALESCE(sum(views), 0)::bigint FROM site_daily
			WHERE site_id = ANY($1::uuid[]) AND dimension = 'total'`, ids).Scan(&res.DailyViews); err != nil {
			return res, err
		}
		time.Sleep(2 * time.Second)
	}
	s, err := login(*base)
	if err != nil {
		return res, err
	}
	for _, id := range ids {
		code, b, err := s.do(http.MethodGet, "/v1/sites/"+id+"/stats", nil)
		if err != nil || code != http.StatusOK {
			return res, fmt.Errorf("statistics: HTTP %d %w", code, err)
		}
		var v struct {
			Totals struct {
				Views    int64 `json:"page_views"`
				Visitors int64 `json:"visitors"`
			} `json:"totals"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			return res, err
		}
		res.APIViews += v.Totals.Views
		res.APIVisitors += v.Totals.Visitors
	}
	res.WaitedSec = round(time.Since(start).Seconds())
	res.Complete = (*expect < 0 || res.Stored == *expect) && (*visitors < 0 || res.APIVisitors == *visitors) &&
		res.APIViews == res.Stored && res.DailyViews == res.Stored
	return res, nil
}

// runSignin signs in -n times, one after the other.
func runSignin(args []string) (any, error) {
	fs := flag.NewFlagSet("signin", flag.ExitOnError)
	base := fs.String("base", env("API_URL", "http://localhost:8082"), "API base URL")
	n := fs.Int("n", 30, "how often")
	pause := fs.Duration("pause", time.Second, "between two")
	_ = fs.Parse(args)
	var lat []time.Duration
	failed := 0
	for range *n {
		t0 := time.Now()
		if _, err := login(*base); err != nil {
			failed++
		} else {
			lat = append(lat, time.Since(t0))
		}
		time.Sleep(*pause)
	}
	return map[string]any{"test": "signin", "failed": failed, "latency": dist(lat)}, nil
}
