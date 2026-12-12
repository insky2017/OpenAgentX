package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"openagentx/internal/api/console"
	"openagentx/internal/api/panel"
	"openagentx/internal/domain"
	"openagentx/internal/safeoutput"
)

type maintainer struct {
	agentVersion, profileVersion int64
	AgentID                      string   `json:"agent_id"`
	DisplayName                  string   `json:"display_name"`
	Summary                      string   `json:"summary"`
	Capabilities                 []string `json:"capabilities"`
	Ready                        bool     `json:"ready"`
	CanStartNow                  bool     `json:"can_start_now"`
	Reason                       string   `json:"reason"`
}

// Human-authored descriptions sometimes include checkout paths. They are
// local metadata, even if the operator included them in a public summary.
var localPath = regexp.MustCompile(`(^|[^[:alnum:]])(?:~/|/)[^/[:space:]][^[:space:]，。；、]*`)

func directoryText(s string) string {
	return localPath.ReplaceAllString(safeoutput.RedactText(s), "${1}[本机路径]")
}

func (s *Server) maintainer(ctx context.Context, org, id string) (maintainer, error) {
	var m maintainer
	if id == "router" || id == "oaxops" || id == "auto" {
		return m, domain.ErrAgentNotFound
	}
	a, p, err := s.repo.GetAgent(ctx, id)
	if err != nil {
		return m, err
	}
	if a.OrganizationID != org {
		return m, domain.ErrAgentNotFound
	}
	state, err := s.repo.MCPAgentReadiness(ctx, org, id)
	if err != nil {
		return m, err
	}
	m = maintainer{a.Version, p.Version, a.ID, directoryText(a.DisplayName), directoryText(panel.DirectorySummary(p)), append([]string{}, p.Capabilities...), state.Ready, state.CanStartNow, state.Reason}
	return m, nil
}
func (s *Server) directory(ctx context.Context, org, after string, limit int) ([]maintainer, string, error) {
	if after != "" && domain.ValidateIdentifier("cursor", after) != nil {
		return nil, "", domain.ErrInvalidInput("cursor")
	}
	result := make([]maintainer, 0, limit)
	for {
		page, err := s.repo.ListAgentPage(ctx, after, 100)
		if err != nil {
			return nil, "", err
		}
		for _, a := range page {
			after = a.ID
			if a.OrganizationID != org || a.Status != domain.AgentIdentityActive || a.ID == "router" || a.ID == "oaxops" || a.ID == "auto" {
				continue
			}
			if len(result) == limit {
				return result, result[len(result)-1].AgentID, nil
			}
			m, err := s.maintainer(ctx, org, a.ID)
			if err != nil {
				return nil, "", err
			}
			result = append(result, m)
		}
		if len(page) < 100 {
			return result, "", nil
		}
	}
}
func (s *Server) read(ctx context.Context, g domain.MCPGrant, name string, a object) (object, error) {
	org := g.OrganizationID
	limit := int(number(a, "limit", 20))
	switch name {
	case "oax_route":
		return s.consult(ctx, g, str(a, "content"), str(a, "intent"))
	case "oax_list_maintainers":
		ms, cursor, err := s.directory(ctx, org, str(a, "cursor"), limit)
		return object{"maintainers": ms, "next_cursor": cursor}, err
	case "oax_get_maintainer":
		m, err := s.maintainer(ctx, org, str(a, "agent_id"))
		if err != nil {
			return nil, err
		}
		return object{"agent_id": m.AgentID, "display_name": m.DisplayName, "summary": m.Summary, "capabilities": m.Capabilities, "ready": m.Ready, "can_start_now": m.CanStartNow, "reason": m.Reason}, nil
	case "oax_list_tasks":
		var cursor [2]string
		if c := str(a, "cursor"); c != "" {
			data, err := base64.RawURLEncoding.DecodeString(c)
			if err != nil || json.Unmarshal(data, &cursor) != nil || domain.ValidateOpaqueID("task_id", cursor[1]) != nil {
				return nil, domain.ErrInvalidInput("cursor")
			}
			if _, err := time.Parse(time.RFC3339Nano, cursor[0]); err != nil {
				return nil, domain.ErrInvalidInput("cursor")
			}
		}
		if status := str(a, "status"); status != "" && !domain.TaskStatus(status).Valid() {
			return nil, domain.ErrInvalidInput("status")
		}
		tasks, err := s.repo.MCPTaskPage(ctx, org, str(a, "target"), str(a, "source"), str(a, "status"), cursor[0], cursor[1], limit+1)
		if err != nil {
			return nil, err
		}
		next := ""
		if len(tasks) > limit {
			tasks = tasks[:limit]
			last := tasks[limit-1]
			raw, _ := json.Marshal([2]string{last.CreatedAt, last.ID})
			next = base64.RawURLEncoding.EncodeToString(raw)
		}
		list := make([]object, 0, len(tasks))
		for _, t := range tasks {
			o, err := s.summary(ctx, t)
			if err != nil {
				return nil, err
			}
			list = append(list, o)
		}
		return object{"tasks": list, "next_cursor": next}, nil
	case "oax_get_task", "oax_wait_task":
		seconds := int64(0)
		if name == "oax_wait_task" {
			seconds = number(a, "timeout_seconds", 10)
		}
		return s.observe(ctx, g, str(a, "task_id"), time.Duration(seconds)*time.Second)
	default:
		return nil, domain.ErrUnsupportedCapability
	}
}

func (s *Server) summary(ctx context.Context, t domain.Task) (object, error) {
	source, route, err := s.repo.MCPTaskOrigin(ctx, t.OrganizationID, t.ID)
	if err != nil {
		return nil, err
	}
	title := []rune(safeoutput.RedactText(strings.TrimPrefix(t.Content, domain.InquiryInstructions)))
	if len(title) > 200 {
		title = append(title[:200], '…')
	}
	out := object{"task_id": t.ID, "target": t.TargetAgentID, "version": t.Version, "intent": t.Intent, "status": t.Status, "summary": string(title), "source": source, "created_at": t.CreatedAt, "updated_at": t.UpdatedAt}
	if route != "" {
		out["route_id"] = route
	}
	if t.ParentTaskID != nil {
		out["parent_task_id"] = *t.ParentTaskID
	}
	return out, nil
}
func (s *Server) observe(ctx context.Context, g domain.MCPGrant, id string, wait time.Duration) (object, error) {
	deadline := time.Now().Add(wait)
	if strings.HasPrefix(id, "route-") {
		return s.observeRoute(ctx, g, id, deadline, wait > 0)
	}
	for {
		if err := s.repo.ValidateMCPGrant(ctx, g); err != nil {
			return nil, err
		}
		t, err := s.repo.GetTask(ctx, id)
		if err != nil {
			return nil, err
		}
		if t.OrganizationID != g.OrganizationID {
			return nil, domain.ErrTaskNotFound
		}
		stop := t.IsTerminal() || t.Status == domain.TaskStatusWaitingInput || t.Status == domain.TaskStatusWaitingApproval
		left := time.Until(deadline)
		if stop || left <= 0 {
			out, err := s.detail(ctx, *t)
			if err != nil {
				return nil, err
			}
			if wait > 0 {
				last := domain.Task{Status: out["status"].(domain.TaskStatus)}
				out["timed_out"] = !last.IsTerminal() && last.Status != domain.TaskStatusWaitingInput && last.Status != domain.TaskStatusWaitingApproval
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
func (s *Server) detail(ctx context.Context, t domain.Task) (object, error) {
	snap, err := s.repo.ConsoleTaskSnapshot(ctx, t.TargetAgentID, t.ID)
	if err != nil {
		return nil, err
	}
	if snap.Task.OrganizationID != t.OrganizationID {
		return nil, domain.ErrTaskNotFound
	}
	out, err := s.summary(ctx, snap.Task)
	if err != nil {
		return nil, err
	}
	p, err := console.ProjectConsoleTask(snap.Task)
	if err != nil {
		return nil, err
	}
	out["content"] = p.Content
	out["completion_basis"] = p.CompletionBasis
	out["outcome_state"] = p.OutcomeState
	out["result"] = p.Result
	out["result_truncated"] = p.ResultTruncated
	if p.Error != nil {
		out["error"] = p.Error
	}
	if run := snap.LatestRun; run != nil {
		out["run_id"] = run.ID
		out["run_version"] = run.Version
		out["run_status"] = run.Status
	}
	if m := snap.LatestMessage; m != nil && m.Kind == domain.MessageKindSupplement {
		out["latest_supplement"] = safeoutput.RedactText(m.Content)
	}
	review, err := s.repo.GetTaskReview(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if review != nil && review.TaskVersion <= snap.Task.Version {
		out["review"] = object{"decision": review.Decision, "note": safeoutput.RedactText(review.Note), "run_id": review.RunID, "created_at": review.CreatedAt}
	}
	children, err := s.repo.MCPChildTasks(ctx, t.OrganizationID, t.ID)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		out["child_task_ids"] = children[:min(len(children), 100)]
		out["more_children"] = len(children) > 100
	}
	return out, nil
}
