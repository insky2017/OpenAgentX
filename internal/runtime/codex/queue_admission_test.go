package codex

import (
	"context"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	openruntime "openagentx/internal/runtime"
)

// The fixture interleaves a native turn after the last idle read. This
// reproduces provider queue arbitration without inferring success from a
// post-dispatch comparison against the native turn ID.
func TestQueueRacePreservesNativeInputAndUsesSameSubmission(t *testing.T) {
	f := newFake(t)
	calls := 0
	f.queueGuard = func(c *websocket.Conn, m RPCMessage) bool {
		calls++
		if calls != 1 {
			return false
		}
		writeEvent(c, "turn/started", map[string]any{"threadId": "native-thread", "turn": map[string]any{"id": "foreground"}})
		writeEvent(c, "item/completed", map[string]any{"threadId": "native-thread", "turnId": "foreground", "item": map[string]any{"type": "agentMessage", "id": "human-output", "phase": "final_answer", "text": "human reply"}})
		_ = c.WriteJSON(RPCMessage{ID: m.ID, Error: &RPCError{Code: -32600, Message: "thread already has an active or pending turn"}})
		writeEvent(c, "turn/completed", map[string]any{"threadId": "native-thread", "turn": map[string]any{"id": "foreground", "status": "completed"}})
		return true
	}
	a := f.adapter(t, func(c *Config) { c.ThreadID = "native-thread" })
	h, err := a.StartTurn(context.Background(), fixtureRequest(), successfulSink())
	if err != nil {
		t.Fatal(err)
	}
	result, err := h.Wait(context.Background())
	if err != nil || result.Result != "Complete authoritative reply" {
		t.Fatalf("run=%+v err=%v", result, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	add, start := 0, 0
	for i, m := range f.methods {
		switch m {
		case "thread/queue/add":
			add++
		case "thread/queue/start":
			start++
			if f.params[i]["queuedSubmissionId"] != "queue-1" {
				t.Fatal("retry changed queue identity")
			}
		case "turn/start", "turn/steer", "turn/interrupt":
			t.Fatal(m)
		}
	}
	if add != 1 || start != 2 {
		t.Fatalf("adds=%d starts=%d", add, start)
	}
}

func TestDispatchRejectsIncompatibleThreadBeforeQueueAdd(t *testing.T) {
	f := newFake(t)
	a := f.adapter(t, func(c *Config) { c.ThreadID = "native-thread" })
	req := fixtureRequest()
	req.Execution.Spec.ApprovalPolicy = "on-request"
	if _, err := a.StartTurn(context.Background(), req, successfulSink()); err == nil || !strings.Contains(err.Error(), "approval policy") {
		t.Fatalf("error=%v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.methods {
		if m == "turn/start" || m == "thread/queue/add" || m == "thread/settings/update" {
			t.Fatalf("unexpected dispatch attempt %s", m)
		}
	}
}

func TestForeignSettingsAndTurnStayOutOfRun(t *testing.T) {
	f := newFake(t)
	f.queueGuard = func(c *websocket.Conn, m RPCMessage) bool {
		writeEvent(c, "thread/settings/updated", map[string]any{"threadId": "another-thread", "threadSettings": map[string]any{"model": "another-model", "cwd": "/elsewhere"}})
		return false
	}
	a := f.adapter(t, nil)
	h, err := a.StartTurn(context.Background(), fixtureRequest(), successfulSink())
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.Wait(context.Background())
	if err != nil || r.Status != openruntime.TurnResultSucceeded {
		t.Fatalf("run=%+v err=%v", r, err)
	}
}

// Golden framing of 0.173.0's idle empty queue: add returns its receipt,
// queue/start reports that the submission has disappeared, then the server
// identifies the initial user message of the independently started turn.
func TestAutoConsumptionRequiresInitialClientMessage(t *testing.T) {
	f := newFake(t)
	req := fixtureRequest()
	f.queueGuard = func(c *websocket.Conn, m RPCMessage) bool {
		_ = c.WriteJSON(RPCMessage{ID: m.ID, Error: &RPCError{Code: -32600, Message: "queued submission not found: queue-1"}})
		user := func(turn, client, text string) {
			writeEvent(c, "item/completed", map[string]any{"threadId": "native-thread", "turnId": turn, "item": map[string]any{"type": "userMessage", "clientId": client, "id": "input-" + client, "content": []providerInput{{Type: "text", Text: text}}}})
		}
		start := func(turn string) {
			writeEvent(c, "turn/started", map[string]any{"threadId": "native-thread", "turn": map[string]any{"id": turn}})
		}
		start("human")
		user("human", "native-user", "human input")
		start("human")                                     // replaying turn/started cannot reopen first-input eligibility
		user("human", req.RunAttempt.ID, buildPrompt(req)) // a steer into this turn cannot establish ownership
		start("machine")
		user("machine", req.RunAttempt.ID, buildPrompt(req))
		writeEvent(c, "item/completed", map[string]any{"threadId": "native-thread", "turnId": "machine", "item": map[string]any{"type": "agentMessage", "id": "final", "text": "queue answer", "phase": "final_answer"}})
		writeEvent(c, "turn/completed", map[string]any{"threadId": "native-thread", "turn": map[string]any{"id": "machine", "status": "completed"}})
		return true
	}
	a := f.adapter(t, nil)
	starts := 0
	h, err := a.StartTurn(context.Background(), req, openruntime.EventSinkFunc(func(_ context.Context, e openruntime.RuntimeEvent) error {
		if e.Type == openruntime.ExecutionStartedEvent {
			starts++
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.Wait(context.Background())
	if err != nil || starts != 1 || r.Result != "queue answer" || a.State().TurnID != "machine" {
		t.Fatalf("wrong auto-consumed turn: result=%+v err=%v state=%s", r, err, a.State().TurnID)
	}
}

func TestQueueStartReceiptAloneDoesNotAdvanceRun(t *testing.T) {
	f := newFake(t)
	req := fixtureRequest()
	f.queueGuard = func(c *websocket.Conn, m RPCMessage) bool {
		writeEvent(c, "turn/started", map[string]any{"threadId": "native-thread", "turn": map[string]any{"id": "wrong-input"}})
		for _, client := range []string{"human", req.RunAttempt.ID} {
			writeEvent(c, "item/completed", map[string]any{"threadId": "native-thread", "turnId": "wrong-input", "item": map[string]any{
				"id": "input-" + client, "type": "userMessage", "clientId": client, "content": []providerInput{{Type: "text", Text: buildPrompt(req)}}}})
		}
		writeResult(c, m.ID, map[string]any{"turn": map[string]any{"id": "wrong-input", "status": "inProgress"}})
		writeEvent(c, "turn/completed", map[string]any{"threadId": "native-thread", "turn": map[string]any{"id": "wrong-input", "status": "completed"}})
		return true
	}
	a := f.adapter(t, nil)
	h, err := a.StartTurn(context.Background(), req, openruntime.EventSinkFunc(func(_ context.Context, e openruntime.RuntimeEvent) error {
		if e.Type == openruntime.ExecutionStartedEvent {
			t.Error("foreign initial input caused a phase advance")
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.Wait(context.Background())
	if err == nil || r.Status != openruntime.TurnResultUncertain || r.FinalReply {
		t.Fatal("unverified input reported success")
	}
}
