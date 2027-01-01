package cxd

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

// Existing request IDs must keep the exact pre-addition fingerprint input when
// all new policies are unspecified. This literal comes from commit 0c66e85.
func TestZeroAdditionsPreserveLaunchWireFormat(t *testing.T) {
	data, err := json.Marshal(LaunchRequest{RequestID: "request-1", ProjectDir: "/workspace", Image: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	const legacy = `{"RequestID":"request-1","ProjectDir":"/workspace","Image":"worker","Profile":"","Runtime":"","Agent":"","AgentArgs":null,"Model":"","ApprovalMode":"","Branch":"","UseWorktree":false,"NewBranch":false,"ReadOnly":false,"ReadOnlyRootFS":false,"NoGitMetadata":false,"NoInternet":false,"EgressAllowDomains":null,"WatchPolling":false,"User":"","Mounts":null,"TokenTTL":0,"Identity":{"case_id":"","run_id":"","connection_version":"","provider":""}}`
	if string(data) != legacy {
		t.Fatalf("zero-valued additions changed launch identity:\n%s", data)
	}
}

func TestTerminalLaunchIdentityAndFeatureGate(t *testing.T) {
	c := &Client{} // No node capability. Never reach a launch claim.
	opts := new(TerminalOptions)
	identity := func(options *TerminalOptions) []byte {
		t.Helper()
		req := LaunchRequest{RequestID: "term", Terminal: options}
		err := c.normalizeTerminal(&req)
		if options == nil && err != nil || options != nil && !errors.Is(err, ErrVersionMismatch) {
			t.Fatal(err)
		}
		data, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	implicit := identity(opts)
	if !bytes.Equal(implicit, identity(&TerminalOptions{Cols: 80, Rows: 24})) ||
		bytes.Equal(implicit, identity(nil)) || bytes.Equal(implicit, identity(&TerminalOptions{Cols: 81, Rows: 24})) ||
		*opts != (TerminalOptions{}) {
		t.Fatal("terminal fingerprint is ambiguous or modified the caller's options")
	}
	for _, launch := range []func() error{
		func() error { _, err := c.Launch(t.Context(), LaunchRequest{Terminal: opts}); return err },
		func() error { _, err := c.Create(t.Context(), LaunchRequest{Terminal: opts}); return err },
		func() error { _, err := c.ListSessions(t.Context(), "w"); return err },
	} {
		if err := launch(); !errors.Is(err, ErrVersionMismatch) {
			t.Fatal("unsupported client silently fell back", err)
		}
	}
	for _, req := range []LaunchRequest{
		{Terminal: &TerminalOptions{Rows: 24}},
		{Terminal: &TerminalOptions{Cols: 321, Rows: 24}},
		{Terminal: opts, Runtime: "runc"},
	} {
		if _, err := c.Launch(t.Context(), req); !errors.Is(err, ErrInvalidArgument) {
			t.Fatal("invalid terminal request was accepted", err)
		}
	}
}
