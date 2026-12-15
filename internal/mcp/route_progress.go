package mcp

import (
	"context"

	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
	"openagentx/internal/safeoutput"
)

func (s *Server) observeRoute(ctx context.Context, g domain.MCPGrant, id string, w *taskWait) (object, error) {
	for {
		if err := s.repo.ValidateMCPGrant(ctx, g); err != nil {
			return nil, err
		}
		p, err := s.repo.MCPRoute(ctx, g.OrganizationID, id)
		if err != nil {
			return nil, err
		}
		var ids, targets []string
		for _, item := range p.Items {
			if item.TaskID != "" {
				ids = append(ids, item.TaskID)
				targets = append(targets, item.Target)
			}
		}
		tasks := make(map[string]sqlite.MCPTaskSnapshot, len(ids))
		var latest int64
		if len(ids) > 0 {
			page, err := s.repo.MCPTaskPage(ctx, g, sqlite.MCPTaskQuery{IDs: ids, Limit: 4})
			if err != nil {
				return nil, err
			}
			for _, t := range page {
				tasks[t.ID] = t
				latest = max(latest, t.ActivitySequence)
			}
		}
		out, terminal, action, err := routeProgress(p, tasks)
		if err != nil {
			return nil, err
		}
		if reason := w.reason(terminal, action, latest); reason != "" {
			out["activity_sequence"] = latest
			w.annotate(out, reason)
			return out, nil
		}
		if err := w.await(ctx, s, targets); err != nil {
			return nil, err
		}
	}
}

// A completed delivery is never evidence of completed execution. Project
// from actual Task records, including uncertain outcomes and partial delivery.
// Each child retains its own version and completion basis for later handoff.
func routeProgress(p *domain.MCPRoute, tasks map[string]sqlite.MCPTaskSnapshot) (object, bool, bool, error) {
	children := make([]object, 0, len(p.Items))
	statuses := map[domain.TaskStatus]int{}
	terminal, rejected := 0, 0
	for _, i := range p.Items {
		row := object{"target": i.Target, "reason": i.Reason, "assignment": safeoutput.RedactText(i.Assignment), "status": "delivering"}
		if i.TaskID != "" {
			t, ok := tasks[i.TaskID]
			if !ok || t.OrganizationID != p.Grant.OrganizationID || t.TargetAgentID != i.Target || t.RouteID != p.ID {
				return nil, false, false, domain.ErrInvalidState
			}
			observed, err := taskProjection(t, false)
			if err != nil {
				return nil, false, false, err
			}
			for k, v := range observed {
				row[k] = v
			}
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
	stop, action := status == "failed", status == "clarification_required"
	if p.State == "dispatched" {
		count := len(children)
		stop = terminal+rejected == count
		action = statuses[domain.TaskStatusWaitingApproval]+statuses[domain.TaskStatusWaitingInput] > 0
		switch {
		case count == 0:
			return nil, false, false, domain.ErrInvalidState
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
	return out, stop, action, nil
}
