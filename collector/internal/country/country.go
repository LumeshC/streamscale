// Package country finds the country of an IP address in a local MMDB file (DB-IP Country Lite).
package country

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"sync/atomic"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

// DB answers from memory and takes over a newer file without a restart.
type DB struct {
	path   string
	log    *slog.Logger
	reader atomic.Pointer[maxminddb.Reader]
	mod    time.Time // of the file in use; only Open and Watch touch it
}

// Open loads the file. A missing or broken file is not an error: countries are unknown until
// there is a good one.
func Open(path string, log *slog.Logger) *DB {
	d := &DB{path: path, log: log}
	if path == "" {
		log.Warn("no country database configured: countries are unknown")
		return d
	}
	d.reload()
	return d
}

// Watch looks for a newer file until ctx ends, and with a source fetches it.
func (d *DB) Watch(ctx context.Context, every time.Duration, src *Source) {
	if d.path == "" {
		return
	}
	look := func() {
		if src != nil {
			src.update(ctx, d)
		}
		d.reload()
	}
	look()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			look()
		}
	}
}

func (d *DB) reload() {
	st, err := os.Stat(d.path)
	if err != nil {
		if d.reader.Load() == nil {
			d.log.Warn("country database not readable: countries are unknown", "missing", errors.Is(err, fs.ErrNotExist))
		}
		return
	}
	if st.ModTime().Equal(d.mod) {
		return
	}
	// Read into memory, not mapped: the file may be replaced while a lookup runs.
	b, err := os.ReadFile(d.path)
	var r *maxminddb.Reader
	if err == nil {
		r, err = maxminddb.OpenBytes(b)
	}
	if err != nil {
		d.log.Error("country database not usable; keeping the previous one", "err", err)
		return
	}
	d.mod = st.ModTime()
	d.reader.Store(r)
	d.log.Info("country database loaded", "type", r.Metadata.DatabaseType, "built", d.Built().Format(time.DateOnly))
}

// Built is when the database in use was made; zero: there is none.
func (d *DB) Built() time.Time {
	r := d.reader.Load()
	if r == nil {
		return time.Time{}
	}
	return time.Unix(int64(r.Metadata.BuildEpoch), 0).UTC() //nolint:gosec // a date
}

// Of returns the country code of an address, or "" if it is unknown.
func (d *DB) Of(a netip.Addr) string {
	r := d.reader.Load()
	if r == nil || !a.IsValid() {
		return ""
	}
	var code string
	if err := r.Lookup(a).DecodePath(&code, "country", "iso_code"); err != nil || len(code) != 2 ||
		code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' || code == "ZZ" {
		return ""
	}
	return code
}
