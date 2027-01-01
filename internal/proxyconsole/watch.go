package proxyconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
)

// An event cursor belongs to one process, before filtering by worker. Only
// the initial snapshot is limited. Surface any wrap between polls explicitly.
type eventCursor struct {
	started  time.Time
	sequence uint64
	seen     bool
}

func (c *eventCursor) read(s authproxy.ProxyStatus, name string, limit int) (Report, bool, error) {
	restarted := c.seen && !c.started.Equal(s.StartedAt)
	following := c.seen && !restarted
	if following {
		limit = authproxy.EventLimit
	}
	r, err := NewReport(s, Events, name, limit)
	if err != nil {
		return r, false, err
	}
	events := s.Monitor.Events
	r.Restarted = restarted
	if following && len(events) > 0 {
		if first := events[0].Sequence; first > c.sequence+1 {
			r.Missed = first - c.sequence - 1
		}
		for len(r.Events) > 0 && r.Events[0].Sequence <= c.sequence {
			r.Events = r.Events[1:]
		}
	}
	c.seen, c.started, c.sequence = true, s.StartedAt, 0
	if len(events) > 0 {
		c.sequence = events[len(events)-1].Sequence
	}
	return r, !following || r.Missed != 0 || len(r.Events) != 0, nil
}

type Query struct {
	View, Worker string
	Limit        int
	JSON, Watch  bool
}

func (q Query) Run(ctx context.Context, client authproxy.ConsoleService, out io.Writer) error {
	var cursor eventCursor
	for {
		s, err := client.ProxyStatus(ctx)
		if err != nil {
			return err
		}
		var r Report
		printNow := true
		if q.View == Events && q.Watch {
			r, printNow, err = cursor.read(s, q.Worker, q.Limit)
		} else {
			r, err = NewReport(s, q.View, q.Worker, q.Limit)
		}
		if err != nil {
			return err
		}
		if printNow {
			if q.JSON {
				err = json.NewEncoder(out).Encode(r)
			} else {
				_, err = fmt.Fprintln(out, r.String())
			}
		}
		if err != nil || !q.Watch {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
