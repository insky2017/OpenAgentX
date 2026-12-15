package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"

	"openagentx/internal/domain"
)

// Two local profiles can race on a shared installation without seeing each
// other's files. Only the registration transaction may claim the thread.
func TestPreparedHandoffRechecksThreadOwnershipAndRollsBack(t *testing.T) {
	ctx := context.Background()
	r, owner := userAdministrationFixture(t)
	installation, err := r.InstallationID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first := PreparedHandoff{InstallationID: installation, OwnerID: owner.ID, AgentID: "first", ThreadID: "original-thread", InputDigest: strings.Repeat("a", 64)}
	second := first
	second.AgentID = "second"
	apply := func(repo *Repository, h PreparedHandoff) error {
		p := &domain.Principal{ID: "agent-" + h.AgentID, Kind: domain.PrincipalAgent, DisplayName: h.AgentID, Status: domain.IdentityActive}
		a := &domain.AgentIdentity{ID: h.AgentID, PrincipalID: p.ID, OrganizationID: "default", DisplayName: p.DisplayName, Status: domain.AgentIdentityActive, Version: 1}
		profile := &domain.AgentProfileRecord{AgentID: a.ID, Version: 1, WorkspaceRoot: "/fixture/work", InstructionsPath: "/fixture/ROLE.md"}
		_, err := repo.ApplyPreparedHandoff(ctx, h, p, a, profile, agentEvents(a.ID, owner.PrincipalID, a.OrganizationID, p.ID, a.ID))
		return err
	}
	before := externalCount(t, r, "event_journal")
	for _, h := range []PreparedHandoff{first, second} {
		if err := r.CheckPreparedHandoff(ctx, h, false); err != nil {
			t.Fatal(err)
		}
	}
	fault := errors.New("fixture rollback")
	failing := newRepository(r.db, Options{Now: r.now, FaultInjector: func(at FaultPoint) error {
		if at == FaultBeforeCommit {
			return fault
		}
		return nil
	}})
	if e := apply(failing, first); !errors.Is(e, fault) || externalCount(t, r, "agents") != 0 || externalCount(t, r, "event_journal") != before {
		t.Fatalf("partial registration after rollback: %v", e)
	}
	wrong := first
	wrong.InstallationID = "other"
	if apply(r, wrong) == nil {
		t.Fatal("accepted another installation")
	}
	if e := apply(r, first); e != nil {
		t.Fatal(e)
	}
	if e := r.CheckPreparedHandoff(ctx, first, true); e != nil {
		t.Fatal(e)
	}
	if apply(r, second) == nil || r.CheckPreparedHandoff(ctx, second, false) == nil {
		t.Fatal("two Agents claimed one thread")
	}
	first.InputDigest = strings.Repeat("b", 64)
	if r.CheckPreparedHandoff(ctx, first, true) == nil {
		t.Fatal("changed handoff was accepted")
	}
	if externalCount(t, r, "agents") != 1 || externalCount(t, r, "event_journal") != before+2 {
		t.Fatal("registration or journal duplicated")
	}
	for _, table := range []string{"tasks", "mailbox_items", "run_attempts", "agent_sessions", "session_bindings"} {
		if externalCount(t, r, table) != 0 {
			t.Fatalf("registration changed %s", table)
		}
	}
}
