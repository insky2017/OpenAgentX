package panel

import (
	"context"
	openapi "openagentx/internal/api"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func (h *Handler) agentDirectory(ctx context.Context, id string) (*openapi.AgentDirectorySnapshot, error) {
	state, ok := h.state.(agentProfileState)
	if !ok {
		return nil, nil
	}
	a, p, err := state.GetAgent(ctx, id)
	if err != nil {
		return nil, err
	}
	caps := append([]string{}, p.Capabilities...)
	summary := DirectorySummary(p)
	return &openapi.AgentDirectorySnapshot{AgentID: a.ID, DisplayName: a.DisplayName, Status: a.Status, Version: a.Version, Summary: summary, WorkspaceRoot: p.WorkspaceRoot, Capabilities: caps}, nil
}

// DirectorySummary is shared by the Web and external command projections.
func DirectorySummary(p *domain.AgentProfileRecord) string {
	if p.Summary != "" {
		return p.Summary
	}
	return roleSummary(p.InstructionsPath)
}

// Legacy ROLE fallback is bounded, best effort and deliberately conservative.
// Open every directory without following links, then read only an owned Markdown
// regular file. Never follow arbitrary instructions into credential files.
func roleSummary(path string) string {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ToLower(filepath.Ext(path)) != ".md" {
		return ""
	}
	base := strings.ToLower(filepath.Base(path))
	if base != "role.md" && !strings.HasSuffix(base, ".role.md") {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for _, p := range parts {
		lower := strings.ToLower(p)

		for _, bad := range []string{"secret", "credential", "auth.json", "token", "password", "cookie", "private", "id_rsa", "id_ed25519"} {
			if strings.Contains(lower, bad) {
				return ""
			}
		}
	}
	data, err := controlplane.ReadAgentRole(path)
	if err != nil || !utf8.Valid(data) {
		return ""
	}
	text := string(data)
	low := strings.ToLower(text)
	for _, bad := range []string{"-----begin", "api_key", "api-key", "password", "authorization", "bearer ", "secret", "cookie", "token=", "token:", "export ", "http_proxy=", "https_proxy=", "sk-"} {
		if strings.Contains(low, bad) {
			return ""
		}
	}
	var paragraph []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			if len(paragraph) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			if len(paragraph) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "---") || strings.Contains(line, "=") {
			return ""
		}
		paragraph = append(paragraph, line)
	}
	summary := strings.Join(paragraph, " ")
	runes := []rune(summary)
	if len(runes) > 240 {
		summary = string(runes[:240])
	}
	if !domain.ValidAgentSummary(summary) {
		return ""
	}
	return summary
}

type agentPageState interface {
	ListAgentPage(context.Context, string, int) ([]domain.AgentIdentity, error)
}

func (h *Handler) allDirectoryAgents(ctx context.Context) ([]domain.AgentIdentity, error) {
	page, ok := h.state.(agentPageState)
	if !ok {
		return h.state.ListAgents(ctx, 1000)
	}
	all := []domain.AgentIdentity{}
	cursor := ""
	for {
		chunk, err := page.ListAgentPage(ctx, cursor, 1000)
		if err != nil {
			return nil, err
		}
		all = append(all, chunk...)
		if len(chunk) < 1000 {
			return all, nil
		}
		cursor = chunk[len(chunk)-1].ID
	}
}
