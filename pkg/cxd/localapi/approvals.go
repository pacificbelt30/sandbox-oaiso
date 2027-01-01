package localapi

import (
	"context"
	"errors"

	"github.com/pacificbelt30/codex-dock/pkg/cxd"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

type ListApprovalsParams struct {
	Worker string `json:"worker,omitempty"`
}

type GetApprovalParams struct {
	ID string `json:"id"`
}

func dispatchApproval(ctx context.Context, backend Backend, r Request) (any, error) {
	svc, ok := backend.(approval.Service)
	if !ok {
		return nil, errInvalid
	}
	var value any
	var err error
	switch r.Method {
	case "list_approvals":
		var p ListApprovalsParams
		if decode(r.Params, &p) != nil || len(p.Worker) > 255 {
			return nil, errInvalid
		}
		value, err = svc.ListApprovals(ctx, p.Worker)
	case "get_approval":
		var p GetApprovalParams
		if decode(r.Params, &p) != nil || !approval.ValidID(p.ID) {
			return nil, errInvalid
		}
		value, err = svc.GetApproval(ctx, p.ID)
	case "decide_approval":
		var p approval.Decision
		if decode(r.Params, &p) != nil || !p.Valid() {
			return nil, errInvalid
		}
		value, err = svc.DecideApproval(ctx, p)
	}
	switch {
	case errors.Is(err, approval.ErrStale):
		return nil, cxd.ErrConflict
	case errors.Is(err, approval.ErrOutcomeUnknown):
		return nil, cxd.ErrOutcomeUnknown
	case err != nil:
		return nil, err
	}
	return value, nil
}
