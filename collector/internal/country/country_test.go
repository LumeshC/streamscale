package country

import (
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/collector/countrytest"
)

func TestCountry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.mmdb")
	log := slog.New(slog.DiscardHandler)
	of := func(d *DB, a string) string { return d.Of(netip.MustParseAddr(a)) }

	d := Open(path, log)
	if got := of(d, "192.0.2.1"); got != "" || !d.Built().IsZero() {
		t.Errorf("without a file: %q", got)
	}
	write := func(b []byte, age time.Duration) {
		t.Helper()
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		d.reload()
	}
	write(countrytest.File(map[string]string{"192.0.2.0/24": "DE", "2001:db8::/32": "IN", "198.51.100.0/24": "ZZ"}), 3*time.Hour)
	for a, want := range map[string]string{"192.0.2.1": "DE", "192.0.3.1": "", "2001:db8::5": "IN", "198.51.100.1": "", "10.0.0.1": ""} {
		if got := of(d, a); got != want {
			t.Errorf("%s: %q, want %q", a, got, want)
		}
	}
	write([]byte("broken"), 2*time.Hour)
	if got := of(d, "192.0.2.1"); got != "DE" {
		t.Errorf("a broken file replaced the good one: %q", got)
	}
	write(countrytest.File(map[string]string{"192.0.2.0/24": "FR"}), time.Hour)
	if got := of(d, "192.0.2.1"); got != "FR" {
		t.Errorf("a newer file was not taken: %q", got)
	}
}
