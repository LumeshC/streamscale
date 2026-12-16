package country

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

const (
	maxFile = 100 << 20 // unpacked; DB-IP Country Lite has about 8 MB
	maxGap  = time.Hour // between failed downloads, after 10, 20, 40, ... seconds
)

var errNotPublished = errors.New("not published")

// Source makes a DB fetch a new file itself: one a month, {month} in url stands for 2026-12. The request
// goes through HTTPS_PROXY if that is set.
type Source struct {
	URL    string
	Client *http.Client
	now    func() time.Time
	next   time.Time // no download before this
	done   time.Time // month of the last download, in case the file says it was made earlier
	failed int       // in a row
}

func NewSource(url string) *Source {
	return &Source{URL: url, Client: &http.Client{Timeout: 2 * time.Minute}, now: time.Now}
}

// update downloads the file of this month unless the one in use is from this month. Until that is
// published, or if it fails, the old file stays in use.
func (s *Source) update(ctx context.Context, d *DB) {
	now := s.now().UTC()
	built := d.Built()
	if now.Before(s.next) || !built.IsZero() && !built.Before(monthStart(now)) || s.done.Equal(monthStart(now)) {
		return
	}
	month := now
	gap := min(maxGap, 10*time.Second<<min(s.failed, 10))
	err := s.fetch(ctx, month, d.path)
	if errors.Is(err, errNotPublished) && built.IsZero() {
		month = monthStart(now).AddDate(0, 0, -1) // the first days of a month: better last month's than none
		err = s.fetch(ctx, month, d.path)
	}
	if errors.Is(err, errNotPublished) || month != now {
		gap = maxGap // it will not be there in a few seconds either
	}
	s.next = now.Add(gap)
	if err != nil {
		if !errors.Is(err, errNotPublished) {
			s.failed++
		}
		d.log.Warn("country database not downloaded", "next_try", gap.String(), "month", month.Format("2006-01"),
			"have", !built.IsZero(), "err", err)
		return
	}
	s.done, s.failed = monthStart(month), 0
	d.log.Info("country database downloaded", "month", month.Format("2006-01"))
}

func monthStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// fetch replaces the file only by one that can be read completely.
func (s *Source) fetch(ctx context.Context, month time.Time, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.ReplaceAll(s.URL, "{month}", month.Format("2006-01")), nil)
	if err != nil {
		return err
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return errNotPublished
	default:
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	z, err := gzip.NewReader(resp.Body)
	if err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(z, maxFile+1))
	if err != nil {
		return err
	}
	if len(b) > maxFile {
		return fmt.Errorf("larger than %d bytes", maxFile)
	}
	r, err := maxminddb.OpenBytes(b)
	if err != nil {
		return err
	}
	if err := r.Verify(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".country-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(b)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
