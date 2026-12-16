package console

import (
	"context"
	"net/http"
	"net/url"

	"openagentx/internal/domain"
)

func (c *Client) ReadAgentSession(ctx context.Context, agentID, backendID string) (*domain.AgentSession, error) {
	var result domain.AgentSession
	_, err := c.do(ctx, http.MethodGet, "/api/console/v1/agents/"+url.PathEscape(agentID)+"/session", url.Values{"backend_id": {backendID}}, nil, &result, true, "", false)
	return &result, err
}

func (c *Client) InitializeAgentSession(ctx context.Context, agentID string, req domain.InitialSessionRequest) (*domain.InitialSessionResponse, error) {
	var result domain.InitialSessionResponse
	_, err := c.do(ctx, http.MethodPost, "/api/control/v1/agents/"+url.PathEscape(agentID)+"/initialize-session", nil, req, &result, true, "", false)
	return &result, err
}

func (c *Client) AdoptAGYSession(ctx context.Context, agentID string, req domain.AGYSessionAdoption) (*domain.AGYSessionResult, error) {
	var result domain.AGYSessionResult
	_, err := c.do(ctx, http.MethodPost, "/api/control/v1/agents/"+url.PathEscape(agentID)+"/adopt-agy-session", nil, req, &result, true, "", false)
	return &result, err
}

func (c *Client) ReconcileCodexReply(ctx context.Context, agentID string, req domain.CodexReceiptRequest) (*domain.CodexReceiptResult, error) {
	var result domain.CodexReceiptResult
	_, err := c.do(ctx, http.MethodPost, "/api/control/v1/agents/"+url.PathEscape(agentID)+"/reconcile-codex-reply", nil, req, &result, true, "", false)
	return &result, err
}
