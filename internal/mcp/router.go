package mcp

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"openagentx/internal/domain"
	"openagentx/internal/routing"
	"openagentx/internal/safeoutput"
)

type routeProcessor struct {
	model *routing.Model
	wake  chan struct{}
}

// StartRouter must run before accepting HTTP requests. The lifecycle belongs
// to serve, never to the application that happened to submit an intent.
func (s *Server) StartRouter(parent context.Context, model *routing.Model) func() {
	ctx, cancel := context.WithCancel(parent)
	s.router = &routeProcessor{model: model, wake: make(chan struct{}, 1)}
	s.tools["oax_route"] = tool{
		description: "Ask the independent router for advice. Creates no business task.",
		fields:      map[string]field{"content": {kind: "string", description: "Selected requirement."}, "intent": {kind: "string", choices: []string{"query", "mutation"}}},
		required:    []string{"content"},
	}
	dispatch := s.tools["oax_dispatch"]
	dispatch.description += " Use target=auto to obtain a durable route ID. Get or wait on that ID, then use individual child IDs. For multiple independent items use one complete line each. Prefix each mutation with its maintainer ID and a colon."
	s.tools["oax_dispatch"] = dispatch
	done := make(chan struct{})
	go func() { defer close(done); s.processRoutes(ctx) }()
	return func() { cancel(); <-done }
}

type advice struct {
	routing.Decision
	directory map[string]maintainer
}

func (s *Server) recommend(ctx context.Context, org, content, intent string) (advice, error) {
	snapshot := map[string]maintainer{}
	var directory []routing.Maintainer
	after := ""
	for {
		ms, next, err := s.directory(ctx, org, after, 100)
		if err != nil {
			return advice{}, err
		}
		for _, m := range ms {
			snapshot[m.AgentID] = m
			directory = append(directory, routing.Maintainer{AgentID: m.AgentID, DisplayName: m.DisplayName, Summary: m.Summary, Capabilities: m.Capabilities, Ready: m.Ready, CanStartNow: m.CanStartNow})
		}
		if next == "" {
			break
		}
		after = next
	}
	decision, err := s.router.model.Route(ctx, content, intent, directory)
	if err != nil {
		return advice{}, domain.ErrUnsupportedCapability
	}
	return advice{decision, snapshot}, nil
}

func (s *Server) consult(ctx context.Context, g domain.MCPGrant, content, intent string) (object, error) {
	if intent == "" {
		intent = "query"
	}
	d, err := s.recommend(ctx, g.OrganizationID, content, intent)
	if err != nil {
		return nil, err
	}
	for j, c := range d.Candidates {
		d.Candidates[j].Reason = safeoutput.RedactText(c.Reason)
		d.Candidates[j].Assignment = safeoutput.RedactText(c.Assignment)
	}
	return object{"candidates": d.Candidates, "clarification": safeoutput.RedactText(d.Clarification)}, nil
}

func (s *Server) enqueueRoute(ctx context.Context, g domain.MCPGrant, w domain.MCPWrite) (object, error) {
	if s.router == nil {
		return nil, domain.ErrUnsupportedCapability
	}
	id, err := s.repo.AcceptMCPRoute(ctx, g, w)
	if err != nil {
		return nil, err
	}
	select {
	case s.router.wake <- struct{}{}:
	default:
	}
	return object{"task_id": id, "route_id": id, "status": "routing", "target": "auto"}, nil
}

// Scan on startup and on a coalesced wakeup, never poll a model or wait for
// a domain Worker here. A storage failure leaves its durable checkpoint.
func (s *Server) processRoutes(ctx context.Context) {
	for ctx.Err() == nil {
		p, err := s.repo.NextMCPRoute(ctx)
		if err == nil && p == nil {
			select {
			case <-ctx.Done():
				return
			case <-s.router.wake:
				continue
			}
		}
		if err == nil {
			err = s.stepRoute(ctx, p)
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("MCP routing storage unavailable; retaining checkpoint")
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}
}

func (s *Server) stepRoute(ctx context.Context, p *domain.MCPRoute) error {
	switch p.State {
	case "routing":
		if err := s.repo.ValidateMCPAuthorization(ctx, p.Grant); err != nil {
			if !errors.Is(err, domain.ErrUnauthorized) {
				return err
			}
			return s.repo.DecideMCPRoute(ctx, p, "failed", "授权已失效。", nil)
		}
		d, err := s.recommend(ctx, p.Grant.OrganizationID, p.Content, p.Intent)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return s.repo.DecideMCPRoute(ctx, p, "failed", "路由模型或当前目录不可用，未派单。", nil)
		}
		if len(d.Candidates) == 0 {
			return s.repo.DecideMCPRoute(ctx, p, "clarification_required", safeoutput.RedactText(d.Clarification), nil)
		}
		items := assign(p, d.Candidates)
		if len(items) == 0 {
			return s.repo.DecideMCPRoute(ctx, p, "clarification_required", "请逐行列出独立事项。多域变更还需在行首标明负责人，重复或依赖不清的事项请先确认。", nil)
		}
		for j, i := range items {
			m := d.directory[i.Target]
			items[j].AgentVersion = m.agentVersion
			items[j].ProfileVersion = m.profileVersion
		}
		return s.repo.DecideMCPRoute(ctx, p, "delivering", "", items)
	case "delivering":
		for _, i := range p.Items {
			if i.TaskID != "" || i.Failure != "" {
				continue
			}
			if _, err := s.commands.MCPWrite(ctx, p.Grant, p.Delivery(i)); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				code := toolError(err)["code"].(string)
				if err = s.repo.RejectMCPItem(ctx, p.ID, i.Key, code); err != nil {
					return err
				}
			}
		}
		return s.repo.FinishMCPDelivery(ctx, p.ID)
	}
	return nil
}

// A single recipient always gets the exact original request. A multi-domain
// plan must be a bijection over independent, verbatim source lines. Never
// turn model prose, a dropped constraint, or duplicated work into commands.
func assign(p *domain.MCPRoute, cs []routing.Candidate) []domain.MCPRouteItem {
	if len(cs) == 1 {
		// Do not collapse a decomposition or a rewritten instruction into
		// a single recipient merely because another candidate was omitted.
		if strings.TrimSpace(cs[0].Assignment) != strings.TrimSpace(p.Content) {
			return nil
		}
		return []domain.MCPRouteItem{{Target: cs[0].Target, Reason: safeoutput.RedactText(cs[0].Reason), Assignment: p.Content}}
	}
	lines := map[string]int{}
	for _, line := range strings.Split(p.Content, "\n") {
		if l := strings.TrimSpace(line); l != "" {
			lines[l]++
		}
	}
	if len(lines) != len(cs) {
		return nil
	}
	var out []domain.MCPRouteItem
	seen := map[string]bool{}
	for _, c := range cs {
		a := strings.TrimSpace(c.Assignment)
		if lines[a] != 1 {
			return nil
		}
		delete(lines, a)
		if p.Intent == "mutation" {
			split := strings.IndexAny(a, ":：")
			if split < 0 || strings.TrimSpace(a[:split]) != c.Target {
				return nil
			}
			separator := ":"
			if strings.HasPrefix(a[split:], "：") {
				separator = "："
			}
			a = strings.TrimSpace(a[split+len(separator):])
		}
		normalized := strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.Is(unicode.Cf, r) {
				return -1
			}
			return unicode.ToLower(r)
		}, a)
		if normalized == "" || seen[normalized] {
			return nil
		}
		seen[normalized] = true
		out = append(out, domain.MCPRouteItem{Target: c.Target, Reason: safeoutput.RedactText(c.Reason), Assignment: a})
	}
	return out
}
