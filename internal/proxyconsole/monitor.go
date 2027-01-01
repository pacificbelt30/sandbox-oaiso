package proxyconsole

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
)

const (
	Traffic           = "traffic"
	Diagnose          = "diagnose"
	Alerts            = "alerts"
	Events            = "events"
	DefaultEventLimit = 20
)

func IsReport(name string) bool {
	switch name {
	case Traffic, Diagnose, Alerts, Events:
		return true
	}
	return false
}

type WorkerTraffic struct {
	Container string            `json:"container"`
	Traffic   authproxy.Traffic `json:"traffic"`
}

// Report is a read-only projection of one status response. Keep empty result
// arrays in JSON so callers can distinguish "none" from an unsupported view.
type Report struct {
	View        string                   `json:"view"`
	Worker      string                   `json:"worker,omitempty"`
	StartedAt   time.Time                `json:"started_at"`
	ObservedAt  time.Time                `json:"observed_at"`
	Traffic     *authproxy.Traffic       `json:"traffic,omitempty"`
	Workers     []WorkerTraffic          `json:"workers,omitzero"`
	Flights     []authproxy.Flight       `json:"flights,omitzero"`
	Events      []authproxy.ConsoleEvent `json:"events,omitzero"`
	Missed      uint64                   `json:"missed_events,omitempty"`
	Restarted   bool                     `json:"restarted,omitempty"`
	Alerts      []authproxy.Finding      `json:"alerts,omitzero"`
	Diagnostics []authproxy.Finding      `json:"diagnostics,omitzero"`
}

// NewReport also powers the live TUI. Filtering or truncating it must not
// change the dashboard snapshot or a pending confirmation.
func NewReport(s authproxy.ProxyStatus, view, name string, limit int) (Report, error) {
	r := Report{View: view, Worker: name, StartedAt: s.StartedAt, ObservedAt: s.ObservedAt}
	m := s.Monitor
	if m == nil {
		return r, fmt.Errorf("monitoring unavailable, update the auth proxy and reconnect")
	}
	var worker authproxy.Session
	if name != "" && view != Events {
		i := slices.IndexFunc(s.Sessions, func(w authproxy.Session) bool { return w.Container == name })
		if i < 0 {
			return r, fmt.Errorf("worker session missing or expired, check events for its history")
		}
		worker = s.Sessions[i]
	}
	switch view {
	case Traffic:
		r.Traffic = &m.Traffic
		r.Flights = []authproxy.Flight{}
		for _, f := range m.Flights {
			if name == "" || f.Container == name && f.SessionIssuedAt.Equal(worker.IssuedAt) {
				r.Flights = append(r.Flights, f)
			}
		}
		if name != "" {
			if worker.Traffic == nil {
				return r, fmt.Errorf("worker traffic unavailable")
			}
			r.Traffic = worker.Traffic
		} else {
			r.Workers = []WorkerTraffic{}
			for _, w := range s.Sessions {
				if w.Traffic != nil {
					r.Workers = append(r.Workers, WorkerTraffic{w.Container, *w.Traffic})
				}
			}
		}
	case Events:
		if limit < 1 || limit > authproxy.EventLimit {
			return r, fmt.Errorf("event limit must be 1 to %d", authproxy.EventLimit)
		}
		r.Events = []authproxy.ConsoleEvent{}
		for _, e := range m.Events {
			if name == "" || e.Container == name {
				r.Events = append(r.Events, e)
			}
		}
		r.Events = r.Events[max(0, len(r.Events)-limit):]
	case Diagnose, Alerts:
		r.Alerts = filterFindings(m.Alerts, name, worker.Provider)
		if view == Diagnose {
			r.Diagnostics = filterFindings(m.Diagnostics, name, worker.Provider)
		}
	default:
		return r, fmt.Errorf("unknown monitor view")
	}
	return r, nil
}

func filterFindings(findings []authproxy.Finding, name, provider string) []authproxy.Finding {
	results := []authproxy.Finding{}
	for _, f := range findings {
		// Unattributed failures are deliberately never assigned to a worker.
		if name == "" || f.Container == name || f.Provider != "" && (provider == "any" || provider == f.Provider) || f.Code == "credentials_revoked" || f.Code == "no_credentials" {
			results = append(results, f)
		}
	}
	return results
}

func trafficLine(t authproxy.Traffic) string {
	latency := "n/a"
	if t.Responses > 0 {
		latency = fmt.Sprintf("%.1f ms", t.MeanHeaderMS)
	}
	return fmt.Sprintf("%d requests · %d in flight · %d/%d errors (%.1f%%) · mean headers %s",
		t.Requests, t.InFlight, t.Errors, t.Completed, t.ErrorPercent, latency)
}

func writeFindings(b *strings.Builder, findings []authproxy.Finding) {
	for _, f := range findings {
		scope := "proxy"
		if f.Container != "" {
			scope = Text(f.Container)
		} else if f.Provider != "" {
			scope = Text(f.Provider)
		}
		fmt.Fprintf(b, "\n%s  %s  %s", strings.ToUpper(Text(f.Level)), scope, Text(f.Code))
		if !f.At.IsZero() {
			fmt.Fprintf(b, "  %s", timestamp(f.At))
		}
		fmt.Fprintf(b, "\n  %s", Text(f.Message))
	}
}

func (r Report) String() string {
	var b strings.Builder
	title := map[string]string{Traffic: "Traffic", Events: "Events", Alerts: "Alerts", Diagnose: "Diagnostics"}[r.View]
	if r.Worker != "" {
		title += " · " + Text(r.Worker)
	}
	fmt.Fprintf(&b, "%s  %s", title, timestamp(r.ObservedAt))
	switch r.View {
	case Traffic:
		t := r.Traffic
		fmt.Fprintf(&b, "\n%s\n%d denied · %d canceled · %d header samples", trafficLine(*t), t.Denied, t.Canceled, t.Responses)
		if t.InFlight > 0 {
			fmt.Fprintf(&b, "\n\nIn flight (%d of %d)", len(r.Flights), t.InFlight)
			for _, f := range r.Flights {
				fmt.Fprintf(&b, "\n#%d  %s  %s  open %s", f.ID, Text(f.Container), Text(f.Route), max(0, r.ObservedAt.Sub(f.StartedAt).Round(time.Second)))
			}
		}
		if len(r.Workers) > 0 {
			b.WriteString("\n\nCurrent sessions")
		}
		for _, w := range r.Workers {
			fmt.Fprintf(&b, "\n%s  %s", Text(w.Container), trafficLine(w.Traffic))
		}
	case Events:
		if r.Restarted {
			b.WriteString("\nProxy restarted. Showing the new history.")
		}
		if r.Missed > 0 {
			fmt.Fprintf(&b, "\n%d proxy events were overwritten between polls.", r.Missed)
		}
		if len(r.Events) == 0 {
			b.WriteString("\nNo matching events in retained history.")
		}
		for _, e := range r.Events {
			fmt.Fprintf(&b, "\n#%d  %s  %s", e.Sequence, timestamp(e.At), Text(e.Action))
			if e.Container != "" {
				fmt.Fprintf(&b, "  %s", Text(e.Container))
			}
			if e.Route != "" {
				fmt.Fprintf(&b, "  %s", Text(e.Route))
			}
			if e.Status != 0 {
				fmt.Fprintf(&b, "  HTTP %d", e.Status)
			}
			if e.Reason != "" {
				fmt.Fprintf(&b, "  %s", Text(e.Reason))
			}
		}
	case Alerts, Diagnose:
		if r.View == Diagnose {
			b.WriteString("\nLocal checks and recent failures (5m). No upstream probe.")
		}
		if len(r.Diagnostics)+len(r.Alerts) == 0 {
			if r.View == Alerts {
				b.WriteString("\nNo active alerts.")
			} else {
				b.WriteString("\nNo issues detected in the observed state.")
			}
		}
		writeFindings(&b, r.Alerts)
		writeFindings(&b, r.Diagnostics)
	}
	return b.String()
}
