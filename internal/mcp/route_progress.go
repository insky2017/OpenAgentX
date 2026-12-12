package mcp

import (
	"context"
	"time"

	"openagentx/internal/domain"
	"openagentx/internal/safeoutput"
)

func (s *Server) observeRoute(ctx context.Context, g domain.MCPGrant, id string, deadline time.Time, wait bool) (object, error) {
	for {
		if err := s.repo.ValidateMCPGrant(ctx, g); err != nil {
			return nil, err
		}
		p, err := s.repo.MCPRoute(ctx, g.OrganizationID, id)
		if err != nil {
			return nil, err
		}
		out, stop, err := s.routeProgress(ctx, p)
		if err != nil {
			return nil, err
		}
		left := time.Until(deadline)
		if stop || left <= 0 {
			if wait {
				out["timed_out"] = !stop
			}
			return out, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(left, 400*time.Millisecond)):
		}
	}
}

// A completed delivery is never evidence of completed execution. Project
// from actual Task records, including uncertain outcomes and partial delivery.
// Each child retains its own version and completion basis for later handoff.
func (s *Server) routeProgress(ctx context.Context, p *domain.MCPRoute) (object, bool, error) {
	children := make([]object, 0, len(p.Items))
	statuses := map[domain.TaskStatus]int{}
	terminal, rejected := 0, 0
	for _, i := range p.Items {
		row := object{"target": i.Target, "reason": i.Reason, "assignment": safeoutput.RedactText(i.Assignment), "status": "delivering"}
		if i.TaskID != "" {
			t, err := s.repo.GetTask(ctx, i.TaskID)
			if err != nil {
				return nil, false, err
			}
			if t.OrganizationID != p.Grant.OrganizationID || t.TargetAgentID != i.Target {
				return nil, false, domain.ErrInvalidState
			}
			row["task_id"], row["version"], row["status"], row["completion_basis"] = t.ID, t.Version, t.Status, t.CompletionBasis
			statuses[t.Status]++
			if t.IsTerminal() {
				terminal++
			}
		} else if i.Failure != "" {
			row["status"], row["failure"] = "rejected", i.Failure
			rejected++
		}
		children = append(children, row)
	}
	status := p.State
	stop := status == "failed" || status == "clarification_required"
	if p.State == "dispatched" {
		count := len(children)
		stop = terminal+rejected == count || statuses[domain.TaskStatusWaitingApproval]+statuses[domain.TaskStatusWaitingInput] > 0
		switch {
		case count == 0:
			return nil, false, domain.ErrInvalidState
		case rejected == count:
			status = "failed"
		case rejected > 0:
			status = "partial"
		case len(statuses) == 1:
			for st := range statuses {
				status = string(st)
			}
		case statuses[domain.TaskStatusWaitingApproval] > 0:
			status = "waiting_approval"
		case statuses[domain.TaskStatusWaitingInput] > 0:
			status = "waiting_input"
		case terminal < count:
			status = "in_progress"
		case statuses[domain.TaskStatusUncertain] > 0:
			status = "uncertain"
		default:
			status = "partial"
		}
	}
	out := object{"task_id": p.ID, "route_id": p.ID, "status": status, "target": "auto", "intent": p.Intent, "source": p.Grant.ClientID, "children": children}
	if p.State == "clarification_required" {
		out["clarification"] = p.Explanation
	}
	if p.State == "failed" {
		out["error"] = p.Explanation
	}
	return out, stop, nil
}
