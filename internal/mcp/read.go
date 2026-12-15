package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"openagentx/internal/api/panel"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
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
	ReasonCode                   string   `json:"reason_code"`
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
	m = maintainer{a.Version, p.Version, a.ID, directoryText(a.DisplayName), directoryText(panel.DirectorySummary(p)), append([]string{}, p.Capabilities...), state.Ready, state.CanStartNow, state.Reason, state.ReasonCode}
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
		return object{"agent_id": m.AgentID, "display_name": m.DisplayName, "summary": m.Summary, "capabilities": m.Capabilities, "ready": m.Ready, "can_start_now": m.CanStartNow, "reason": m.Reason, "reason_code": m.ReasonCode}, nil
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
		tasks, err := s.repo.MCPTaskPage(ctx, g, sqlite.MCPTaskQuery{
			Target: str(a, "target"), Source: str(a, "source"), Status: str(a, "status"),
			Before: cursor[0], BeforeID: cursor[1], Limit: limit + 1,
		})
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
			o, err := taskProjection(t, false)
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
		progress, explicit := a["return_on_progress"].(bool)
		after := number(a, "after_activity_sequence", -1)
		if !explicit {
			progress = after >= 0
		}
		w := taskWait{deadline: time.Now().Add(time.Duration(seconds) * time.Second), enabled: seconds > 0,
			progress: progress, after: max(0, after)}
		defer w.close()
		return s.observe(ctx, g, str(a, "task_id"), &w)
	default:
		return nil, domain.ErrUnsupportedCapability
	}
}

func (s *Server) observe(ctx context.Context, g domain.MCPGrant, id string, w *taskWait) (object, error) {
	if strings.HasPrefix(id, "route-") {
		return s.observeRoute(ctx, g, id, w)
	}
	for {
		tasks, err := s.repo.MCPTaskPage(ctx, g, sqlite.MCPTaskQuery{IDs: []string{id}, Limit: 1})
		if err != nil {
			return nil, err
		}
		if len(tasks) != 1 {
			return nil, domain.ErrTaskNotFound
		}
		t := tasks[0]
		reason := w.reason(t.IsTerminal(), t.Status == domain.TaskStatusWaitingInput || t.Status == domain.TaskStatusWaitingApproval, t.ActivitySequence)
		if reason != "" {
			out, err := s.detail(ctx, g, t)
			if err != nil {
				return nil, err
			}
			w.annotate(out, reason)
			return out, nil
		}
		if err := w.await(ctx, s, []string{t.TargetAgentID}); err != nil {
			return nil, err
		}
	}
}

func (s *Server) detail(ctx context.Context, g domain.MCPGrant, t sqlite.MCPTaskSnapshot) (object, error) {
	out, err := taskProjection(t, true)
	if err != nil {
		return nil, err
	}
	if t.LatestSupplement != "" {
		out["latest_supplement"] = safeoutput.RedactText(t.LatestSupplement)
	}
	review, err := s.repo.GetTaskReview(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if review != nil && review.TaskVersion <= t.Version && review.TaskID == t.ID && review.RunID == t.RunID {
		out["review"] = object{"decision": review.Decision, "note": safeoutput.RedactText(review.Note), "run_id": review.RunID, "created_at": review.CreatedAt}
	}
	children, links, err := s.repo.MCPTaskLinks(ctx, g, t)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		out["child_task_ids"] = children[:min(len(children), 100)]
		out["more_children"] = len(children) > 100
	}
	out["continuations"] = links[:min(len(links), 100)]
	out["more_continuations"] = len(links) > 100
	return out, nil
}
