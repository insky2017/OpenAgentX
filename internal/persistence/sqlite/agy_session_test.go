package sqlite

import (
	"context"
	"errors"
	"testing"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func TestAdoptAGYSessionFencesProofAndAtomicPublication(t *testing.T) {
	r, f, _ := externalFixture(t)
	d := messageDescriptor(openruntime.SteerUnsupported)
	d.AdapterID, d.RuntimeIdentity.AdapterID, d.LaunchProtocol = openruntime.AGYACP, openruntime.AGYACP, "acp-stdio"
	w, _ := registerMessageWorker(t, r, f, d)
	ctx := context.Background()
	req := domain.AGYSessionAdoption{WorkerID: w.ID, Generation: w.Generation, BackendID: "local", ConversationID: "11111111-2222-3333-4444-555555555555", Apply: true, WorkspaceRoot: "/srv/openagentx/quote", SourceWorkspace: "/previous"}
	proof := domain.AGYSessionProof{ConversationID: req.ConversationID, SourceWorkspace: req.SourceWorkspace, WorkspaceRoot: req.WorkspaceRoot, HistoryVerified: true}
	before := externalCount(t, r, "event_journal")
	if s, err := r.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, req, nil); err != nil || s.Version != 0 {
		t.Fatalf("preflight: %v %v", s, err)
	}
	if _, err := r.AdoptAGYSession(ctx, f.agentPrincipal, f.agentID, req, &proof); err == nil {
		t.Fatal("Agent acting as owner")
	}
	bad := req
	bad.Generation++
	if _, err := r.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, bad, &proof); err == nil {
		t.Fatal("wrong Worker generation")
	}
	badProof := proof
	badProof.HistoryVerified = false
	if _, err := r.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, req, &badProof); err == nil {
		t.Fatal("unverified history")
	}
	badProof = proof
	badProof.SourceWorkspace = "/other"
	if _, err := r.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, req, &badProof); err == nil {
		t.Fatal("wrong source")
	}
	fault := errors.New("interrupt commit")
	failing := newRepository(r.db, Options{Now: r.now, FaultInjector: func(point FaultPoint) error {
		if point == FaultBeforeCommit {
			return fault
		}
		return nil
	}})
	if _, err := failing.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, req, &proof); !errors.Is(err, fault) {
		t.Fatalf("fault not reached: %v", err)
	}
	if externalCount(t, r, "event_journal") != before || externalCount(t, r, "agent_sessions") != 0 {
		t.Fatal("partial publication")
	}
	for i := 0; i < 2; i++ {
		current, err := r.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, req, &proof)
		if err != nil || current.Version != 1 || current.ThreadID != req.ConversationID || current.ContextTaskID != "" {
			t.Fatalf("publication %v: %v", current, err)
		}
	}
	if externalCount(t, r, "event_journal") != before+1 || externalCount(t, r, "agent_sessions") != 1 || externalCount(t, r, "tasks")+externalCount(t, r, "mailbox_items") != 0 {
		t.Fatal("adoption replayed or dispatched work")
	}
	competing := req
	competing.ConversationID = "22222222-2222-3333-4444-555555555555"
	proof.ConversationID = competing.ConversationID
	if _, err := r.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, competing, &proof); !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatalf("stale switch: %v", err)
	}
	competing.ExpectedVersion, competing.ExpectedThreadID = 1, req.ConversationID
	s, err := r.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, competing, &proof)
	if err != nil || s.ThreadID != competing.ConversationID || s.Version != 2 {
		t.Fatalf("confirmed switch: %v %v", s, err)
	}
	// A new Task may enter while the Worker is checking session/load.
	req.ExpectedVersion, req.ExpectedThreadID = s.Version, s.ThreadID
	proof.ConversationID = req.ConversationID
	if _, err := r.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, req, nil); err != nil {
		t.Fatal(err)
	}
	createTask(t, r, f, "during-adoption")
	if _, err := r.AdoptAGYSession(ctx, f.ownerPrincipal, f.agentID, req, &proof); err == nil {
		t.Fatal("replaced a session with queued work")
	}
	active, err := r.ReadAgentSession(ctx, f.agentID, req.BackendID)
	if err != nil || active.ThreadID != competing.ConversationID || active.Version != 2 {
		t.Fatal("the accepted Task lost its authoritative session")
	}
}
