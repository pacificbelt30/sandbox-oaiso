package sandbox_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	dn "github.com/docker/docker/api/types/network"
	"github.com/docker/go-connections/nat"
	"github.com/pacificbelt30/codex-dock/internal/engine"
	"github.com/pacificbelt30/codex-dock/internal/taskboard"
	"github.com/pacificbelt30/codex-dock/pkg/cxd"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/localapi"
)

//go:embed testdata/approval-probe.py
var approvalProbe string

// The test-only auth proxy replaces only the fixed upstreams with local
// fixtures. Both pinned CLIs, the node, the mTLS relay and the admin API run
// in the same layout as deployed workers.
func TestKataBackgroundApprovals(t *testing.T) {
	if os.Getenv("CODEX_DOCK_KATA_E2E") != "1" {
		t.Skip("requires a disposable Kata node and the network fixture image")
	}
	binary, image, fixture := os.Getenv("CODEX_DOCK_KATA_TEST_BINARY"), os.Getenv("CODEX_DOCK_KATA_TEST_IMAGE"), os.Getenv("CODEX_DOCK_KATA_NETWORK_PROXY_IMAGE")
	if binary == "" || image == "" || fixture == "" {
		t.Fatal("matching operator CLI, pinned worker and test proxy required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	node, err := engine.NewClient()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Close() })
	name := fmt.Sprintf("approvals-%d", time.Now().UnixNano())
	network, err := node.NetworkCreate(ctx, name+"-operator", dn.CreateOptions{Driver: "bridge"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := node.NetworkRemove(context.Background(), network.ID); e != nil {
			t.Error(e)
		}
	})
	const secret = "synthetic-approval-operator-key-fixture"
	port := nat.Port("18081/tcp")
	user := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	proxy, err := node.ContainerCreate(ctx, &container.Config{Image: fixture, User: user,
		Labels:       map[string]string{"io.codex-dock.proxy-layout": "approvals-acceptance"},
		Env:          []string{"OPENAI_API_KEY=sk-network-fixture-invalid", "ANTHROPIC_API_KEY=fixture-anthropic-key", "CXD_KATA_APPROVAL_FIXTURE=1"},
		Cmd:          []string{"proxy", "serve", "--role", "auth", "--listen", "0.0.0.0:18080", "--admin-listen", "egress:18081", "--admin-secret", secret, "--worker-mtls"},
		ExposedPorts: nat.PortSet{port: {}}},
		&container.HostConfig{Runtime: "runc", NetworkMode: container.NetworkMode(network.ID), CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges:true"}, PortBindings: nat.PortMap{port: {{HostIP: "127.0.0.1"}}}}, nil, nil, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := node.ContainerRemove(context.Background(), proxy.ID, container.RemoveOptions{Force: true}); e != nil {
			t.Error(e)
		}
	})
	if err = node.ContainerStart(ctx, proxy.ID, container.StartOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := node.ContainerInspect(ctx, proxy.ID)
	if err != nil {
		t.Fatal(err)
	}
	ports := info.NetworkSettings.Ports[port]
	if len(ports) != 1 || ports[0].HostIP != "127.0.0.1" {
		t.Fatal("expected a private admin port")
	}
	settings := cxd.Options{ProxyAdminURL: "http://127.0.0.1:" + ports[0].HostPort, ProxyContainerURL: "http://" + name + ":18080", ProxyAdminSecret: secret, StateDir: t.TempDir()}
	if err = os.Chmod(settings.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	client, err := cxd.Open(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	for attempt := 0; ; attempt++ {
		caps, e := client.ProxyCapabilities(ctx)
		if e == nil && caps.BackgroundApprovals && caps.WorkerMTLS {
			break
		}
		if attempt >= 100 {
			t.Fatalf("approval capabilities: %+v %v", caps, e)
		}
		time.Sleep(50 * time.Millisecond)
	}
	config := filepath.Join(t.TempDir(), "config.toml")
	contents := fmt.Sprintf("default_image = %q\nauto_build = false\n[proxy]\nadmin_url = %q\ncontainer_url = %q\nadmin_secret = %q\n", image, settings.ProxyAdminURL, settings.ProxyContainerURL, secret)
	if err = os.WriteFile(config, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"codex", "claude"} {
		for _, action := range []string{approval.Deny, approval.Approve} {
			t.Run(agent+"/"+action, func(t *testing.T) {
				project := t.TempDir()
				marker := filepath.Join(project, "cxd-"+agent+"-tool.txt")
				run := func(args ...string) []byte {
					t.Helper()
					cmd := exec.CommandContext(ctx, binary, append([]string{"--config", config}, args...)...)
					cmd.Dir = project
					// The CLI reconciles the enabled providers with the proxy at
					// launch. Match the two synthetic credentials on both sides.
					cmd.Env = append(cmd.Environ(), "OPENAI_API_KEY=sk-network-fixture-invalid", "ANTHROPIC_API_KEY=fixture-anthropic-key")
					var stderr bytes.Buffer
					cmd.Stderr = &stderr
					data, e := cmd.Output()
					if e != nil {
						t.Fatalf("operator %s: %v %.700s", args[0], e, stderr.String())
					}
					return data
				}
				var worker cxd.Worker
				var e error
				workerName := name + "-" + agent + "-" + action
				const task = "Run the approval fixture command."
				var syncTask func(string)
				var taskStore string
				if agent == "codex" {
					worker, e = client.Launch(ctx, cxd.LaunchRequest{RequestID: workerName, Image: image, Agent: agent, BackgroundTask: task, Model: "gpt-5.4", ProjectDir: project, NoInternet: true, User: user, ApprovalMode: "suggest"})
				} else if action == approval.Approve {
					taskStore = filepath.Join(t.TempDir(), "tasks")
					attempt, sync := launchApprovalTask(t, ctx, run, project, image, task, taskStore)
					syncTask = sync
					worker, e = client.Get(ctx, attempt.Worker)
					marker = filepath.Join(attempt.Workspace, filepath.Base(marker))
				} else {
					run("run", "--image", image, "--project", project, "--name", workerName, "--agent", agent, "--agent-policy", "interactive", "--model", "claude-sonnet-4-6", "--task", task, "--detach", "--keep", "--no-internet")
					worker, e = client.Get(ctx, workerName)
				}
				if worker.ID != "" {
					t.Cleanup(func() {
						cleanup, stop := context.WithTimeout(context.Background(), time.Minute)
						defer stop()
						if err := client.Remove(cleanup, worker.ID, true); err != nil {
							t.Error(err)
						}
					})
				}
				if e != nil {
					t.Fatal(e)
				}
				view, e := node.ContainerInspect(ctx, worker.ID)
				if e != nil {
					t.Fatal(e)
				}
				if got := view.Config.Labels["codex-dock.task"]; got != "("+agent+" background)" {
					t.Fatal("missing background task description")
				}
				for _, v := range view.Config.Labels {
					if strings.Contains(v, task) || strings.Contains(v, secret) {
						t.Fatal("approval contents or authority leaked into worker labels")
					}
				}
				waitForRequest := func() approval.Request {
					t.Helper()
					var req approval.Request
					deadline := time.Now().Add(4 * time.Minute)
					for {
						items, e := client.ListApprovals(ctx, worker.ID)
						if e != nil {
							t.Fatal(e)
						}
						if len(items) != 0 {
							if len(items) != 1 || items[0].Agent != agent || items[0].WorkerID != worker.ID || items[0].Worker != worker.Name {
								t.Fatal("wrong approval binding")
							}
							list := run("approval", "list", "--worker", worker.Name, "--json")
							if !bytes.Contains(list, []byte(items[0].ID)) || bytes.Contains(list, []byte("cxd-"+agent+"-tool.txt")) {
								t.Fatal("missing or sensitive summary")
							}
							data := run("approval", "show", items[0].ID, "--json")
							if json.Unmarshal(data, &req) != nil || req.ID != items[0].ID || !bytes.Contains(req.Details, []byte(filepath.Base(marker))) {
								t.Fatal("action missing from review")
							}
							break
						}
						status, e := client.Get(ctx, worker.ID)
						if e != nil || status.Status != "running" || time.Now().After(deadline) {
							t.Fatalf("no live request (status %q, %v): %.1400s", status.Status, e, run("logs", worker.ID))
						}
						time.Sleep(200 * time.Millisecond)
					}
					if _, e := os.Stat(marker); !os.IsNotExist(e) {
						t.Fatal("tool ran before the decision")
					}
					return req
				}
				req := waitForRequest()
				if agent == "codex" && action == approval.Deny {
					// Restart the very same worker and reuse its placeholder.
					// An old request must never authorize the new turn.
					old := req.ID
					if err := client.Stop(ctx, worker.ID, 5*time.Second); err != nil {
						t.Fatal(err)
					}
					if _, err := client.GetApproval(ctx, old); !errors.Is(err, approval.ErrStale) {
						t.Fatalf("stopped worker still awaiting approval: %v", err)
					}
					if err := client.Start(ctx, worker.ID); err != nil {
						t.Fatal(err)
					}
					req = waitForRequest()
					replay := approval.Decision{ID: old, WorkerID: worker.ID, Choice: approval.Approve}
					if _, err := client.DecideApproval(ctx, replay); !errors.Is(err, approval.ErrStale) || req.ID == old {
						t.Fatalf("previous worker execution can be approved: %v", err)
					}
				}
				// Exercise each public TUI entry point against the live lease.
				review := func(mode string, args ...string) {
					t.Helper()
					probeCtx, stop := context.WithTimeout(ctx, 90*time.Second)
					defer stop()
					params := []string{"-c", terminalScreenProbe + "\n" + approvalProbe, req.ID, req.WorkerID, filepath.Base(marker), mode, binary, "--config", config}
					cmd := exec.CommandContext(probeCtx, "python3", append(params, args...)...)
					cmd.Dir = project
					if data, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("approval TUI %s: %v %.1200s", mode, err, data)
					}
				}
				if syncTask != nil {
					syncTask("awaiting_approval")
					review("board", "task", "--store", taskStore, "board")
				} else if agent == "codex" && action == approval.Approve {
					review("standalone", "approval", "ui", "--worker", worker.ID)
				}
				decision := approval.Decision{ID: req.ID, WorkerID: worker.ID, Choice: action}
				if agent == "codex" {
					var receipt approval.Receipt
					if json.Unmarshal(run("approval", action, req.ID, "--yes", "--json"), &receipt) != nil || receipt.Decision != decision {
						t.Fatal("CLI receipt mismatch")
					}
				} else if syncTask != nil {
					decideViaLocalAPI(t, ctx, binary, settings, req, decision)
				} else {
					review("dashboard", "ui")
				}
				if _, e = client.DecideApproval(ctx, decision); !errors.Is(e, approval.ErrStale) {
					t.Fatalf("second response: %v", e)
				}
				wait, end := context.WithTimeout(ctx, 90*time.Second)
				defer end()
				code, e := client.Wait(wait, worker.ID)
				logs := run("logs", worker.ID)
				if e != nil || code != 0 || !bytes.Contains(logs, []byte("CXD_"+strings.ToUpper(agent)+"_SSE_OK")) {
					t.Fatalf("agent completion: %d %v %.1400s", code, e, logs)
				}
				if bytes.Contains(logs, []byte(secret)) || bytes.Contains(logs, []byte("sk-network-fixture-invalid")) || bytes.Contains(logs, []byte("fixture-anthropic-key")) {
					t.Fatal("credential in worker logs")
				}
				if syncTask != nil {
					syncTask("review")
				}
				data, e := os.ReadFile(marker)
				if action == approval.Deny && !errors.Is(e, os.ErrNotExist) || action == approval.Approve && (e != nil || string(data) != "CXD_"+strings.ToUpper(agent)+"_TOOL_OK") {
					t.Fatalf("wrong tool outcome: %v", e)
				}
			})
		}
	}
}

// Exercise the actual task launcher, including its separate worktree,
// forwarding of host settings and the private --task-file path.
func launchApprovalTask(t *testing.T, ctx context.Context, run func(...string) []byte, project, image, task, store string) (taskboard.Attempt, func(string)) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "base"},
	} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = project
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("preparing test project: %v %s", err, data)
		}
	}
	var record taskboard.Task
	call := func(args ...string) {
		t.Helper()
		data := run(append([]string{"task", "--store", store}, args...)...)
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
	}
	call("create", "--title", "Background fixture", "--agent", "claude", "--agent-policy", "interactive", "--image", image, "--project", project, "--prompt", task, "--no-internet")
	call("run", record.ID)
	attempt, ok := taskboard.Current(record)
	if !ok || attempt.Worker == "" {
		t.Fatal("missing task worker")
	}
	return attempt, func(want string) {
		t.Helper()
		call("sync", record.ID)
		if record.State != want {
			t.Fatalf("task state %q, want %q", record.State, want)
		}
	}
}

// Keep the stdio session open until the mutation receipt arrives. Closing
// stdin early cancels the active request and can make its outcome unknown.
func decideViaLocalAPI(t *testing.T, parent context.Context, binary string, settings cxd.Options, reviewed approval.Request, decision approval.Decision) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "api", "stdio")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	in, out := json.NewEncoder(stdin), json.NewDecoder(stdout)
	var seq uint64
	call := func(method string, params, result any) {
		t.Helper()
		seq++
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		if err = in.Encode(localapi.Request{Version: localapi.ProtocolVersion, ID: seq, Method: method, Params: raw}); err != nil {
			t.Fatal(err)
		}
		var reply struct {
			ID     uint64          `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *localapi.Error `json:"error"`
		}
		if err = out.Decode(&reply); err != nil || reply.ID != seq || reply.Error != nil {
			t.Fatalf("%s: %v %v", method, err, reply.Error)
		}
		if result != nil {
			if err = json.Unmarshal(reply.Result, result); err != nil {
				t.Fatal(err)
			}
		}
	}
	call("open", localapi.OpenParams{Options: settings}, nil)
	var summaries []approval.Summary
	call("list_approvals", localapi.ListApprovalsParams{Worker: reviewed.WorkerID}, &summaries)
	if len(summaries) != 1 || summaries[0].ID != reviewed.ID {
		t.Fatal("local API queue mismatch")
	}
	var request approval.Request
	call("get_approval", localapi.GetApprovalParams{ID: reviewed.ID}, &request)
	if request.ID != reviewed.ID || request.WorkerID != reviewed.WorkerID || !bytes.Equal(request.Details, reviewed.Details) {
		t.Fatal("local API review mismatch")
	}
	var receipt approval.Receipt
	call("decide_approval", decision, &receipt)
	if receipt.Decision != decision || receipt.DecidedAt.IsZero() {
		t.Fatal("local API receipt mismatch")
	}
}
