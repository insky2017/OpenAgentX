package sqlite

import (
	"context"
	"errors"
	"testing"

	"openagentx/internal/domain"
)

func TestMCPRouteRecoveryFromPartialCommit(t *testing.T) {
	x, g, other := mcpCommandFixture(t)
	ctx := context.Background()
	req := mcpDispatch()
	req.Target = "auto"
	req.Content = "read quotes\ninspect payments"
	before := nativeTaskCounts(t, x.r)
	id, err := x.r.AcceptMCPRoute(ctx, g, req)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := x.r.AcceptMCPRoute(ctx, g, req)
	if err != nil || id != replay {
		t.Fatalf("lost initial receipt: %s, %v", replay, err)
	}
	changed := req
	changed.Intent = "mutation"
	if _, err = x.r.AcceptMCPRoute(ctx, g, changed); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatal("reused key for changed intent", err)
	}
	if _, err = x.commands.MCPWrite(ctx, g, mcpDispatch()); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatal("reused auto key for direct", err)
	}
	p, err := x.r.NextMCPRoute(ctx)
	if err != nil || p == nil || p.ID != id || p.Grant.AccessID != "" {
		t.Fatal("pending route unavailable", err)
	}
	if _, err = x.r.MCPRoute(ctx, "unrelated", id); !errors.Is(err, domain.ErrTaskNotFound) {
		t.Fatal("foreign route visible", err)
	}
	items := []domain.MCPRouteItem{{AgentVersion: 1, ProfileVersion: 1, Target: "quote", Assignment: "read quotes"}, {AgentVersion: 1, ProfileVersion: 1, Target: "pay", Assignment: "inspect payments"}}
	for _, bad := range []string{"auto", "router", "orchestrator", "oaxops"} {
		invalid := []domain.MCPRouteItem{items[0], {AgentVersion: 1, ProfileVersion: 1, Target: bad, Assignment: "inspect payments"}}
		if err = x.r.DecideMCPRoute(ctx, p, "delivering", "", invalid); !errors.Is(err, domain.ErrInvalidState) {
			t.Fatalf("accepted forbidden target %q: %v", bad, err)
		}
	}
	if err = x.r.DecideMCPRoute(ctx, p, "delivering", "", items); err != nil {
		t.Fatal(err)
	}
	if err = x.r.DecideMCPRoute(ctx, p, "failed", "late failure", nil); err != nil {
		t.Fatal(err)
	}
	p, err = x.r.NextMCPRoute(ctx)
	if err != nil || p == nil || len(p.Items) != 2 || p.State != "delivering" {
		t.Fatalf("no decision %v", err)
	}
	first := p.Delivery(p.Items[0])
	altered := first
	altered.Content = "not the approved text"
	if _, err = x.commands.MCPWrite(ctx, p.Grant, altered); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatal("accepted altered plan", err)
	}
	if _, err = x.commands.MCPWrite(ctx, other, first); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatal("foreign grant matched route", err)
	}
	nativeTaskUnchanged(t, x.r, before)
	receipt, err := x.commands.MCPWrite(ctx, p.Grant, first)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after commit but before delivery of the second item.
	var index int
	var name, path string
	if err = x.r.db.QueryRow("PRAGMA database_list").Scan(&index, &name, &path); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path, Options{Now: x.r.now})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.InitMCPCommands(ctx); err != nil {
		t.Fatal(err)
	}
	if err = db.RejectMCPItem(ctx, id, first.IdempotencyKey, "INTERNAL_ERROR"); err != nil {
		t.Fatal(err)
	}
	recovered, err := db.NextMCPRoute(ctx)
	if err != nil || recovered == nil || len(recovered.Items) != 2 || recovered.Items[0].TaskID != receipt["task_id"] || recovered.Items[0].Failure != "" || recovered.Items[1] != p.Items[1] {
		t.Fatalf("inconsistent recovery: %v", err)
	}
	service := nativeTaskCommand(t, db)
	retry, err := service.MCPWrite(ctx, recovered.Grant, first)
	if err != nil || retry["task_id"] != receipt["task_id"] {
		t.Fatal("replayed accepted work", err)
	}
	if err = db.FinishMCPDelivery(ctx, id); err != nil {
		t.Fatal(err)
	}
	if p, err = db.NextMCPRoute(ctx); err != nil || p == nil {
		t.Fatal("lost undelivered item", err)
	}
	second := p.Delivery(p.Items[1])
	if _, err = service.MCPWrite(ctx, p.Grant, second); !errors.Is(err, domain.ErrAgentNotReady) {
		t.Fatal("offline target accepted", err)
	}
	if err = db.RejectMCPItem(ctx, id, second.IdempotencyKey, "NOT_READY"); err != nil {
		t.Fatal(err)
	}
	if err = db.FinishMCPDelivery(ctx, id); err != nil {
		t.Fatal(err)
	}
	if next, err := db.NextMCPRoute(ctx); err != nil || next != nil {
		t.Fatal("attempted to repeat failed work", err)
	}
	saved, err := db.MCPRoute(ctx, g.OrganizationID, id)
	if err != nil || saved.Items[1].Failure != "NOT_READY" || saved.Items[1].TaskID != "" || saved.Items[0].TaskID != receipt["task_id"] {
		t.Fatal("partial delivery missing", err)
	}
	if externalCount(t, db, "mcp_commands") != 1 || externalCount(t, db, "tasks") != before["tasks"]+1 || externalCount(t, db, "mailbox_items") != before["mailbox_items"]+1 {
		t.Fatal("unexpected child count")
	}
	t.Logf("route=%s child=%s second=NOT_READY commands=1", id, saved.Items[0].TaskID)
}

func TestMCPRouteCannotBypassRevocationOrReuseDirectKey(t *testing.T) {
	x, g, _ := mcpCommandFixture(t)
	ctx := context.Background()
	w := mcpDispatch()
	if _, err := x.commands.MCPWrite(ctx, g, w); err != nil {
		t.Fatal(err)
	}
	w.Target = "auto"
	if _, err := x.r.AcceptMCPRoute(ctx, g, w); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatal("direct key reserved", err)
	}
	w.IdempotencyKey = "auto-2"
	id, err := x.r.AcceptMCPRoute(ctx, g, w)
	if err != nil {
		t.Fatal(err)
	}
	p, err := x.r.MCPRoute(ctx, g.OrganizationID, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = x.r.DecideMCPRoute(ctx, p, "delivering", "", []domain.MCPRouteItem{{AgentVersion: 1, ProfileVersion: 1, Target: "quote", Assignment: w.Content}}); err != nil {
		t.Fatal(err)
	}
	if _, err = x.r.db.Exec("UPDATE mcp_oauth_grants SET revoked_at=unixepoch() WHERE grant_id=?", g.ID); err != nil {
		t.Fatal(err)
	}
	p, err = x.r.NextMCPRoute(ctx)
	if err != nil || p == nil {
		t.Fatal("missing checkpoint", err)
	}
	before := nativeTaskCounts(t, x.r)
	if _, err = x.commands.MCPWrite(ctx, p.Grant, p.Delivery(p.Items[0])); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatal("delivery after revocation", err)
	}
	nativeTaskUnchanged(t, x.r, before)
}

func TestMCPRouteStaleDirectoryRejectedAtDelivery(t *testing.T) {
	x, g, _ := mcpCommandFixture(t)
	ctx := context.Background()
	w := mcpDispatch()
	w.Target = "auto"
	id, err := x.r.AcceptMCPRoute(ctx, g, w)
	if err != nil {
		t.Fatal(err)
	}
	p, err := x.r.MCPRoute(ctx, g.OrganizationID, id)
	if err != nil {
		t.Fatal(err)
	}
	a, profile, err := x.r.GetAgent(ctx, "quote")
	if err != nil {
		t.Fatal(err)
	}
	if err = x.r.DecideMCPRoute(ctx, p, "delivering", "", []domain.MCPRouteItem{{Target: "quote", AgentVersion: a.Version, ProfileVersion: profile.Version, Assignment: w.Content}}); err != nil {
		t.Fatal(err)
	}
	if _, err = x.r.db.Exec("UPDATE agent_profiles SET profile_version=profile_version+1 WHERE agent_id='quote'"); err != nil {
		t.Fatal(err)
	}
	p, err = x.r.NextMCPRoute(ctx)
	if err != nil || p == nil {
		t.Fatal("pending plan missing", err)
	}
	before := nativeTaskCounts(t, x.r)
	if _, err = x.commands.MCPWrite(ctx, p.Grant, p.Delivery(p.Items[0])); !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatal("stale assignment accepted", err)
	}
	nativeTaskUnchanged(t, x.r, before)
}
