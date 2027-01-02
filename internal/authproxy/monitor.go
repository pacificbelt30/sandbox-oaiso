package authproxy

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	EventLimit  = 256
	flightLimit = 64
)

// Only normalized route families, server-owned names and fixed reason codes
// cross this boundary. Never retain requests, URLs, headers or error strings.
type ConsoleEvent struct {
	Sequence  uint64    `json:"sequence"`
	At        time.Time `json:"at"`
	Action    string    `json:"action"`
	Container string    `json:"container,omitempty"`
	Route     string    `json:"route,omitempty"`
	Status    int       `json:"status,omitempty"`
	Reason    string    `json:"reason,omitempty"`
}

type Flight struct {
	ID              uint64    `json:"id"`
	Container       string    `json:"container"`
	Route           string    `json:"route"`
	StartedAt       time.Time `json:"started_at"`
	SessionIssuedAt time.Time `json:"session_issued_at"`
}

type Traffic struct {
	Requests      int64         `json:"requests"`
	InFlight      int64         `json:"in_flight"`
	Completed     int64         `json:"completed"`
	Errors        int64         `json:"errors"`
	Denied        int64         `json:"denied"`
	Canceled      int64         `json:"canceled"`
	ErrorPercent  float64       `json:"error_percent"`
	Responses     int64         `json:"responses"`
	MeanHeaderMS  float64       `json:"mean_header_ms"`
	LastRequestAt time.Time     `json:"last_request_at,omitzero"`
	LastFailure   *ConsoleEvent `json:"last_failure,omitempty"`
}

type Monitor struct {
	Window      *EventWindow   `json:"event_window,omitempty"`
	Traffic     Traffic        `json:"traffic"`
	Flights     []Flight       `json:"flights"`
	Events      []ConsoleEvent `json:"events"`
	Alerts      []Finding      `json:"alerts"`
	Diagnostics []Finding      `json:"diagnostics"`
}

// Lock order is Proxy.mu then monitor.mu. No I/O or calls back into Proxy
// under monitor.mu. The event ring and list of live requests are bounded
// independently of uptime, caller input and request volume.
type monitor struct {
	mu       sync.Mutex
	total    Traffic
	flights  map[uint64]Flight
	events   [EventLimit]ConsoleEvent
	sequence uint64
}

func (m *monitor) appendLocked(e ConsoleEvent) ConsoleEvent {
	e.At = time.Now().UTC()
	m.sequence++
	e.Sequence = m.sequence
	m.events[(e.Sequence-1)%EventLimit] = e
	return e
}

func (m *monitor) event(action, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.appendLocked(ConsoleEvent{Action: action, Container: name})
}

// Bootstrap and OAuth requests have their own authentication paths. Keep
// failures in history without counting them as AI/broker traffic.
func (m *monitor) authFailure(route string, status int, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	action := "error"
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		action = "denied"
	}
	m.appendLocked(ConsoleEvent{Action: action, Route: route, Status: status, Reason: reason})
}

func (t Traffic) snapshot() Traffic {
	if t.Completed != 0 {
		t.ErrorPercent = 100 * float64(t.Errors) / float64(t.Completed)
	}
	if t.LastFailure != nil {
		last := *t.LastFailure
		t.LastFailure = &last
	}
	return t
}

// snapshotLocked returns the ring in chronological order, even after wrap.
func (m *monitor) snapshotLocked(q StatusQuery) *Monitor {
	s := &Monitor{Traffic: m.total.snapshot(), Alerts: []Finding{}, Diagnostics: []Finding{}}
	if q.View == "" || q.View == ViewSummary || (q.View == ViewDiagnose && q.Worker == "") {
		s.Events = make([]ConsoleEvent, 0, min(m.sequence, EventLimit))
		for i := m.sequence - min(m.sequence, EventLimit); i < m.sequence; i++ {
			s.Events = append(s.Events, m.events[i%EventLimit])
		}
	}
	if q.View == "" || q.View == ViewTraffic {
		s.Flights = make([]Flight, 0, len(m.flights))
		for _, f := range m.flights {
			s.Flights = append(s.Flights, f)
		}
	}
	return s
}

func sortFlights(flights []Flight) {
	slices.SortFunc(flights, func(a, b Flight) int { return a.StartedAt.Compare(b.StartedAt) })
}

func routeFamily(r *http.Request) string {
	route := "openai"
	switch {
	case strings.HasPrefix(r.URL.Path, "/broker/"):
		return "broker"
	case strings.HasPrefix(r.URL.Path, "/anthropic/"):
		route = "anthropic"
	}
	if isWebSocketRequest(r) {
		route += "-ws"
	}
	return route
}

// A rejected credential is never used to attribute a request to a worker.
func (m *monitor) reject(r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.appendLocked(ConsoleEvent{Action: "denied", Route: routeFamily(r), Status: http.StatusUnauthorized, Reason: "worker_auth"})
	m.total.Requests++
	m.total.LastRequestAt = e.At
	m.total.Completed++
	m.total.Denied++
	m.total.Errors++
	m.total.LastFailure = &e
}

type activityKey struct{}

// Request-local fields are owned by the handler goroutine. No observation
// wraps the HTTP writer or reads a stream, so Flush and Hijack stay intact.
type activity struct {
	monitor *monitor
	worker  *Traffic
	flight  Flight
	status  int
	reason  string
}

func (m *monitor) start(r *http.Request, rec *tokenRecord) *activity {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for _, t := range []*Traffic{&m.total, &rec.traffic} {
		t.Requests++
		t.InFlight++
		t.LastRequestAt = now.UTC()
	}
	f := Flight{ID: uint64(m.total.Requests), Container: rec.ContainerName, Route: routeFamily(r), StartedAt: now, SessionIssuedAt: rec.IssuedAt.UTC()}
	if len(m.flights) < flightLimit {
		if m.flights == nil {
			m.flights = make(map[uint64]Flight)
		}
		public := f
		public.StartedAt = now.UTC()
		m.flights[f.ID] = public
	}
	return &activity{monitor: m, worker: &rec.traffic, flight: f}
}

// Measure time to response headers (upgrade for WebSocket), independently
// of the lifetime of streamed responses. Reasons must be fixed local codes.
func observeResponse(r *http.Request, status int, reason string) {
	a, _ := r.Context().Value(activityKey{}).(*activity)
	if a == nil || r.Context().Err() != nil {
		return
	}
	if a.status == 0 {
		ms := float64(time.Since(a.flight.StartedAt)) / float64(time.Millisecond)
		a.monitor.mu.Lock()
		for _, t := range []*Traffic{&a.monitor.total, a.worker} {
			t.Responses++
			t.MeanHeaderMS += (ms - t.MeanHeaderMS) / float64(t.Responses)
		}
		a.monitor.mu.Unlock()
	}
	a.status, a.reason = status, reason
}

func (a *activity) finish(ctx context.Context) {
	m := a.monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.flights, a.flight.ID)
	e := ConsoleEvent{Container: a.flight.Container, Route: a.flight.Route, Status: a.status, Reason: a.reason}
	switch {
	case ctx.Err() != nil:
		e.Action, e.Reason = "canceled", "request_canceled"
	case e.Status >= 400 || e.Reason != "":
		e.Action = "error"
		if e.Status == 401 || e.Status == 403 || e.Status == 429 || e.Reason == "usage_byte_limit" || strings.HasPrefix(e.Reason, "model_policy_") {
			e.Action = "denied"
		}
		if e.Reason == "" {
			switch e.Status {
			case http.StatusUnauthorized, http.StatusForbidden:
				e.Reason = "upstream_auth"
			case http.StatusTooManyRequests:
				e.Reason = "upstream_rate_limit"
			default:
				e.Reason = "upstream_http"
			}
		}
	}
	if e.Action != "" {
		e = m.appendLocked(e)
	}
	for _, t := range []*Traffic{&m.total, a.worker} {
		t.InFlight--
		t.Completed++
		switch e.Action {
		case "canceled":
			t.Canceled++
		case "denied", "error":
			t.Errors++
			if e.Action == "denied" {
				t.Denied++
			}
			t.LastFailure = &e
		}
	}
}
