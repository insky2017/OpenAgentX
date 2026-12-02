package codex

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func TestDirectViewBlocksHandoffBeforeDispatchAndPublishedThreadReplacesOld(t *testing.T) {
	f := newFake(t)
	a := f.adapter(t, func(c *Config) { c.ThreadID = "old-thread" })
	terminal, err := os.OpenFile(filepath.Join(a.config.StateDir, "terminal.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	if err = GuardNativePublication(terminal, true); err != nil {
		t.Fatal(err)
	}
	req := fixtureRequest()
	req.Execution.Spec.Session.ForceNew = true
	h, err := a.StartTurn(context.Background(), req, successfulSink())
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.Wait(context.Background())
	if err != nil || r.Status != openruntime.TurnResultFailed || !r.SideEffectsKnown || a.ThreadID() != "old-thread" {
		t.Fatalf("busy handoff=%+v err=%v", r, err)
	}
	f.mu.Lock()
	count := len(f.methods)
	f.mu.Unlock()
	if count != 0 {
		t.Fatal("busy handoff reached Codex")
	}
	if err = terminal.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = a.StartTurn(context.Background(), req, successfulSink())
	if err != nil {
		t.Fatal(err)
	}
	r, err = h.Wait(context.Background())
	if err != nil || r.Status != openruntime.TurnResultSucceeded || a.ThreadID() != "old-thread" {
		t.Fatalf("candidate prematurely published %+v err=%v", r, err)
	}
	published := domain.AgentSession{Version: 1, ThreadID: r.ProviderSessionID}
	if err = a.ApplyPublishedSession(context.Background(), published); err != nil {
		t.Fatal(err)
	}
	if a.ThreadID() != published.ThreadID || !a.CheckClaimReady(context.Background()) || a.State().JoinedThreadID != published.ThreadID {
		t.Fatal("published thread was not observed and admitted")
	}
	if err = a.ApplyPublishedSession(context.Background(), domain.AgentSession{Version: 1, ThreadID: "old-thread"}); err == nil {
		t.Fatal("same session version changed thread")
	}
}
