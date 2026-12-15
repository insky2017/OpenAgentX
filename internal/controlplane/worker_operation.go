package controlplane

import (
	"context"

	"openagentx/internal/api"
	"openagentx/internal/domain"
)

// ResolveOperation is scoped to an authenticated, live Worker instance, like
// the originating write. Only a matching committed receipt can reveal a
// resource. Re-materialize transient inputs instead of persisting responses.
func (s *WorkerService) ResolveOperation(ctx context.Context, principalID, token string, req api.ResolveOperationRequest) (*api.ResolveOperationResponse, error) {
	if err := req.NetworkBindingPullRequest.Validate(); err != nil {
		return nil, err
	}
	if err := req.Operation.Validate(); err != nil {
		return nil, err
	}
	if req.IncludeAgentSession && req.Operation.Kind != domain.OpFinish {
		return nil, domain.ErrInvalidInput("only finish may include a session")
	}
	guard, err := s.guard(ctx, principalID, token, req.WorkerInstanceID, "", req.Generation, req.FencingToken)
	if err != nil {
		return nil, err
	}
	resp, err := s.state.ResolveWorkerOperation(ctx, guard, req.Operation, req.Seal)
	if err != nil {
		return nil, err
	}
	if resp.Receipt.State != domain.OpCommitted {
		return resp, nil
	}
	switch req.Operation.Kind {
	case domain.OpNetworkClaim:
		if s.networkWorkflow == nil {
			return nil, domain.ErrUnsupportedCapability
		}
		work, err := s.networkWorkflow.state.GetNetworkWorkForAck(ctx, guard, resp.Receipt.ResourceID)
		if err != nil {
			return nil, err
		}
		if work.State != "claimed" {
			return nil, domain.ErrStaleVersion
		}
		resp.Network = s.networkWorkflow.envelope(ctx, work)
	case domain.OpFinish:
		if req.IncludeAgentSession {
			resp.Session, err = s.PublishedSessionForFinishedRun(ctx, resp.Receipt.ResourceID)
			if err != nil {
				return nil, err
			}
		}
	}
	return resp, nil
}
