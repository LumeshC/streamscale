// P0-2 end-to-end: website ownership against PostgreSQL with all migrations: the 14 days of websites added
// before, the limits of unverified websites, verification, and the end of the grace period.
package e2e_test

import (
	"context"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/analytics-api/internal/handler"
	"github.com/LumeshC/streamscale/analytics-api/internal/repo"
	"github.com/LumeshC/streamscale/analytics-api/internal/sites"
	"github.com/LumeshC/streamscale/pkg/netguard"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// fakeWeb is the web and DNS as the verifier sees them: TXT records by name.
type fakeWeb struct {
	mu  sync.Mutex
	txt map[string][]string
}

func (f *fakeWeb) set(name, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.txt[name] = []string{value}
}

func (f *fakeWeb) verifier() *sites.Verifier {
	return &sites.Verifier{
		Get: func(_ context.Context, address string, _ int64) (int, *url.URL, []byte, error) {
			u, _ := url.Parse(address)
			return 404, u, nil, nil
		},
		LookupTXT: func(_ context.Context, name string) ([]string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if r, ok := f.txt[name]; ok {
				return r, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		},
	}
}

func TestSiteVerification(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	pgC, err := tcpostgres.Run(ctx, "streamscale-postgres:16-pgvector", tcpostgres.WithDatabase("streamscale"),
		tcpostgres.WithUsername("streamscale"), tcpostgres.WithPassword("streamscale"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatalf("postgres: %v", err)
	}
	t.Cleanup(func() { _ = pgC.Terminate(context.Background()) })
	pgURL, err := pgC.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	// Before P0-2: a user's website, an admin's website and a service key's website.
	const oldUser, oldAdmin = "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000a2"
	files, _ := filepath.Glob(filepath.Join("..", "..", "stream-processor", "internal", "store", "migrations", "*.sql"))
	sort.Strings(files)
	for _, f := range files {
		if strings.Contains(f, "0024_") {
			if _, err := admin.Exec(ctx, `INSERT INTO users (user_id, email, password_hash, role, email_verified_at) VALUES
					('`+oldUser+`', 'old@example.com', 'x', 'user', now()), ('`+oldAdmin+`', 'boss@example.com', 'x', 'admin', now());
				INSERT INTO sites (site_id, owner, url, host, name) VALUES
					('00000000-0000-4000-8000-0000000000b1', 'user:`+oldUser+`', 'https://old.example/', 'old.example', 'Old'),
					('00000000-0000-4000-8000-0000000000b2', 'user:`+oldAdmin+`', 'https://boss.example/', 'boss.example', 'Boss'),
					('00000000-0000-4000-8000-0000000000b3', 'key:ci', 'https://ci.example/', 'ci.example', 'CI')`); err != nil {
				t.Fatal(err)
			}
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(ctx, string(b)); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
	}
	rows, err := admin.Query(ctx, `SELECT host, method, grace_until FROM site_verifications ORDER BY host`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var host string
		var method *string
		var grace *time.Time
		if err := rows.Scan(&host, &method, &grace); err != nil {
			t.Fatal(err)
		}
		switch {
		case method != nil && grace == nil:
			got = append(got, host+"="+*method)
		case method == nil && grace != nil && time.Until(*grace) > 13*24*time.Hour && time.Until(*grace) < 15*24*time.Hour:
			got = append(got, host+"=14 days")
		default:
			got = append(got, host+"=?")
		}
	}
	if strings.Join(got, " ") != "boss.example=operator ci.example=operator old.example=14 days" {
		t.Fatalf("after the migration: %v", got)
	}

	rw := apiPool(t, ctx, pgURL, serviceRoles(t, ctx, admin), true) // the API's own database role (P0-3)
	store := auth.NewPostgres(rw)
	svc := &auth.Service{Store: store, Log: quiet, Throttle: &auth.MemoryThrottle{MaxFailures: 5, Window: 15 * time.Minute},
		Settings: auth.Settings{SessionTTL: 12 * time.Hour, SessionIdle: 2 * time.Hour}}
	siteStore := sites.NewPostgres(rw)
	web := &fakeWeb{txt: map[string][]string{}}
	routes := append((&auth.Handler{Svc: svc}).Routes(), (&sites.Handler{Store: siteStore, Auth: svc,
		Limiter: extraction.NoLimit{}, Policy: netguard.DefaultPolicy(), Verifier: web.verifier(),
		Settings: sites.Settings{DefaultPages: 100, MaxPages: 500, Timeout: time.Hour, VisitDays: 7,
			CheckEvery: time.Minute}}).Routes()...)
	a := handler.New(handler.Options{Repo: repo.NewPostgres(rw), MethodRoutes: routes, Protect: svc.RequireOperator, Log: quiet})
	srv := httptest.NewServer(a.Router(quiet, 10*time.Second))
	t.Cleanup(srv.Close)

	const pw = "a long enough password"
	signIn := func(t *testing.T, email, role string) *browser {
		t.Helper()
		if _, err := svc.CreateUser(ctx, email, pw, role); err != nil {
			t.Fatal(err)
		}
		b := newBrowser(srv.URL)
		if code, m := b.call(t, "POST", "/v1/auth/login", map[string]any{"email": email, "password": pw}); code != 200 {
			t.Fatalf("login %d %v", code, m)
		}
		return b
	}
	add := func(t *testing.T, b *browser, address string) map[string]any {
		t.Helper()
		code, m := b.call(t, "POST", "/v1/sites", map[string]any{"url": address, "authorized": true})
		if code != 201 {
			t.Fatalf("add %s: %d %v", address, code, m)
		}
		return m
	}
	verification := func(m map[string]any) map[string]any { return m["verification"].(map[string]any) }
	cancelReport := func(t *testing.T, b *browser, id string) {
		t.Helper()
		if code, m := b.call(t, "POST", "/v1/reports/"+id+"/cancel", nil); code != 200 {
			t.Fatalf("cancel %d %v", code, m)
		}
	}

	t.Run("an unverified website gets one small report and no checks", func(t *testing.T) {
		ana := signIn(t, "ana@example.com", "user")
		s := add(t, ana, "https://www.shop.example/")
		v := verification(s)
		if code, m := ana.call(t, "GET", "/v1/sites", nil); code != 200 || m["counts_visitors"] != false {
			t.Errorf("list without a collector: %d %v", code, m)
		}
		if v["status"] != "pending" || v["report_pages"] != 25.0 || v["free_report_used"] != false || v["dns_name"] != "shop.example" ||
			v["dns_value"] != "streamscale-verify="+v["token"].(string) || v["file_url"] != "https://www.shop.example/.well-known/streamscale-verify.txt" {
			t.Fatalf("new website: %v", v)
		}
		id := s["site_id"].(string)
		if code, m := ana.call(t, "POST", "/v1/sites/"+id+"/reports", map[string]any{"page_limit": 26}); code != 403 || codeOf(m) != "site_unverified" {
			t.Fatalf("26 pages: %d %v", code, m)
		}
		code, rep := ana.call(t, "POST", "/v1/sites/"+id+"/reports", nil)
		if code != 202 || rep["page_limit"] != 25.0 {
			t.Fatalf("first report: %d %v", code, rep)
		}
		cancelReport(t, ana, rep["report_id"].(string))
		if code, m := ana.call(t, "POST", "/v1/sites/"+id+"/reports", map[string]any{"page_limit": 5}); code != 403 || codeOf(m) != "site_unverified" {
			t.Fatalf("second report: %d %v", code, m)
		}
		if code, m := ana.call(t, "PATCH", "/v1/sites/"+id, map[string]any{"monitoring": true}); code != 403 || codeOf(m) != "site_unverified" {
			t.Fatalf("monitoring: %d %v", code, m)
		}

		// Removing and adding it again changes nothing: same code, report used.
		if code, m := ana.call(t, "DELETE", "/v1/sites/"+id, nil); code != 204 {
			t.Fatalf("delete %d %v", code, m)
		}
		again := add(t, ana, "https://shop.example/")
		if v2 := verification(again); v2["token"] != v["token"] || v2["free_report_used"] != true || v2["status"] != "pending" {
			t.Fatalf("added again: %v", v2)
		}
		id = again["site_id"].(string)

		// Someone else gets another code for the same website, and their own free report.
		ben := signIn(t, "ben@example.com", "user")
		if vb := verification(add(t, ben, "https://shop.example/")); vb["token"] == v["token"] || vb["free_report_used"] != false {
			t.Fatalf("another user: %v", vb)
		}

		// Nothing on the website yet.
		code, m := ana.call(t, "POST", "/v1/sites/"+id+"/verify", nil)
		if code != 200 || verification(m["site"].(map[string]any))["status"] != "pending" ||
			!strings.Contains(*strp(verification(m["site"].(map[string]any))["check_error"]), "dns: missing") || len(m["attempts"].([]any)) != 3 {
			t.Fatalf("verify without code: %d %v", code, m)
		}
		// Ben's code proves nothing for Ana.
		web.set("shop.example", "streamscale-verify="+verification(add(t, signIn(t, "cat@example.com", "user"), "https://shop.example/"))["token"].(string))
		if code, m := ana.call(t, "POST", "/v1/sites/"+id+"/verify", nil); code != 200 || verification(m["site"].(map[string]any))["status"] != "pending" {
			t.Fatalf("someone else's code: %d %v", code, m)
		}
		web.set("shop.example", "streamscale-verify="+v["token"].(string))
		code, m = ana.call(t, "POST", "/v1/sites/"+id+"/verify", nil)
		vv := verification(m["site"].(map[string]any))
		if code != 200 || vv["status"] != "verified" || vv["method"] != "dns" || vv["check_error"] != nil || vv["report_pages"] != 500.0 {
			t.Fatalf("verified: %d %v", code, m)
		}
		if code, m := ana.call(t, "POST", "/v1/sites/"+id+"/reports", map[string]any{"page_limit": 200}); code != 202 {
			t.Fatalf("report after verification: %d %v", code, m)
		}
		if code, m := ana.call(t, "PATCH", "/v1/sites/"+id, map[string]any{"monitoring": true}); code != 200 {
			t.Fatalf("monitoring after verification: %d %v", code, m)
		}
		// Verified stays verified, even when the record goes.
		web.set("shop.example", "")
		if code, m := ana.call(t, "POST", "/v1/sites/"+id+"/verify", nil); code != 200 || m["attempts"] != nil ||
			verification(m["site"].(map[string]any))["status"] != "verified" {
			t.Fatalf("verified again: %d %v", code, m)
		}
	})

	t.Run("admins need not verify", func(t *testing.T) {
		boss := signIn(t, "chief@example.com", "admin")
		s := add(t, boss, "https://admin.example/")
		if v := verification(s); v["status"] != "verified" || v["method"] != "operator" {
			t.Fatalf("admin's website: %v", v)
		}
	})

	t.Run("an old website keeps everything for 14 days, then loses its checks", func(t *testing.T) {
		if _, err := admin.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE user_id = $1`, oldUser, mustHash(t, pw)); err != nil {
			t.Fatal(err)
		}
		old := newBrowser(srv.URL)
		if code, m := old.call(t, "POST", "/v1/auth/login", map[string]any{"email": "old@example.com", "password": pw}); code != 200 {
			t.Fatalf("login %d %v", code, m)
		}
		const id = "00000000-0000-4000-8000-0000000000b1"
		code, m := old.call(t, "PATCH", "/v1/sites/"+id, map[string]any{"monitoring": true})
		if code != 200 || verification(m)["status"] != "grace" || verification(m)["grace_until"] == nil {
			t.Fatalf("monitoring in the grace period: %d %v", code, m)
		}
		code, rep := old.call(t, "POST", "/v1/sites/"+id+"/reports", map[string]any{"page_limit": 100})
		if code != 202 {
			t.Fatalf("big report in the grace period: %d %v", code, rep)
		}
		cancelReport(t, old, rep["report_id"].(string))
		if n, err := siteStore.StopUnverified(ctx, time.Now().UTC()); err != nil || n != 0 {
			t.Fatalf("stopped during the grace period: %d %v", n, err)
		}

		// The 14 days are over.
		if _, err := admin.Exec(ctx, `UPDATE site_verifications SET grace_until = now() - interval '1 minute' WHERE host = 'old.example'`); err != nil {
			t.Fatal(err)
		}
		if n, err := siteStore.StopUnverified(ctx, time.Now().UTC()); err != nil || n != 1 {
			t.Fatalf("stopped after the grace period: %d %v", n, err)
		}
		_, m = old.call(t, "GET", "/v1/sites/"+id, nil)
		if verification(m)["status"] != "pending" || m["monitoring"].(map[string]any)["state"] != "off" {
			t.Fatalf("after the grace period: %v", m)
		}
		// The reports before P0-2 don't count: one small report is left.
		if code, m := old.call(t, "POST", "/v1/sites/"+id+"/reports", nil); code != 202 || m["page_limit"] != 25.0 {
			t.Fatalf("report after the grace period: %d %v", code, m)
		}
		// An admin's old website is not stopped.
		var on bool
		if _, err := admin.Exec(ctx, `INSERT INTO site_monitors (site_id, enabled, since, next_check_at, next_report_at)
			VALUES ('00000000-0000-4000-8000-0000000000b2', true, now(), now(), now() + interval '1 day')`); err != nil {
			t.Fatal(err)
		}
		if _, err := siteStore.StopUnverified(ctx, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, `SELECT enabled FROM site_monitors WHERE site_id = '00000000-0000-4000-8000-0000000000b2'`).Scan(&on); err != nil || !on {
			t.Fatalf("admin's checks: %v %v", on, err)
		}
	})

	t.Run("deleting the account deletes its verifications", func(t *testing.T) {
		dan := signIn(t, "dan@example.com", "user")
		add(t, dan, "https://dan.example/")
		if code, m := dan.call(t, "DELETE", "/v1/me", map[string]any{"password": pw, "confirm": "DELETE"}); code != 200 {
			t.Fatalf("delete account %d %v", code, m)
		}
		var n int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM site_verifications WHERE host = 'dan.example'`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("verifications left: %d %v", n, err)
		}
	})
}

func strp(v any) *string {
	s, _ := v.(string)
	return &s
}

func mustHash(t *testing.T, pw string) string {
	t.Helper()
	h, err := auth.HashPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
