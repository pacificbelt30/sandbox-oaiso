// Package proxyconsole presents the authenticated host view of an auth proxy.
package proxyconsole

import (
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
)

// Text keeps user-controlled names and model IDs on one terminal line.
func Text(s string) string {
	quoted := strconv.Quote(s)
	return quoted[1 : len(quoted)-1]
}

func timestamp(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.UTC().Format(time.RFC3339)
}

func Remaining(expires, now time.Time) string {
	return max(time.Duration(0), expires.Sub(now).Round(time.Second)).String()
}

func models(ids []string, empty string) string {
	if len(ids) == 0 {
		return empty
	}
	return Text(strings.Join(ids, ", "))
}

func provider(p authproxy.ProviderStatus) string {
	if p.Mode != "oauth" {
		return Text(p.Mode)
	}
	return fmt.Sprintf("OAuth  refreshable=%t  expiry=%s", p.Refreshable, timestamp(p.ExpiresAt))
}

func limit[T int | int64](value T) string {
	if value == 0 {
		return "unlimited"
	}
	return fmt.Sprint(value)
}

func Summary(s authproxy.ProxyStatus) string {
	var active, paused, unbound, expired int
	var inFlight int64
	for _, session := range s.Sessions {
		switch session.State {
		case authproxy.SessionActive:
			active++
		case authproxy.SessionPaused:
			paused++
		case authproxy.SessionUnbound:
			unbound++
		case authproxy.SessionTLSExpired:
			expired++
		}
		inFlight += session.InFlight
	}
	result := fmt.Sprintf("%d active  %d paused  %d unbound  %d in flight", active, paused, unbound, inFlight)
	if expired != 0 {
		result += fmt.Sprintf("  %d TLS expired", expired)
	}
	return result
}

func Overview(s authproxy.ProxyStatus) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Auth proxy  %s\nStarted     %s  (uptime %s)\nObserved    %s\n",
		Text(s.Version), timestamp(s.StartedAt), s.ObservedAt.Sub(s.StartedAt).Round(time.Second), timestamp(s.ObservedAt))
	source := Text(s.Source)
	if s.Profile != "" {
		source += " " + Text(s.Profile)
	}
	if s.Revoked {
		source += " (REVOKED)"
	}
	fmt.Fprintf(&b, "Credentials %s\nOpenAI      %s\nAnthropic   %s\n", source, provider(s.OpenAI), provider(s.Anthropic))
	fmt.Fprintf(&b, "Workers     token required  mTLS=%t  default TTL=%ds\n", s.WorkerMTLS, s.DefaultTTL)
	fmt.Fprintf(&b, "Models      %s\n", models(s.AllowedModels, "no proxy-wide restriction"))
	fmt.Fprintf(&b, "Controls    broker routes=%d  usage ledger=%t  audit=%t\n", s.BrokerRoutes, s.UsageLedger, s.Audit)
	fmt.Fprintf(&b, "Network     upstream proxy=%t  block private=%t\n", s.UpstreamProxy, s.BlockPrivate)
	n := s.NetworkResources
	fmt.Fprintf(&b, "Limits      connections=%s  per source=%s  bytes/s per source=%s\n",
		limit(n.MaxConnections), limit(n.MaxConnectionsPerSource), limit(n.BytesPerSecond))
	fmt.Fprintf(&b, "Sessions    %s\n", Summary(s))
	if s.Monitor != nil {
		fmt.Fprintf(&b, "Traffic     %s\nAlerts      %d active · %d diagnostics (see alerts and diagnose)\n", trafficLine(s.Monitor.Traffic), len(s.Monitor.Alerts), len(s.Monitor.Diagnostics))
	}
	b.WriteString("Provider modes reflect loaded credentials. No upstream check or inference performed.")
	return b.String()
}

func SessionTable(s authproxy.ProxyStatus) string {
	if len(s.Sessions) == 0 {
		return "No unexpired worker sessions."
	}
	var b strings.Builder
	table := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "WORKER\tSTATE\tPROVIDER\tREQUESTS\tIN FLIGHT\tREMAINING\tEXPIRES")
	for _, w := range s.Sessions {
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%d\t%d\t%s\t%s\n", Text(w.Container),
			Text(w.State), Text(w.Provider), w.Requests, w.InFlight, Remaining(w.ExpiresAt, s.ObservedAt), timestamp(w.ExpiresAt))
	}
	_ = table.Flush()
	return strings.TrimSuffix(b.String(), "\n")
}

func Detail(d authproxy.SessionDetail) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Worker      %s\nState       %s  provider=%s  mTLS=%t  bound=%t\n",
		Text(d.Container), Text(d.State), Text(d.Provider), d.WorkerMTLS, d.MTLSBound)
	if d.Profile != "" {
		fmt.Fprintf(&b, "Profile     %s\n", Text(d.Profile))
	}
	if !d.MTLSExpiresAt.IsZero() {
		fmt.Fprintf(&b, "Certificate %s  (%s left)\n", timestamp(d.MTLSExpiresAt), Remaining(d.MTLSExpiresAt, d.ObservedAt))
	}
	fmt.Fprintf(&b, "Issued      %s\nExpires     %s  (%s left)\nObserved    %s\n",
		timestamp(d.IssuedAt), timestamp(d.ExpiresAt), Remaining(d.ExpiresAt, d.ObservedAt), timestamp(d.ObservedAt))
	fmt.Fprintf(&b, "Activity    %d authenticated requests  %d in flight\n", d.Requests, d.InFlight)
	if !d.LastRequestAt.IsZero() {
		fmt.Fprintf(&b, "Last request %s\n", timestamp(d.LastRequestAt))
	}
	fmt.Fprintf(&b, "Proxy models   %s\n", models(d.ProxyModels, "unrestricted"))
	workerModels := "inherit proxy policy"
	if d.ModelPolicy != nil {
		workerModels = models(d.ModelPolicy.AllowedModels, "deny all")
	}
	fmt.Fprintf(&b, "Worker models  %s\n", workerModels)
	switch u := d.Usage; {
	case !d.Metered:
		b.WriteString("Usage       no execution budget\n")
	case u == nil:
		b.WriteString("Usage       budget configured, counters unavailable\n")
	default:
		concurrent := limit(u.Policy.MaxConcurrent)
		if u.Policy.MaxConcurrent == 0 && u.Policy.MaxTokens > 0 {
			concurrent = "1 (token cap)"
		}
		fmt.Fprintf(&b, "Budget      requests %d/%s  concurrent %d/%s\n", u.Requests, limit(u.Policy.MaxRequests), u.Active, concurrent)
		fmt.Fprintf(&b, "            bytes %d/%s  tokens %d/%s\n", u.Bytes, limit(u.Policy.MaxBytes), u.Tokens, limit(u.Policy.MaxTokens))
		fmt.Fprintf(&b, "            unmetered=%d  indeterminate=%t\n", u.UnmeteredRequests, u.Indeterminate)
	}
	fmt.Fprintf(&b, "Revision    %s", Text(d.Revision))
	if d.Traffic != nil {
		fmt.Fprintf(&b, "\nTraffic     %s", trafficLine(*d.Traffic))
	}
	writeFindings(&b, d.Alerts)
	writeFindings(&b, d.Diagnostics)
	return b.String()
}
