package agy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

const fixtureID = "11111111-2222-3333-4444-555555555555"

func acpFixture(t *testing.T, scenario string) (*ACPAdapter, openruntime.TurnRequest, context.Context) {
	t.Helper()
	dir := t.TempDir()
	binary, err := filepath.Abs("testdata/acp_fixture.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scenario"), []byte(scenario), 0600); err != nil {
		t.Fatal(err)
	}
	adapter, err := NewACPAdapter(Config{WorkingDir: dir, Binary: binary})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	t.Cleanup(func() {
		cancel()
		if err := adapter.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := validSpec()
	spec.AdapterID, spec.Model, spec.Session.ContextID = openruntime.AGYACP, DefaultACPModel, "task-1"
	req := testTurnRequest(spec)
	role := "Isolated ACP fixture"
	hash := sha256.Sum256([]byte(role))
	req.Execution.AgentInput = &domain.AgentExecutionInput{ProfileVersion: 1, WorkspaceRoot: dir,
		InstructionsPath: filepath.Join(dir, "role.md"), InstructionsContent: role, InstructionsSHA256: hex.EncodeToString(hash[:])}
	return adapter, req, ctx
}

func resumeFixture(r *openruntime.TurnRequest) {
	r.Execution.Spec.Session.Mode = domain.SessionModeResume
	r.SessionBinding = &domain.SessionBinding{ContextID: r.Task.ID, AgentID: r.Task.TargetAgentID,
		BackendID: r.Execution.Spec.BackendID, ProviderSessionID: fixtureID, State: domain.SessionBindingActive, Version: 1}
}

func calls(t *testing.T, req openruntime.TurnRequest) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(req.Execution.AgentInput.WorkspaceRoot, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestACPBoundResumeAndReplayIsolation(t *testing.T) {
	for _, scenario := range []string{"resume", "load"} {
		t.Run(scenario, func(t *testing.T) {
			a, r, ctx := acpFixture(t, scenario)
			t.Setenv("OPENAGENTX_ACTIVE_TASK_ID", "stale")
			if err := a.ConfigureInquiryContext("quote", filepath.Join(r.Execution.AgentInput.WorkspaceRoot, "control.sock")); err != nil {
				t.Fatal(err)
			}
			if err := a.Health(ctx); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(calls(t, r), "session/") {
				t.Fatal("health check started a session")
			}
			for i, want := range []string{"FIRST_OK", "SECOND_OK"} {
				if i == 1 {
					r.Task.ID, r.RunAttempt.TaskID, r.RunAttempt.ID = "task-2", "task-2", "run-2"
					r.Execution.Spec.Session.ContextID = r.Task.ID
					r.Task.Content = "SECOND_QUESTION"
					resumeFixture(&r)
				}
				var events []string
				h, err := a.StartTurn(ctx, r, openruntime.EventSinkFunc(func(_ context.Context, e openruntime.RuntimeEvent) error {
					events = append(events, e.Type)
					if e.Type == openruntime.ExecutionStartedEvent {
						proof, err := openruntime.DecodeExecutionStarted(e.Payload)
						if err != nil || proof.ProviderSessionID != fixtureID || proof.Evidence != openruntime.AGYACPUpdate || proof.RunID != r.RunAttempt.ID || proof.TaskID != r.Task.ID {
							t.Error("incorrect execution evidence")
						}
					}
					return nil
				}))
				if err != nil {
					t.Fatal(err)
				}
				result, err := h.Wait(ctx)
				if err != nil || result.Status != openruntime.TurnResultSucceeded || result.ProviderSessionID != fixtureID ||
					!result.FinalReply || result.Result != want || strings.Join(events, ",") != "session.bound,execution.started,agy.step_update" {
					t.Fatalf("got status=%s err=%v events=%v result matches=%t", result.Status, err, events, result.Result == want)
				}
			}
			trace := calls(t, r)
			if strings.Count(trace, "initialize") != 2 || strings.Count(trace, "session/new") != 1 ||
				strings.Count(trace, "session/"+scenario) != 1 || strings.Count(trace, "session/set_config_option") != 4 ||
				strings.Count(trace, "session/prompt") != 2 || strings.Count(trace, "session/close") != 2 {
				t.Fatal(trace)
			}
		})
	}
}

func TestACPExecutorWarningIsNotAnAnswer(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		want     openruntime.TurnResultStatus
	}{
		{"executor-error", openruntime.TurnResultFailed},
		{"executor-split", openruntime.TurnResultFailed},
		{"executor-tool", openruntime.TurnResultUncertain},
		{"executor-explanation", openruntime.TurnResultSucceeded},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			a, r, ctx := acpFixture(t, tc.scenario)
			resumeFixture(&r)
			var events []string
			h, err := a.StartTurn(ctx, r, openruntime.EventSinkFunc(func(_ context.Context, e openruntime.RuntimeEvent) error {
				events = append(events, e.Type)
				return nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			got, err := h.Wait(ctx)
			trace := calls(t, r)
			if err != nil || got.Status != tc.want || got.ProviderSessionID != fixtureID ||
				strings.Count(trace, "session/prompt") != 1 || strings.Count(trace, "session/close") != 1 {
				t.Fatalf("status=%s err=%v events=%v trace=%s", got.Status, err, events, trace)
			}
			if tc.want == openruntime.TurnResultSucceeded {
				if !got.FinalReply || !strings.HasSuffix(got.Result, "这是日志里的警告。") || len(events) != 3 {
					t.Fatal("genuine explanation was lost")
				}
				return
			}
			if got.FinalReply || got.Result != "" || !strings.Contains(got.Error, "执行器") ||
				strings.Contains(got.Error, "IdentitySection") || got.Termination.Kind != openruntime.TerminationRuntimeFailure {
				t.Fatal("executor warning escaped as a reply or failed to identify the runtime error")
			}
			if tc.want == openruntime.TurnResultFailed && strings.Join(events, ",") != "session.bound" {
				t.Fatalf("warning caused false progress events: %v", events)
			}
		})
	}
}

func TestACPFailClosedWithoutPromptReplay(t *testing.T) {
	for _, scenario := range []string{"auth", "bad-model", "wrong-id", "bind-denied", "replay-empty", "empty", "wrong-session", "bad-frame", "wrong-rpc", "drop", "late", "truncated"} {
		t.Run(scenario, func(t *testing.T) {
			a, r, ctx := acpFixture(t, scenario)
			resumeFixture(&r)
			started := false
			h, err := a.StartTurn(ctx, r, openruntime.EventSinkFunc(func(_ context.Context, e openruntime.RuntimeEvent) error {
				if e.Type == "session.bound" && scenario == "bind-denied" {
					return errors.New("rejected")
				}
				if e.Type == openruntime.ExecutionStartedEvent {
					started = true
				}
				return nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			res, err := h.Wait(ctx)
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			want, n := openruntime.TurnResultUncertain, 1
			switch scenario {
			case "auth", "bad-model", "wrong-id", "bind-denied":
				want, n = openruntime.TurnResultFailed, 0
			case "truncated":
				want = openruntime.TurnResultFailed
			}
			if res.Status != want || res.FinalReply || res.Result != "" || strings.Contains(res.Error, "PRIVATE_") ||
				(n == 0 || scenario == "replay-empty" || scenario == "empty" || scenario == "wrong-session") && started ||
				strings.Count(calls(t, r), "session/prompt") != n {
				t.Fatalf("status=%s err=%v started=%t trace=%s", res.Status, err, started, calls(t, r))
			}
		})
	}
	a, _, ctx := acpFixture(t, "logout")
	if !errors.Is(a.Health(ctx), errACPAuth) {
		t.Fatal("missing login must not appear healthy")
	}
}

func TestACPNativeDecisionAndCancel(t *testing.T) {
	for _, scenario := range []string{"approve", "reject", "permanent", "cancel-approval", "hold", "drop-cancel"} {
		t.Run(scenario, func(t *testing.T) {
			a, r, ctx := acpFixture(t, scenario)
			events := make(chan openruntime.RuntimeEvent, 12)
			sink := openruntime.EventSinkFunc(func(_ context.Context, e openruntime.RuntimeEvent) error {
				if strings.Contains(string(e.Payload), "PRIVATE_") {
					t.Error("private data in event")
				}
				events <- e
				return nil
			})
			h, err := a.StartTurn(ctx, r, sink)
			if err != nil {
				t.Fatal(err)
			}
			want, mark := openruntime.TurnResultSucceeded, "cancelled"
			if scenario != "permanent" {
				var id string
			pending:
				for {
					select {
					case <-ctx.Done():
						t.Fatal("did not reach control point")
					case <-h.(*acpTurn).done:
						t.Fatal("early exit")
					case e := <-events:
						if e.Type == openruntime.ExecutionStartedEvent && (scenario == "hold" || scenario == "drop-cancel") {
							break pending
						}
						if e.Type == "approval.requested" {
							var p map[string]any
							if err := json.Unmarshal(e.Payload, &p); err != nil {
								t.Fatal(err)
							}
							id = p["approval_request_id"].(string)
							break pending
						}
					}
				}
				if _, err := a.StartTurn(ctx, r, sink); err == nil {
					t.Fatal("concurrent turn accepted")
				}
				decision := domain.ApprovalDecision{Decision: domain.ApprovalDecisionApprove, ApprovalRequestID: "unrelated"}
				if err := h.DecideApproval(ctx, decision); err == nil || ctx.Err() != nil {
					t.Fatal("unrelated approval accepted or blocked")
				}
				if scenario == "approve" || scenario == "reject" {
					decision.ApprovalRequestID = id
					mark = "choice-allow_once"
					if scenario == "reject" {
						decision.Decision = domain.ApprovalDecisionReject
						mark = "choice-reject_once"
					}
					if err := h.DecideApproval(ctx, decision); err != nil {
						t.Fatal(err)
					}
					if err := h.DecideApproval(ctx, decision); err == nil {
						t.Fatal("duplicate decision accepted")
					}
				} else {
					if err := h.RequestCancel(ctx); err != nil {
						t.Fatal(err)
					}
					want, mark = openruntime.TurnResultCanceled, "session/cancel"
					if scenario == "drop-cancel" {
						want = openruntime.TurnResultUncertain
					}
				}
			}
			res, err := h.Wait(ctx)
			trace := calls(t, r)
			if ctx.Err() != nil || res.Status != want || strings.Count(trace, "session/prompt") != 1 ||
				strings.Count(trace, mark) != 1 || strings.Contains(trace, "choice-allow_always") ||
				want == openruntime.TurnResultSucceeded && res.Result != "FIRST_OK" ||
				scenario == "cancel-approval" && !strings.Contains(trace, "cancelled") {
				t.Fatalf("status=%s err=%v trace=%s", res.Status, err, trace)
			}
		})
	}
}

func TestInspectAGYConversationNeverPrompts(t *testing.T) {
	for _, scenario := range []string{"escaped", "wrong-id", "no-user"} {
		t.Run(scenario, func(t *testing.T) {
			a, turn, ctx := acpFixture(t, scenario)
			req := domain.AGYSessionAdoption{BackendID: "agy", WorkerID: "worker-agy", Generation: 1, ConversationID: fixtureID}
			preview, err := a.InspectConversation(ctx, req)
			if err != nil || preview.HistoryVerified || preview.WorkspaceRoot != turn.Execution.AgentInput.WorkspaceRoot {
				t.Fatalf("preview %v: %v", preview, err)
			}
			if scenario == "escaped" && preview.SourceWorkspace != "/previous/简历" {
				t.Fatalf("unexpected directory %s", preview.SourceWorkspace)
			}
			if strings.Contains(calls(t, turn), "session/load") {
				t.Fatal("preview loaded history")
			}
			req.Apply, req.SourceWorkspace, req.WorkspaceRoot = true, preview.SourceWorkspace, preview.WorkspaceRoot
			verified, err := a.InspectConversation(ctx, req)
			if scenario == "escaped" {
				if err != nil || !verified.HistoryVerified {
					t.Fatalf("missing proof %v: %v", verified, err)
				}
			} else if err == nil || verified.HistoryVerified {
				t.Fatal("unexpected verification")
			}
			trace := calls(t, turn)
			if strings.Contains(trace, "session/new") || strings.Contains(trace, "session/prompt") || strings.Contains(trace, "set_config") || strings.Count(trace, "session/load") != 1 {
				t.Fatal(trace)
			}
		})
	}
}
