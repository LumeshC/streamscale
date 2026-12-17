package sites

// Phase 15.2: what the owner sees of the checks.

import (
	"net/http"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
)

const day = 24 * time.Hour

// periods of the strip over time: how long, and in how many slots.
var periods = map[string]struct {
	length time.Duration
	slots  int
}{"24h": {day, 48}, "7d": {7 * day, 42}, "30d": {30 * day, 30}}

type reliabilityView struct {
	Monitoring MonitorState      `json:"monitoring"`
	EveryS     int               `json:"interval_seconds"`
	Uptime     map[string]Uptime `json:"uptime"` // by period
	Period     string            `json:"period"`
	Slots      []uptimeSlot      `json:"slots"`
	Outages    []Outage          `json:"outages"` // newest first, at most 100 of the last 13 months
}

func (h *Handler) reliability(w http.ResponseWriter, r *http.Request) {
	s, err := h.site(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	q := httpx.ParseQuery(r, "period")
	v := reliabilityView{Period: q.Enum("period", "24h", "24h", "7d", "30d"), Uptime: map[string]Uptime{}, Monitoring: s.Monitor}
	if err := q.Err(); err != nil {
		fail(w, r, err)
		return
	}
	every := h.Settings.CheckEvery
	if every <= 0 { // checks made before they were switched off in the settings
		every = 5 * time.Minute
	}
	now := time.Now().UTC()
	v.EveryS = int(every.Seconds())
	v.Monitoring.settle(now, missedChecks*every)
	for name, p := range periods {
		u, err := h.Store.uptime(r.Context(), s.ID, now.Add(-p.length), now, 1, every)
		if err != nil {
			fail(w, r, err)
			return
		}
		v.Uptime[name] = u[0].Uptime
	}
	p := periods[v.Period]
	if v.Slots, err = h.Store.uptime(r.Context(), s.ID, now.Add(-p.length), now, p.slots, every); err == nil {
		v.Outages, err = h.Store.outages(r.Context(), s.ID, now.Add(-keptOutages), now, 100)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	if v.Outages == nil {
		v.Outages = []Outage{}
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (h *Handler) listWeeks(w http.ResponseWriter, r *http.Request) {
	s, err := h.site(r)
	if err == nil {
		err = httpx.ParseQuery(r).Err()
	}
	var weeks []Week
	if err == nil {
		weeks, err = h.Store.weeks(r.Context(), s.ID)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	if weeks == nil {
		weeks = []Week{}
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": weeks})
}
