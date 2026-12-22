package remotecontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
)

type connection struct {
	Status       string `json:"status"`
	Installation string `json:"installationId"`
	Environment  string `json:"environmentId"`
}

type Device struct {
	ID   string `json:"clientId"`
	Name string `json:"displayName"`
}

type route struct {
	*bridge
	summary json.RawMessage
}

type session struct {
	ctx      context.Context
	proxy    *authproxy.ControlClient
	workers  Workers
	codex    *rpc
	dir      string
	profile  string
	addr     string
	bridges  map[string]*bridge
	ready    chan struct{}
	notify   func() error
	stopConn *net.UnixConn
	relayMu  sync.Mutex
	filter   *relayFilter

	// The private socket serializes local commands. Only published, fully restored bindings
	// are visible to the relay and to the model request handler.
	state     state
	pairCode  string
	pairField string
	pairUntil time.Time
	mu        sync.RWMutex
	routes    map[string]*route
	revoked   map[string]bool
}

func (s *session) persist() error { return saveJSON(filepath.Join(s.dir, "state.json"), s.state) }

func (s *session) active(thread string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rt := s.routes[thread]
	return rt != nil && rt.ready()
}

func (s *session) connect(ctx context.Context) error {
	var status connection
	if err := s.codex.call(ctx, "remoteControl/enable", object{"ephemeral": false}, &status); err != nil {
		return err
	}
	for status.Status != "connected" {
		select {
		case <-ctx.Done():
			return errors.New("could not connect to Remote Control, check the proxy, account and network")
		case <-time.After(250 * time.Millisecond):
		}
		if err := s.codex.call(ctx, "remoteControl/status/read", nil, &status); err != nil {
			return err
		}
	}
	if !validID(status.Installation) || !validID(status.Environment) ||
		(s.state.Installation != "" && s.state.Installation != status.Installation) ||
		(s.state.Environment != "" && s.state.Environment != status.Environment) {
		return errors.New("the Remote Control registration changed, access remains disabled")
	}
	s.state.Installation, s.state.Environment = status.Installation, status.Environment
	return s.persist()
}

func environments(b *bridge) []object {
	return []object{{"environmentId": b.environment, "cwd": "/workspace"}}
}

func (s *session) bind(ctx context.Context, target sandbox.RemoteTarget, tid string) (*route, string, error) {
	b, err := s.newBridge(target)
	if err != nil {
		return nil, "", err
	}
	success := false
	defer func() {
		if !success {
			b.close()
		}
	}()
	call := s.codex.call
	if err = call(ctx, "environment/add", b.params(), nil); err != nil {
		return nil, "", err
	}
	var info struct {
		Cwd string `json:"cwd"`
	}
	if err = call(ctx, "environment/info", object{"environmentId": b.environment}, &info); err != nil ||
		strings.TrimSuffix(strings.TrimPrefix(info.Cwd, "file://"), "/") != "/workspace" || !b.ready() {
		return nil, "", fmt.Errorf("could not start the guest executor in /workspace, check the worker guard and Codex CLI %s in the VM", CodexVersion)
	}
	params := object{"approvalPolicy": "on-request", "sandbox": "danger-full-access"}
	var response struct {
		Thread json.RawMessage `json:"thread"`
	}
	if tid == "" {
		params["cwd"], params["environments"], params["ephemeral"] = "/workspace", environments(b), false
		err = call(ctx, "thread/start", params, &response)
	} else {
		params["threadId"] = tid
		// Restoration only needs the binding. Large histories are fetched on
		// demand through the filtered device connection.
		params["excludeTurns"] = true
		err = call(ctx, "thread/resume", params, &response)
		if err == nil {
			err = call(ctx, "thread/settings/update", object{"threadId": tid, "environments": environments(b)}, nil)
		}
	}
	if err != nil {
		return nil, "", err
	}
	var thread struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(response.Thread, &thread) != nil || !validID(thread.ID) || tid != "" && tid != thread.ID {
		return nil, "", errors.New("unexpected thread identity")
	}
	tid = thread.ID
	if err = call(ctx, "thread/name/set", object{"threadId": tid, "name": title(target.Name)}, nil); err != nil {
		return nil, "", err
	}
	if !b.ready() {
		return nil, "", errors.New("worker disconnected during registration")
	}
	success = true
	return &route{bridge: b, summary: response.Thread}, tid, nil
}

func title(name string) string { return "[" + name + "] Oaiso" }

func (s *session) attach(ctx context.Context, c Command, restore bool) (binding, error) {
	name := c.Name
	if !validID(name) {
		return binding{}, errors.New("invalid VM name")
	}
	i := slices.IndexFunc(s.state.Workers, func(b binding) bool { return b.Name == name })
	target, err := s.workers.RemoteTarget(ctx, name)
	if err != nil {
		return binding{}, err
	}
	if c.WorkerID != "" && (target.ID != c.WorkerID || target.Boot != c.Boot) {
		return binding{}, errors.New("the selected VM changed or restarted, select it again")
	}
	var tid string
	if i >= 0 {
		old := s.state.Workers[i]
		if target.ID != old.ID || target.Boot != old.Boot {
			return binding{}, fmt.Errorf("VM identity changed, run oaiso remote-control remove %s before adding the new VM", name)
		}
		if s.active(old.Thread) {
			return old, nil
		}
		tid = old.Thread
	} else if restore || len(s.state.Workers) >= maxWorkers {
		return binding{}, errors.New("remote worker limit reached")
	}
	rt, thread, err := s.bind(ctx, target, tid)
	if err != nil {
		return binding{}, err
	}
	target.Token = ""
	item := binding{RemoteTarget: target, Thread: thread}
	if i < 0 {
		if slices.ContainsFunc(s.state.Workers, func(b binding) bool { return b.Thread == thread || b.ID == target.ID }) {
			rt.close()
			return binding{}, errors.New("duplicate remote binding")
		}
		s.state.Workers = append(s.state.Workers, item)
		if err = s.persist(); err != nil {
			s.state.Workers = s.state.Workers[:len(s.state.Workers)-1]
			rt.close()
			return binding{}, err
		}
	}
	s.mu.Lock()
	old := s.routes[thread]
	s.routes[thread] = rt
	s.mu.Unlock()
	if old != nil {
		old.close()
	}
	return item, nil
}

func (s *session) remove(ctx context.Context, c Command) error {
	i := slices.IndexFunc(s.state.Workers, func(b binding) bool { return b.Name == c.Name })
	if i < 0 {
		return errors.New("VM is not shared")
	}
	tid := s.state.Workers[i].Thread
	if c.Thread != "" && c.Thread != tid {
		return errors.New("the shared conversation changed, refresh and select it again")
	}
	s.mu.Lock()
	rt := s.routes[tid]
	delete(s.routes, tid)
	s.mu.Unlock()
	if rt != nil {
		rt.close()
	}
	previous := s.state.Workers
	s.state.Workers = slices.Delete(slices.Clone(previous), i, i+1)
	if err := s.persist(); err != nil {
		s.state.Workers = previous
		return fmt.Errorf("detached but could not save removal: %w", err)
	}
	// The route and listener are already gone, even if the thread is unloaded.
	if rt != nil {
		_ = s.codex.call(ctx, "thread/settings/update", object{"threadId": tid, "environments": []object{}}, nil)
	}
	return nil
}

func (s *session) devices(ctx context.Context) ([]Device, error) {
	var list struct {
		Data []Device `json:"data"`
		Next string   `json:"nextCursor"`
	}
	err := s.codex.call(ctx, "remoteControl/client/list", object{"environmentId": s.state.Environment}, &list)
	if err != nil {
		return nil, err
	}
	if list.Next != "" {
		return nil, errors.New("too many paired clients to verify")
	}
	for _, d := range list.Data {
		if !validID(d.ID) {
			return nil, errors.New("invalid paired client ID")
		}
	}
	return list.Data, nil
}

func (s *session) revokedClient(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.revoked[id]
}

func (s *session) revoke(ctx context.Context, id string) error {
	if !validID(id) {
		return errors.New("invalid client ID")
	}
	// Stop accepting calls and replies before any network I/O. A failed
	// device lookup must not leave an already-open stream authorized.
	s.mu.Lock()
	s.revoked[id] = true
	s.mu.Unlock()
	// Save the denial before contacting the service so a restart during a
	// network outage cannot restore access. A storage failure must never
	// prevent the operator from attempting remote revocation.
	pending := slices.Contains(s.state.PendingRevocations, id)
	saved := pending
	if !pending && len(s.state.PendingRevocations) < maxPendingRevocations {
		s.state.PendingRevocations = append(s.state.PendingRevocations, id)
		saved = s.persist() == nil
		if !saved {
			s.state.PendingRevocations = s.state.PendingRevocations[:len(s.state.PendingRevocations)-1]
		}
	}
	unconfirmed := errors.New("device blocked on this host, remote revocation unconfirmed, retry revoke")
	if !saved {
		unconfirmed = errors.New("device blocked for this session only, could not save or confirm revocation, retry revoke before restarting")
	}
	clients, err := s.devices(ctx)
	if err != nil {
		return unconfirmed
	}
	paired := slices.ContainsFunc(clients, func(d Device) bool { return d.ID == id })
	if paired && s.codex.call(ctx, "remoteControl/client/revoke", object{"environmentId": s.state.Environment, "clientId": id}, nil) != nil {
		return unconfirmed
	}
	if i := slices.Index(s.state.PendingRevocations, id); i >= 0 {
		s.state.PendingRevocations = slices.Delete(s.state.PendingRevocations, i, i+1)
		if saved && s.persist() != nil {
			s.state.PendingRevocations = append(s.state.PendingRevocations, id)
			return errors.New("device no longer paired, could not clear its saved block, retry revoke")
		}
	}
	if !paired && !pending {
		return errors.New("unknown paired client")
	}
	return nil
}
