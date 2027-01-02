package authproxy

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ViewSummary  = "summary"
	ViewTraffic  = "traffic"
	ViewAlerts   = "alerts"
	ViewDiagnose = "diagnose"
	ViewEvents   = "events"
)

// The zero value is reserved for the complete, backwards-compatible status.
// Only event reads carry a cursor, tied to one proxy process.
type StatusQuery struct {
	View      string    `json:"view"`
	Worker    string    `json:"container,omitempty"`
	Limit     int       `json:"limit,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	After     uint64    `json:"after,omitempty"`
}

type scopedStatus struct {
	Query  StatusQuery `json:"query"`
	Status ProxyStatus `json:"status"`
}

func (q StatusQuery) valid() bool {
	if len(q.Worker) > 255 || !utf8.ValidString(q.Worker) || strings.ContainsAny(q.Worker, "\r\n\x00") {
		return false
	}
	switch q.View {
	case ViewEvents:
		return q.Limit >= 1 && q.Limit <= EventLimit && (q.After == 0 || !q.StartedAt.IsZero())
	case ViewSummary:
		if q.Worker != "" {
			return false
		}
	case ViewTraffic, ViewAlerts, ViewDiagnose:
	default:
		return false
	}
	return q.Limit == 0 && q.StartedAt.IsZero() && q.After == 0
}

func (q StatusQuery) params() url.Values {
	v := url.Values{"view": {q.View}}
	if q.Worker != "" {
		v.Set("container", q.Worker)
	}
	if q.Limit != 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if !q.StartedAt.IsZero() {
		v.Set("started_at", q.StartedAt.UTC().Format(time.RFC3339Nano))
		v.Set("after", strconv.FormatUint(q.After, 10))
	}
	return v
}

func parseStatusQuery(raw string) (StatusQuery, bool) {
	if len(raw) > 2048 {
		return StatusQuery{}, false
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return StatusQuery{}, false
	}
	q := StatusQuery{View: v.Get("view"), Worker: v.Get("container")}
	if v.Has("limit") {
		q.Limit, err = strconv.Atoi(v.Get("limit"))
		if err != nil {
			return StatusQuery{}, false
		}
	}
	if v.Has("started_at") {
		q.StartedAt, err = time.Parse(time.RFC3339Nano, v.Get("started_at"))
		if err != nil {
			return StatusQuery{}, false
		}
		q.After, err = strconv.ParseUint(v.Get("after"), 10, 64)
		if err != nil {
			return StatusQuery{}, false
		}
	}
	// Reject duplicates, unknown fields, empty values and ambiguous cursors.
	return q, q.valid() && v.Encode() == q.params().Encode()
}

// ReadStatus keeps older proxies and in-process ConsoleService implementations
// usable. Never retry a failed scoped read against a different endpoint.
func ReadStatus(ctx context.Context, client ConsoleService, q StatusQuery) (ProxyStatus, error) {
	if !q.valid() {
		return ProxyStatus{}, fmt.Errorf("invalid auth proxy status query")
	}
	if scoped, ok := client.(interface {
		readStatus(context.Context, StatusQuery) (ProxyStatus, error)
	}); ok {
		q.StartedAt = q.StartedAt.UTC()
		return scoped.readStatus(ctx, q)
	}
	return client.ProxyStatus(ctx)
}

func (r *RemoteProxy) readStatus(ctx context.Context, q StatusQuery) (ProxyStatus, error) {
	if !r.scopedStatus {
		return r.ProxyStatus(ctx)
	}
	var page scopedStatus
	if err := r.consoleRequest(ctx, "/admin/status?"+q.params().Encode(), nil, &page); err != nil {
		return ProxyStatus{}, err
	}
	s := page.Status
	if page.Query != q || s.Profile != r.profileName || s.ObservedAt.IsZero() || s.StartedAt.IsZero() || s.Sessions == nil || s.Monitor == nil || !q.matches(s) {
		return ProxyStatus{}, fmt.Errorf("auth proxy changed or sent an invalid scoped status, reconnect")
	}
	return s, nil
}

func (q StatusQuery) matches(s ProxyStatus) bool {
	if q.Worker != "" && (len(s.Sessions) > 1 || len(s.Sessions) == 1 && s.Sessions[0].Container != q.Worker) {
		return false
	}
	m := s.Monitor
	if q.View != ViewEvents && (m.Window != nil || len(m.Events) != 0) {
		return false
	}
	// Empty result arrays mean "none". A missing or null array must not
	// turn a broken response into an all-clear report.
	switch q.View {
	case ViewSummary:
		return m.Alerts != nil && m.Diagnostics != nil
	case ViewAlerts, ViewDiagnose:
		return (q.Worker != "" || len(s.Sessions) == 0) && m.Alerts != nil && (q.View == ViewAlerts || m.Diagnostics != nil)
	case ViewTraffic:
		for _, session := range s.Sessions {
			if session.Traffic == nil {
				return false
			}
		}
		return m.Flights != nil && len(m.Flights) <= flightLimit
	case ViewEvents:
		return len(s.Sessions) == 0 && q.matchesEvents(m, s.StartedAt)
	}
	return false
}

func (q StatusQuery) matchesEvents(m *Monitor, started time.Time) bool {
	w := m.Window
	if w == nil || m.Events == nil || w.First > w.Last || (w.First == 0) != (w.Last == 0) || w.Last-w.First >= EventLimit {
		return false
	}
	var prev uint64
	limit := q.Limit
	if q.StartedAt.Equal(started) {
		prev = q.After
		if prev > w.Last {
			return false
		}
		limit = EventLimit
	}
	// An unfiltered cursor must receive every retained event in its range
	// before it can advance. A worker filter can legitimately return fewer.
	expected := min(w.Last-prev, uint64(limit))
	if q.Worker == "" {
		if uint64(len(m.Events)) != expected {
			return false
		}
		prev = w.Last - expected
	} else if uint64(len(m.Events)) > expected {
		return false
	}
	for _, event := range m.Events {
		if event.Sequence <= prev || event.Sequence < w.First || event.Sequence > w.Last || (q.Worker != "" && event.Container != q.Worker) {
			return false
		}
		prev = event.Sequence
	}
	return true
}

// EventWindow tracks the unfiltered ring. Workers with no new events still
// advance to Last, and overwrites can be detected before filtering.
type EventWindow struct {
	First uint64 `json:"first"`
	Last  uint64 `json:"last"`
}

func (m *monitor) eventsLocked(q StatusQuery, started time.Time) *Monitor {
	first := m.sequence - min(m.sequence, EventLimit)
	window := &EventWindow{Last: m.sequence}
	if m.sequence != 0 {
		window.First = first + 1
	}
	limit := q.Limit
	if !q.StartedAt.IsZero() && q.StartedAt.Equal(started) {
		first = max(first, q.After)
		limit = EventLimit
	}
	events := []ConsoleEvent{}
	for i := m.sequence; i > first && len(events) < limit; i-- {
		ev := m.events[(i-1)%EventLimit]
		if q.Worker == "" || ev.Container == q.Worker {
			events = append(events, ev)
		}
	}
	slices.Reverse(events)
	return &Monitor{Window: window, Events: events}
}
