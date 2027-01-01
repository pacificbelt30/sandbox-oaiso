package taskboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

type waitingService struct {
	approval.Service
	waiting  bool
	workerID string
}

func (s *waitingService) ListApprovals(_ context.Context, filter string) ([]approval.Summary, error) {
	if filter != s.workerID {
		return nil, errors.New("must filter by full worker ID")
	}
	if !s.waiting {
		return nil, nil
	}
	return []approval.Summary{{WorkerID: s.workerID, ID: "not-for-the-task-journal"}}, nil
}

func TestTaskTracksApprovalAndRemainsStoppable(t *testing.T) {
	s, task := fixture(t)
	a, _ := Current(task)
	runtime := s.Runtime.(*fakeRuntime)
	st := runtime.states[a.Name]
	st.BackgroundAgent = true
	runtime.states[a.Name] = st
	pending := &waitingService{waiting: true, workerID: st.ID}
	s.Approvals = func(context.Context) (approval.Service, error) { return pending, nil }
	syncTask := func(want string) {
		t.Helper()
		v, err := s.Sync(t.Context(), task.ID)
		active, ok := Current(v)
		if err != nil || !ok || v.State != want || active.State != want || active.Worker != st.ID {
			t.Fatalf("state=%q, error=%v", v.State, err)
		}
		data, _ := json.Marshal(v)
		if bytes.Contains(data, []byte("not-for-the-task-journal")) {
			t.Fatal("live request persisted")
		}
	}
	syncTask("awaiting_approval")
	if _, err := s.Run(t.Context(), task.ID); err == nil {
		t.Fatal("duplicate launch while waiting")
	}
	if _, err := s.Review(t.Context(), task.ID); err == nil {
		t.Fatal("reviewed a live task")
	}
	pending.waiting = false
	syncTask("running")
	pending.waiting = true
	syncTask("awaiting_approval")
	s.Approvals = func(context.Context) (approval.Service, error) { return nil, errors.New("admin offline") }
	if _, err := s.Sync(t.Context(), task.ID); err == nil || !strings.Contains(err.Error(), "admin offline") {
		t.Fatal("missing operator API error", err)
	}
	v, err := s.Stop(t.Context(), task.ID)
	if err != nil || v.State != "cancelled" {
		t.Fatal("operator outage blocked stop", err)
	}
}
