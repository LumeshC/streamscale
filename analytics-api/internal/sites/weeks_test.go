package sites

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestWeeklyTimes(t *testing.T) {
	parse := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for now, want := range map[string]string{
		"2026-12-14T00:30:00+01:00": "2026-12-14T00:00:00+01:00", // Monday
		"2026-12-13T23:30:00+01:00": "2026-12-07T00:00:00+01:00", // Sunday
		"2026-03-30T12:00:00+02:00": "2026-03-30T00:00:00+02:00", // the week before was an hour shorter
		"2027-01-01T12:00:00+01:00": "2026-12-28T00:00:00+01:00",
	} {
		if got := monday("Europe/Berlin", parse(now)); !got.Equal(parse(want)) {
			t.Errorf("monday(%s) = %s, want %s", now, got, want)
		}
	}
	zone, _ := time.LoadLocation("Asia/Tokyo")
	minutes := map[int]bool{}
	for i := range 50 {
		id := fmt.Sprint("site-", i)
		now := parse("2026-12-16T12:00:00Z")
		for range 3 {
			next := nextWeekly(id, "Asia/Tokyo", now)
			l := next.In(zone)
			if l.Weekday() != time.Monday || l.Hour() < 3 || l.Hour() > 4 || !next.After(now) || next.Sub(now) > 7*24*time.Hour {
				t.Fatalf("after %s comes %s", now, l)
			}
			minutes[l.Hour()*60+l.Minute()] = true
			now = next
		}
	}
	if len(minutes) < 20 {
		t.Errorf("all at the same time: %v", minutes)
	}
}

func TestWeekChanges(t *testing.T) {
	list := func(d Digest) string {
		var s []string
		for _, c := range d.changes() {
			s = append(s, c.Item+" "+c.Change)
		}
		return strings.Join(s, ", ")
	}
	u := func(up, down, ms int) Uptime { return Uptime{Up: up, Down: down, ResponseMS: &ms} }
	b := func(up, down, ms int) *Uptime { v := u(up, down, ms); return &v }
	for name, c := range map[string]struct {
		d    Digest
		want string
	}{
		"first week":                 {Digest{Uptime: u(100, 5, 900)}, ""},
		"nothing known":              {Digest{Before: &Uptime{Unknown: 5}}, ""},
		"same":                       {Digest{Uptime: u(2016, 0, 300), Before: b(2016, 1, 290)}, ""},
		"from 0.1 points":            {Digest{Uptime: u(999, 1, 300), Before: b(1000, 0, 300)}, "uptime worse"},
		"up again":                   {Digest{Uptime: u(1000, 0, 300), Before: b(900, 100, 300)}, "uptime better"},
		"a little slower":            {Digest{Uptime: u(9, 0, 399), Before: b(9, 0, 300)}, ""},
		"much but relatively little": {Digest{Uptime: u(9, 0, 2300), Before: b(9, 0, 2000)}, ""},
		"slower":                     {Digest{Uptime: u(9, 0, 400), Before: b(9, 0, 300)}, "response worse"},
		"report": {Digest{Report: &weekReport{New: 2, Resolved: 3, PhoneMS: p[int64](2000), PhoneOld: p[int64](4000)}},
			"findings worse, load_time better, findings better"},
	} {
		if got := list(c.d); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestDowntimeStaysInThePeriod(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 14, h, 0, 0, 0, time.UTC) }
	ten, end := at(10), at(23)
	got := downtime([]Outage{{StartedAt: at(1), LastDownAt: at(3), EndedAt: &ten}, {StartedAt: at(20), LastDownAt: at(21)},
		{StartedAt: at(22), LastDownAt: at(22), EndedAt: &end}}, at(8), at(22))
	if got != 3*time.Hour { // 8 to 10, and 20 to 21: nobody knows about later
		t.Errorf("downtime %s", got)
	}
}

func TestMonitorState(t *testing.T) {
	now := time.Now()
	gap := 15 * time.Minute
	ago := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	up, down := checkUp, checkDown
	for name, c := range map[string]struct {
		m    MonitorState
		want string
	}{
		"never on":      {MonitorState{}, stateOff},
		"off again":     {MonitorState{WatchedSince: ago(time.Hour), LastCheckAt: ago(time.Minute), result: &down, DownSince: ago(time.Hour)}, stateOff},
		"just on":       {MonitorState{Enabled: true, WatchedSince: ago(time.Second)}, stateStarting},
		"on again":      {MonitorState{Enabled: true, WatchedSince: ago(time.Second), LastCheckAt: ago(time.Minute), result: &down}, stateStarting},
		"never checked": {MonitorState{Enabled: true, WatchedSince: ago(time.Hour)}, stateNotChecked},
		"up":            {MonitorState{Enabled: true, WatchedSince: ago(time.Hour), LastCheckAt: ago(time.Minute), result: &up}, checkUp},
		"down":          {MonitorState{Enabled: true, WatchedSince: ago(time.Hour), LastCheckAt: ago(time.Minute), result: &down, DownSince: ago(time.Minute)}, checkDown},
		"asleep":        {MonitorState{Enabled: true, WatchedSince: ago(time.Hour), LastCheckAt: ago(16 * time.Minute), result: &down, DownSince: ago(time.Hour)}, stateNotChecked},
	} {
		m := c.m
		m.settle(now, gap)
		if m.State != c.want || (m.DownSince != nil) != (c.want == checkDown) {
			t.Errorf("%s: %+v, want %s", name, m, c.want)
		}
	}
}
