package sqlite

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

// Export only to the external package tests. Reuse the isolated two-client
// fixture; never open an operator's database or reach a real model.
type MCPHTTPFixture struct {
	sessionFixture
	Repo   *Repository
	Bearer string
	grant  domain.MCPGrant
	run    *domain.RunAttempt
}

func NewMCPHTTPFixture(t *testing.T) *MCPHTTPFixture {
	t.Helper()
	x, g, _ := mcpCommandFixture(t)
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	token := base64.RawURLEncoding.EncodeToString(b[:])
	digest := sha256.Sum256([]byte(token))
	g.AccessID = base64.RawURLEncoding.EncodeToString(digest[:])
	if _, err := x.r.db.Exec("UPDATE mcp_oauth_grants SET access_digest=? WHERE grant_id=?", g.AccessID, g.ID); err != nil {
		t.Fatal(err)
	}
	return &MCPHTTPFixture{sessionFixture: x, Repo: x.r, Bearer: token, grant: g}
}

func (f *MCPHTTPFixture) Revoke(t *testing.T) {
	t.Helper()
	if err := f.r.RevokeMCPOAuthToken(context.Background(), "https://example.com/mcp", f.grant.ClientID, f.grant.AccessID); err != nil {
		t.Fatal(err)
	}
}

// Isolate the observer from adapter startup. An already-running attempt
// supplies a durable start marker at the repository integration boundary.
func (f *MCPHTTPFixture) Start(t *testing.T, id string) {
	t.Helper()
	f.run = &domain.RunAttempt{ID: "run-" + id, TaskID: id, AgentID: f.f.agentID, Version: 1, Status: domain.RunAttemptRunning,
		WorkerInstanceID: f.worker.ID, FencingToken: f.worker.FencingToken, LeaseUntil: f.guard.CheckedAt.Add(time.Hour),
		ExecutionSpecVersion: 1, RequestedExecutionJSON: "{}", ResolvedExecutionJSON: "{}", AdapterID: f.descriptor.AdapterID,
		BackendID: "local", Model: f.descriptor.Models[0], ReasoningMode: domain.ReasoningBackendDefault}
	_, err := f.r.BeginRunAttempt(context.Background(), 1, f.run,
		journalEvent("running-"+id, "task.running", f.f.agentPrincipal, f.f.organizationID),
		journalEvent("confirmed-"+id, "run_attempt.running", f.f.agentPrincipal, f.f.organizationID))
	if err != nil {
		t.Fatal(err)
	}
}

func (f *MCPHTTPFixture) Emit(t *testing.T, id, typ string, payload json.RawMessage) {
	t.Helper()
	ev := journalEvent(id, "runtime."+typ, f.f.agentPrincipal, f.f.organizationID)
	ev.Payload, _ = json.Marshal(map[string]any{"runtime_event_type": typ, "payload": payload, "occurred_at": f.guard.CheckedAt})
	if err := f.r.AppendRunEvents(context.Background(), f.guard, f.run.ID, 1, []*domain.JournalEvent{ev}); err != nil {
		t.Fatal(err)
	}
}
func (f *MCPHTTPFixture) Finish(t *testing.T, result openruntime.TurnResult) {
	t.Helper()
	if err := f.finish(f.run, result); err != nil {
		t.Fatal(err)
	}
}

// One authorized route, with the decision supplied in-process. No routing
// model or external recipient is contacted.
func (f *MCPHTTPFixture) Route(t *testing.T) (string, string) {
	t.Helper()
	ctx := context.Background()
	w := mcpDispatch()
	w.Target = "auto"
	id, err := f.r.AcceptMCPRoute(ctx, f.grant, w)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := f.r.MCPRoute(ctx, f.grant.OrganizationID, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.r.DecideMCPRoute(ctx, plan, "delivering", "", []domain.MCPRouteItem{
		{Target: f.f.agentID, AgentVersion: 1, ProfileVersion: 1, Assignment: w.Content},
	}); err != nil {
		t.Fatal(err)
	}
	plan, err = f.r.MCPRoute(ctx, f.grant.OrganizationID, id)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := f.commands.MCPWrite(ctx, plan.Grant, plan.Delivery(plan.Items[0]))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.r.FinishMCPDelivery(ctx, id); err != nil {
		t.Fatal(err)
	}
	return id, receipt["task_id"].(string)
}
