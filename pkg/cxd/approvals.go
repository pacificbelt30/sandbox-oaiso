package cxd

import (
	"context"
	"errors"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

var _ approval.Service = (*Client)(nil)

func (opts *Options) setProxyDefaults() {
	if opts.ProxyAdminURL == "" {
		opts.ProxyAdminURL = "http://127.0.0.1:18081"
	}
	if opts.ProxyContainerURL == "" {
		opts.ProxyContainerURL = "http://codex-auth-proxy:18080"
	}
}

// OpenApprovals opens only the configured auth proxy's operator API, without
// opening a node or requiring access to the worker filesystem. Set profile to
// require an exact match with the admin listener's active profile.
func OpenApprovals(ctx context.Context, opts Options, profile string) (approval.Service, error) {
	opts.setProxyDefaults()
	p, err := authproxy.OpenAdmin(ctx, opts.ProxyAdminURL, opts.ProxyContainerURL, opts.ProxyAdminSecret, profile)
	if err != nil {
		return nil, err
	}
	if !p.SupportsBackgroundApprovals() {
		return nil, errors.New("background approvals unavailable, use a matching auth proxy")
	}
	return p, nil
}

// ListApprovals returns live summaries for an exact worker name or full ID,
// or all workers on this proxy when worker is empty.
func (c *Client) ListApprovals(ctx context.Context, worker string) ([]approval.Summary, error) {
	svc, err := OpenApprovals(ctx, c.opts, "")
	if err != nil {
		return nil, err
	}
	return svc.ListApprovals(ctx, worker)
}

// GetApproval returns untrusted, potentially sensitive tool inputs for review.
func (c *Client) GetApproval(ctx context.Context, id string) (approval.Request, error) {
	svc, err := OpenApprovals(ctx, c.opts, "")
	if err != nil {
		return approval.Request{}, err
	}
	return svc.GetApproval(ctx, id)
}

// DecideApproval commits a single answer. Never retry automatically after
// approval.ErrOutcomeUnknown. A receipt does not imply successful execution.
func (c *Client) DecideApproval(ctx context.Context, d approval.Decision) (approval.Receipt, error) {
	svc, err := OpenApprovals(ctx, c.opts, "")
	if err != nil {
		return approval.Receipt{}, err
	}
	return svc.DecideApproval(ctx, d)
}
