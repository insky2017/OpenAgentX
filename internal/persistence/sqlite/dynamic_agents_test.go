package sqlite

import (
	"context"
	"errors"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
	"testing"
)

func TestDynamicAgentTransactionRollbackSummaryAndOwnerKind(t *testing.T) {
	r, owner := userAdministrationFixture(t)
	ctx := context.Background()
	p := &domain.Principal{ID: "agent-dynamic", Kind: domain.PrincipalAgent, DisplayName: "Dynamic", Status: domain.IdentityActive}
	a := &domain.AgentIdentity{ID: "dynamic", PrincipalID: p.ID, OrganizationID: "default", DisplayName: "Dynamic", Status: domain.AgentIdentityActive, Version: 1}
	profile := &domain.AgentProfileRecord{AgentID: a.ID, Version: 1, InstructionsPath: "/fixture/ROLE.md", WorkspaceRoot: "/fixture/work", Summary: "A durable public summary"}
	before := externalCount(t, r, "event_journal")
	for _, point := range []FaultPoint{FaultAfterStateWrite, FaultBeforeCommit} {
		failing := newRepository(r.db, Options{Now: r.now, FaultInjector: func(at FaultPoint) error {
			if at == point {
				return errors.New("fixture rollback")
			}
			return nil
		}})
		if _, e := failing.ApplyAgent(ctx, p, a, profile, agentEvents(string(point), owner.PrincipalID, "default", p.ID, a.ID)); e == nil {
			t.Fatal("injection missed")
		}
		if externalCount(t, r, "agents") != 0 || externalCount(t, r, "agent_profiles") != 0 || externalCount(t, r, "event_journal") != before {
			t.Fatal("partial Agent registration survived rollback")
		}
		var count int
		r.db.QueryRow(`SELECT COUNT(*) FROM principals WHERE principal_id=?`, p.ID).Scan(&count)
		if count != 0 {
			t.Fatal("principal escaped rollback")
		}
	}
	if _, e := r.db.Exec(`UPDATE principals SET kind='agent' WHERE principal_id=?`, owner.PrincipalID); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ApplyAgent(ctx, p, a, profile, agentEvents("kind", owner.PrincipalID, "default", p.ID, a.ID)); e == nil {
		t.Fatal("agent principal owner accepted")
	}
	r.db.Exec(`UPDATE principals SET kind='human' WHERE principal_id=?`, owner.PrincipalID)
	if created, e := r.ApplyAgent(ctx, p, a, profile, agentEvents("committed", owner.PrincipalID, "default", p.ID, a.ID)); e != nil || !created {
		t.Fatalf("create=%v %v", created, e)
	}
	_, loaded, e := r.GetAgent(ctx, a.ID)
	if e != nil || loaded.Summary != profile.Summary {
		t.Fatal("summary not persisted")
	}
	profile.Summary = "changed"
	if _, e = r.ApplyAgent(ctx, p, a, profile, agentEvents("conflict", owner.PrincipalID, "default", p.ID, a.ID)); e == nil {
		t.Fatal("summary conflict overwritten")
	}
}
func TestInitialSessionCASLeaseRollbackAndReplay(t *testing.T) {
	r, f, _ := externalFixture(t)
	ctx := context.Background()
	d := messageDescriptor(openruntime.SteerNative)
	d.AdapterID = "codex-app-server"
	d.RuntimeIdentity.AdapterID = d.AdapterID
	d.SessionHandoff = true
	w, _ := registerMessageWorker(t, r, f, d)
	req := domain.InitialSessionRequest{BackendID: "local", WorkerID: w.ID, Generation: w.Generation, ThreadID: "fresh-thread"}
	before := externalCount(t, r, "event_journal")
	failing := newRepository(r.db, Options{Now: r.now, FaultInjector: func(at FaultPoint) error {
		if at == FaultBeforeCommit {
			return errors.New("fixture rollback")
		}
		return nil
	}})
	if _, e := failing.InitializeAgentSession(ctx, f.ownerPrincipal, f.agentID, req); e == nil {
		t.Fatal("publication fault missed")
	}
	if externalCount(t, r, "agent_sessions") != 0 || externalCount(t, r, "event_journal") != before {
		t.Fatal("partial initial publication")
	}
	wrong := req
	wrong.Generation++
	if _, e := r.InitializeAgentSession(ctx, f.ownerPrincipal, f.agentID, wrong); e == nil {
		t.Fatal("wrong generation accepted")
	}
	if _, e := r.InitializeAgentSession(ctx, f.agentPrincipal, f.agentID, req); e == nil {
		t.Fatal("agent actor accepted")
	}
	published, e := r.InitializeAgentSession(ctx, f.ownerPrincipal, f.agentID, req)
	if e != nil || published.Version != 1 || published.ContextTaskID != "" {
		t.Fatalf("initial publication=%+v %v", published, e)
	}
	replay, e := r.InitializeAgentSession(ctx, f.ownerPrincipal, f.agentID, req)
	if e != nil || *published != *replay || externalCount(t, r, "event_journal") != before+1 {
		t.Fatal("initial publication replay changed state")
	}
	req.ThreadID = ""
	preview, e := r.InitializeAgentSession(ctx, f.ownerPrincipal, f.agentID, req)
	if e != nil || preview.ThreadID != published.ThreadID {
		t.Fatal("existing authoritative thread not reused")
	}
	req.ThreadID = "replacement"
	if _, e = r.InitializeAgentSession(ctx, f.ownerPrincipal, f.agentID, req); e == nil {
		t.Fatal("initial publication replaced history")
	}
	if externalCount(t, r, "tasks") != 0 || externalCount(t, r, "run_attempts") != 0 || externalCount(t, r, "mailbox_items") != 0 {
		t.Fatal("initialization created model work")
	}
}
