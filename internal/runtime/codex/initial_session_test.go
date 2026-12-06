package codex

import (
	"context"
	"errors"
	"openagentx/internal/domain"
	"testing"
)

func TestInitialSessionNoTurnAndPublicationRetry(t *testing.T) {
	f := newFake(t)
	a := f.adapter(t, nil)
	input := &domain.AgentExecutionInput{ProfileVersion: 1, WorkspaceRoot: a.config.WorkingDir, InstructionsContent: "Owned role"}
	publishErr := errors.New("lost publication response")
	if _, err := a.InitializeSession(context.Background(), input, func(string) (*domain.AgentSession, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		named, resumed := false, false
		for _, method := range f.methods {
			if method == "thread/name/set" {
				named = true
			}
			if method == "thread/resume" && named {
				resumed = true
			}
		}
		if !resumed {
			t.Fatal("published before official persistence and durable resume")
		}
		return nil, publishErr
	}); !errors.Is(err, publishErr) {
		t.Fatal(err)
	}
	if a.ThreadID() != "" || a.State().InitialThreadID == "" {
		t.Fatal("uncommitted candidate became authoritative")
	}
	got, err := a.InitializeSession(context.Background(), input, func(thread string) (*domain.AgentSession, error) {
		return &domain.AgentSession{AgentID: "test", BackendID: "codex", ThreadID: thread, Version: 1}, nil
	})
	if err != nil || got.ThreadID != "native-thread" || a.ThreadID() != got.ThreadID {
		t.Fatalf("published=%+v err=%v", got, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	starts := 0
	for _, method := range f.methods {
		if method == "thread/start" {
			starts++
		}
		if method == "turn/start" || method == "thread/queue/add" || method == "thread/queue/start" {
			t.Fatalf("initialization dispatched model: %s", method)
		}
	}
	if starts != 1 {
		t.Fatalf("retry created %d threads", starts)
	}
}

func TestUncertainInitialSessionBlocksDispatchAcrossRestart(t *testing.T) {
	for _, pending := range []bool{true, false} {
		t.Run(map[bool]string{true: "unknown-thread-start", false: "unpublished-candidate"}[pending], func(t *testing.T) {
			f := newFake(t)
			a := f.adapter(t, nil)
			a.mu.Lock()
			a.state.State = "idle"
			a.state.InitialStartPending = pending
			if !pending {
				a.state.InitialThreadID = "native-thread"
			}
			if err := a.writeStateLocked(); err != nil {
				t.Fatal(err)
			}
			cfg := a.config
			a.mu.Unlock()
			restored, err := NewAdapter(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			for _, adapter := range []*Adapter{a, restored} {
				if adapter.ClaimReady() || adapter.CheckClaimReady(context.Background()) {
					t.Fatal("pending initialization was claimable")
				}
				if _, err = adapter.StartTurn(context.Background(), fixtureRequest(), successfulSink()); err == nil {
					t.Fatal("dispatch bypassed unresolved initial publication")
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.methods) != 0 {
				t.Fatalf("blocked dispatch reached Runtime: %v", f.methods)
			}
		})
	}
}
