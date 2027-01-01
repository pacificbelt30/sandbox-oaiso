// Package agentbridge drives a single agent turn in a verified worker.
// The only network operation here is a worker-authenticated, blocking POST
// per native approval. There is no guest listener or host admin credential.
package agentbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/approvalwire"
	"github.com/pacificbelt30/codex-dock/internal/strictjson"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

type object = map[string]any

type Config struct {
	Agent, Task, Model, Policy string
	Endpoint, Token            string
	ClaudeArgs                 []string
}

type pending struct {
	key    string
	fileID string
	cancel context.CancelFunc
	reply  func(bool) object
}

type answer struct {
	request *pending
	allow   bool
	err     error
}

type session struct {
	config  Config
	stdin   *json.Encoder
	stdout  io.Writer
	http    *http.Client
	ctx     context.Context
	answers chan answer
	pending map[string]*pending
	wg      sync.WaitGroup
	ready   bool
	done    bool

	// One Codex thread, one turn. File change details arrive separately.
	thread, turn string
	waitingID    string
	files        map[string]json.RawMessage
}

// Run launches the CLI with a private stdio pair. No task text is parsed as
// an argument, and only one goroutine ever writes to the agent.
func Run(ctx context.Context, cfg Config) error {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" ||
		!strings.HasPrefix(cfg.Token, "cdx-") || cfg.Task == "" {
		return errors.New("invalid background agent configuration")
	}
	var args []string
	switch cfg.Agent {
	case "codex":
		if cfg.Policy != "untrusted" && cfg.Policy != "on-request" {
			return errors.New("invalid background Codex policy")
		}
		args = []string{"app-server", "--listen", "stdio://"}
	case "claude":
		args = append(args, cfg.ClaudeArgs...)
		if !slices.Contains(args, "--permission-mode") {
			args = append(args, "--permission-mode", "manual")
		}
		args = append(args, "--print", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--permission-prompt-tool", "stdio")
	default:
		return errors.New("invalid background agent")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.Agent, args...)
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("start background %s: %w", cfg.Agent, err)
	}
	s := &session{config: cfg, stdin: json.NewEncoder(input), stdout: os.Stdout, http: &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       approvalwire.Timeout + 15*time.Second,
	}}
	err = s.drive(ctx, output)
	_ = input.Close()
	if err != nil {
		cancel()
	}
	// Let the official CLI finish persisting state after its terminal event,
	// but never leave a worker running forever after the last result.
	timer := time.AfterFunc(5*time.Second, cancel)
	defer timer.Stop()
	if waitErr := cmd.Wait(); err == nil && waitErr != nil {
		err = fmt.Errorf("background %s exited: %w", cfg.Agent, waitErr)
	}
	return err
}

func (s *session) drive(ctx context.Context, output io.Reader) error {
	s.ctx, s.pending, s.answers = ctx, make(map[string]*pending), make(chan answer, approvalwire.MaxParallel)
	s.files = make(map[string]json.RawMessage)
	readerCtx, stop := context.WithCancel(ctx)
	defer func() {
		stop()
		for _, req := range s.pending {
			req.cancel()
		}
		s.wg.Wait()
	}()
	if s.config.Agent == "codex" {
		s.waitingID = "1"
		if err := s.send(object{"id": 1, "method": "initialize", "params": object{"clientInfo": object{"name": "oaiso", "title": "Oaiso", "version": "1"}}}); err != nil {
			return err
		}
	} else if err := s.send(object{"type": "control_request", "request_id": "oaiso-init", "request": object{"subtype": "initialize"}}); err != nil {
		return err
	}
	// Keep reading during review. Both CLIs can withdraw outstanding requests
	// or raise several independent requests before receiving an answer.
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		scan := bufio.NewScanner(output)
		scan.Buffer(make([]byte, 64<<10), 8<<20)
		for scan.Scan() {
			select {
			case lines <- bytes.Clone(scan.Bytes()):
			case <-readerCtx.Done():
				return
			}
		}
	}()
	// A cold VM must page in the native CLI and load project state before
	// it can acknowledge initialization. Bound that wait separately from
	// the lifetime of each pending action and keep cancellation immediate.
	startup := time.NewTimer(3 * time.Minute)
	defer startup.Stop()
	for !s.done {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-startup.C:
			if !s.ready {
				return errors.New("background agent initialization timed out")
			}
		case a := <-s.answers:
			if s.pending[a.request.key] != a.request {
				continue
			}
			s.withdraw(a.request.key)
			if a.err != nil {
				return a.err
			}
			if err := s.send(a.request.reply(a.allow)); err != nil {
				return err
			}
		case line, ok := <-lines:
			if !ok {
				return errors.New("agent stream ended before the turn finished")
			}
			var err error
			if s.config.Agent == "codex" {
				err = s.codex(line)
			} else {
				err = s.claude(line)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *session) send(v object) error {
	if err := s.stdin.Encode(v); err != nil {
		return errors.New("cannot write to background agent")
	}
	return nil
}

func (s *session) withdraw(key string) {
	if q := s.pending[key]; q != nil {
		q.cancel()
		delete(s.pending, key)
	}
}

func (s *session) review(key, kind, tool string, details object, reply func(bool) object) error {
	if key == "" || len(key) > 512 || s.pending[key] != nil || len(s.pending) >= approvalwire.MaxParallel {
		return errors.New("invalid or excessive pending requests")
	}
	detail, err := json.Marshal(details)
	if err != nil {
		return errors.New("invalid approval details")
	}
	a := approvalwire.Action{Kind: kind, Tool: tool, Details: detail}
	body, err := json.Marshal(a)
	if err != nil || !a.Valid(s.config.Agent) || len(body) > approvalwire.MaxBytes || bytes.Contains(body, []byte(s.config.Token)) {
		// Never ask the operator to accept a partial or redacted action.
		return s.send(reply(false))
	}
	ctx, cancel := context.WithCancel(s.ctx)
	q := &pending{key: key, cancel: cancel, reply: reply}
	s.pending[key] = q
	s.wg.Go(func() {
		allow, err := s.ask(ctx, body)
		select {
		case s.answers <- answer{request: q, allow: allow, err: err}:
		case <-ctx.Done():
		}
	})
	return nil
}

func (s *session) ask(ctx context.Context, data []byte) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.config.Endpoint, "/")+approvalwire.Path, bytes.NewReader(data))
	if err != nil {
		return false, errors.New("invalid approval endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Codex-Token", s.config.Token)
	resp, err := s.http.Do(req)
	if err != nil {
		return false, errors.New("approval connection closed")
	}
	defer func() { _ = resp.Body.Close() }()
	var a approvalwire.Answer
	if resp.StatusCode != http.StatusOK || strictjson.Decode(resp.Body, 1024, &a) != nil || a.Decision != approval.Approve && a.Decision != approval.Deny {
		return false, errors.New("approval unavailable or expired")
	}
	return a.Decision == approval.Approve, nil
}
