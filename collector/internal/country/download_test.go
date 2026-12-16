package country

import (
	"bytes"
	"compress/gzip"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/collector/countrytest"
)

func TestDownload(t *testing.T) {
	pack := func(b []byte) []byte {
		var z bytes.Buffer
		w := gzip.NewWriter(&z)
		_, _ = w.Write(b)
		_ = w.Close()
		return z.Bytes()
	}
	german, french := pack(countrytest.File(map[string]string{"192.0.2.0/24": "DE"})), pack(countrytest.File(map[string]string{"192.0.2.0/24": "FR"}))
	files, asked := map[string][]byte{"/2026-12.gz": german}, []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, strings.Trim(r.URL.Path, "/"))
		b, ok := files[r.URL.Path]
		switch {
		case !ok:
			w.WriteHeader(http.StatusNotFound)
		case b == nil:
			w.WriteHeader(http.StatusBadGateway)
		default:
			_, _ = w.Write(b)
		}
	}))
	defer srv.Close()

	now := time.Date(2027, 1, 1, 0, 5, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "c.mmdb")
	d := Open(path, slog.New(slog.NewTextHandler(t.Output(), nil)))
	s := NewSource(srv.URL + "/{month}.gz")
	s.now = func() time.Time { return now }
	look := func(step, want, requests string) {
		t.Helper()
		asked = nil
		s.update(t.Context(), d)
		d.reload()
		if got := d.Of(netip.MustParseAddr("192.0.2.1")); got != want {
			t.Errorf("%s: %q, want %q", step, got, want)
		}
		if got := strings.Join(asked, " "); got != requests {
			t.Errorf("%s: asked for %q, want %q", step, got, requests)
		}
	}
	look("January is not published yet", "DE", "2027-01.gz 2026-12.gz")
	now = now.Add(time.Minute)
	look("a minute later", "DE", "")
	now = now.Add(time.Hour)
	look("an hour later", "DE", "2027-01.gz")
	files["/2027-01.gz"] = nil
	now = now.Add(time.Hour)
	for _, wait := range []time.Duration{0, 10 * time.Second, 20 * time.Second, 40 * time.Second} {
		now = now.Add(wait - time.Second)
		if wait > 0 {
			look("too early", "DE", "")
		}
		now = now.Add(time.Second)
		look("the server is down", "DE", "2027-01.gz")
	}
	for _, bad := range [][]byte{nil, []byte("no gzip"), pack([]byte("no database")), french[:len(french)/2]} {
		files["/2027-01.gz"] = bad
		now = now.Add(2 * time.Hour)
		look("a broken answer", "DE", "2027-01.gz")
	}
	files["/2027-01.gz"] = french
	now = now.Add(2 * time.Hour)
	look("January", "FR", "2027-01.gz")
	now = now.Add(24 * time.Hour)
	look("the next day", "FR", "")
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".country-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
