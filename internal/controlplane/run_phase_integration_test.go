package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"openagentx/internal/api"
	workerclient "openagentx/internal/client/worker"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/runtime/agy"
	runtimenetwork "openagentx/internal/runtime/network"
	"openagentx/internal/safeoutput"
)

type phaseRun struct {
	*workerTestEnvironment
	client  *workerclient.UnixHTTPWorkerClient
	session *api.WorkerSession
	turn    openruntime.TurnRequest
}

func startPhaseRun(t *testing.T, configure func(*workerTestEnvironment)) phaseRun {
	t.Helper()
	ctx := context.Background()
	e, client, session, stop, done := workerUDSFixture(t, configure)
	t.Cleanup(func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("Worker UDS did not stop")
		}
	})
	task := e.createTask(t, "phase")
	item, err := client.ClaimMailbox(ctx, claimRequest(session, 1))
	if err != nil || item == nil || item.ID != task.MailboxItem.ID {
		t.Fatalf("claim: %v", err)
	}
	w := session.Worker
	begin, err := client.BeginAttempt(ctx, item.ID, api.BeginAttemptRequest{WorkerInstanceID: w.ID, AgentID: e.agentID,
		Generation: w.Generation, FencingToken: w.FencingToken, ExpectedItemState: domain.MailboxStateClaimed})
	if err != nil || begin.Turn.RunAttempt.Status != domain.RunAttemptStarting {
		t.Fatalf("begin: %v", err)
	}
	return phaseRun{e, client, session, begin.Turn}
}

func codexPhase(e *workerTestEnvironment) {
	d := &e.backend.Descriptor
	d.AdapterID, d.RuntimeIdentity.AdapterID = "codex-app-server", "codex-app-server"
	d.Approval, d.Steer, d.Cancel = openruntime.ApprovalNative, openruntime.SteerNative, openruntime.CancelNative
}

func (x phaseRun) batch(events ...openruntime.RuntimeEvent) api.EventBatch {
	w := x.session.Worker
	return api.EventBatch{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken,
		ExpectedRunVersion: x.turn.RunAttempt.Version, Events: events}
}

func (x phaseRun) emit(events ...openruntime.RuntimeEvent) error {
	return x.client.AppendRunEvents(context.Background(), x.turn.RunAttempt.ID, x.batch(events...))
}

func (x phaseRun) finish(result openruntime.TurnResult) error {
	w := x.session.Worker
	return x.client.FinishRun(context.Background(), x.turn.RunAttempt.ID, api.FinishRunRequest{
		WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken,
		ExpectedTaskVersion: x.turn.Task.Version, ExpectedRunVersion: x.turn.RunAttempt.Version, Result: result})
}

func (x phaseRun) check(t *testing.T, status domain.RunAttemptStatus, version int64, started bool) *domain.RunAttempt {
	t.Helper()
	ctx := context.Background()
	s, err := x.repository.ConsoleTaskSnapshot(ctx, x.agentID, x.turn.Task.ID)
	if err != nil || s.LatestRun == nil || s.LatestRun.Status != status || s.LatestRun.Version != version ||
		(s.LatestRun.PhaseSequence > 0) != started || s.LatestRun.PhaseSequence > s.SnapshotSequence ||
		s.WorkDelivery == nil || s.WorkDelivery.State != domain.MailboxStateAccepted {
		t.Fatalf("Run state or delivery mismatch, want %s v%d: %v", status, version, err)
	}
	got, err := x.repository.GetRunAttempt(ctx, s.LatestRun.ID)
	if err != nil || got.PhaseSequence != s.LatestRun.PhaseSequence || got.Status != status {
		t.Fatalf("Run read mismatch: %v", err)
	}
	journal, err := x.repository.ListTaskJournal(ctx, x.turn.Task.ID, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range journal {
		if event.EventType == "runtime.execution.started" || strings.Contains(string(event.Payload), "private-thread") {
			t.Fatal("internal proof leaked into Journal")
		}
		if event.EventType == "run_attempt.running" {
			count++
			if event.Sequence != got.PhaseSequence || event.AggregateID != got.ID || event.OrganizationID != x.orgID {
				t.Fatal("phase sequence or ownership mismatch")
			}
		}
	}
	if count > 1 || (count == 1) != started {
		t.Fatalf("running events=%d", count)
	}
	return got
}

func TestPhaseControlCAS(t *testing.T) {
	ctx := context.Background()
	x := startPhaseRun(t, codexPhase)
	run, task, w := x.turn.RunAttempt, x.turn.Task, x.session.Worker
	event := func(kind, body string) openruntime.RuntimeEvent {
		return openruntime.RuntimeEvent{Type: kind, Payload: json.RawMessage(body), OccurredAt: x.clock.Now()}
	}
	bind := event("session.bound", `{"provider_session_id":"private-thread","source":"new"}`)
	proof := openruntime.ExecutionStarted{RunID: run.ID, TaskID: task.ID, Evidence: openruntime.CodexQueuedInput, ProviderSessionID: "private-thread"}
	start := proof.Event()
	combined := x.batch(start)
	combined.Generation++
	combined.FencingToken++
	combined.ExpectedRunVersion++
	checkGuard := func(principal, token string, want error) {
		t.Helper()
		if err := x.service.AppendEvents(ctx, principal, token, run.ID, combined); !errors.Is(err, want) {
			t.Fatalf("guard precedence: want %v, got %v", want, err)
		}
	}
	checkGuard(x.workerID, "", domain.ErrUnauthorized)
	checkGuard(x.ownerID, x.session.SessionToken, domain.ErrUnauthorized)
	checkGuard(x.workerID, x.session.SessionToken, domain.ErrSessionGenerationConflict)
	combined.Generation--
	checkGuard(x.workerID, x.session.SessionToken, domain.ErrFencingRejected)
	combined.FencingToken--
	checkGuard(x.workerID, x.session.SessionToken, domain.ErrStaleVersion)
	if err := x.emit(start); err == nil {
		t.Fatal("unbound start accepted")
	}
	if err := x.emit(bind, event("turn.output", `{"text":"output"}`), event("turn.heartbeat", `{}`), event("agy.init", `{}`)); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"task", "run", "thread", "adapter", "extra", "generation", "fence", "version"} {
		bad := proof
		switch kind {
		case "task":
			bad.TaskID = "other-task"
		case "run":
			bad.RunID = "other-run"
		case "thread":
			bad.ProviderSessionID = "other-thread"
		case "adapter":
			bad.Evidence, bad.ProviderSessionID = openruntime.AGYStepUpdate, ""
		}
		batch := x.batch(bad.Event())
		switch kind {
		case "extra":
			batch.Events[0].Payload = json.RawMessage(`{"task_id":"t","run_id":"r","evidence":"agy_step_update","extra":1}`)
		case "generation":
			batch.Generation++
		case "fence":
			batch.FencingToken++
		case "version":
			batch.ExpectedRunVersion++
		}
		if err := x.client.AppendRunEvents(ctx, run.ID, batch); err == nil {
			t.Fatalf("accepted invalid %s", kind)
		}
	}
	commands, err := NewCommandService(x.repository, x.broker, x.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = commands.CreateMessage(ctx, x.ownerID, task.ID, api.CreateMessageRequest{SenderPrincipalID: x.ownerID, Content: "steer", Meta: api.CommandMeta{IdempotencyKey: "phase-message", ExpectedVersion: task.Version}}); err != nil {
		t.Fatal(err)
	}
	approval := event("approval.requested", `{"approval_request_id":"approval-phase","scope_digest":"phase-scope","expires_at":"2026-08-30T16:00:00Z"}`)
	if err := x.emit(approval); err != nil {
		t.Fatal(err)
	}
	waiting, err := x.repository.GetTask(ctx, task.ID)
	if err != nil || waiting.Status != domain.TaskStatusWaitingApproval {
		t.Fatal("approval missing")
	}
	decision, err := commands.DecideApproval(ctx, x.ownerID, "approval-phase", api.DecideApprovalRequest{Meta: api.CommandMeta{IdempotencyKey: "phase-approval", ExpectedVersion: waiting.Version}, DecidedBy: x.ownerID, Decision: domain.ApprovalDecisionReject})
	if err != nil {
		t.Fatal(err)
	}
	x.check(t, domain.RunAttemptStarting, 1, false)
	// The second event conflicts inside SQLite after the phase update.
	if err := x.emit(start, event("approval.requested", `{"approval_request_id":"approval-phase","scope_digest":"other-scope","expires_at":"2026-08-30T16:00:00Z"}`)); err == nil {
		t.Fatal("expected batch rollback")
	}
	x.check(t, domain.RunAttemptStarting, 1, false)
	storedBinding, err := x.repository.GetSessionBinding(ctx, task.ID, x.agentID, run.BackendID)
	if err != nil || storedBinding.Version != 1 || storedBinding.ProviderSessionID != proof.ProviderSessionID {
		t.Fatal("rollback lost or replaced the session binding")
	}
	// Duplicate acknowledgements can arrive in one batch and on competing
	// requests. All 100 observations must yield exactly one journal event.
	errs := make(chan error, 10)
	duplicates := make([]openruntime.RuntimeEvent, 10)
	for i := range duplicates {
		duplicates[i] = start
	}
	for range cap(errs) {
		go func() { errs <- x.emit(duplicates...) }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	x.check(t, domain.RunAttemptRunning, 1, true)
	accept := func(kind domain.MailboxKind) {
		t.Helper()
		item, err := x.client.ClaimMailbox(ctx, claimRequest(x.session, 0))
		if err != nil || item == nil || item.Kind != kind || item.ExpectedRunVersion != run.Version || item.TargetRunID != run.ID {
			t.Fatalf("expected %s in original epoch: %v", kind, err)
		}
		if err := x.client.AcceptMailboxItem(ctx, item.ID, api.AcceptRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken, ExpectedItemState: domain.MailboxStateClaimed, Outcome: domain.MailboxStateAccepted}); err != nil {
			t.Fatal(err)
		}
	}
	accept(domain.MailboxKindMessage)
	accept(domain.MailboxKindApproval)
	applied, err := x.repository.GetApprovalDecision(ctx, decision.Decision.ID)
	if err != nil || applied.State != domain.ApprovalDecisionApplied {
		t.Fatal("decision did not apply")
	}
	current, err := x.repository.GetTask(ctx, task.ID)
	if err != nil || current.Status != domain.TaskStatusRunning {
		t.Fatal("approval failed to resume Task")
	}
	if _, err = commands.CancelTask(ctx, x.ownerID, task.ID, api.CancelTaskRequest{Meta: api.CommandMeta{IdempotencyKey: "phase-cancel", ExpectedVersion: current.Version}, RequestedBy: x.ownerID}); err != nil {
		t.Fatal(err)
	}
	result := openruntime.TurnResult{Status: openruntime.TurnResultCanceled, Termination: openruntime.NewTermination(openruntime.TerminationControlCancel, x.clock.Now())}
	if err := x.finish(result); err == nil {
		t.Fatal("intent alone accepted as observed cancellation")
	}
	accept(domain.MailboxKindCancel)
	if err := x.finish(result); err != nil {
		t.Fatal(err)
	}
	if err := x.emit(start); err == nil {
		t.Fatal("late start accepted")
	}
	final := x.check(t, domain.RunAttemptCanceled, 2, true)
	decoded, _ := safeoutput.DecodeTurnResult(final.ResultJSON)
	if decoded == nil || decoded.Termination == nil || !decoded.Termination.ActorKnown || decoded.Termination.Kind != openruntime.TerminationControlCancel {
		t.Fatal("lost control evidence")
	}
}

func TestPhaseAGYProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	tool := filepath.Join(dir, "stream-fixture")
	const script = `#!/bin/sh
if [ "$1" = "--version" ]; then echo test-helper; exit 0; fi
cat > input.json
echo '{"event":"init","init":{"model":"default","cwd":"fixture","tools":[],"permission_mode":"test"}}'
echo '{"event":"step_update","step_update":{"conversation_id":"fixture","step_index":0,"state":"DONE","step_type":"user_input"}}'
echo '{"event":"step_update","step_update":{"conversation_id":"fixture","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"private-delta"}}'
echo '{"event":"result","result":{"conversation_id":"fixture","status":"SUCCESS","response":"done"}}'
`
	if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	identity, err := runtimenetwork.InspectRuntimeIdentity(ctx, "agy-batch", "1", tool, tool, tool)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := agy.NewAdapter(agy.Config{Binary: tool, HelperBinary: tool, RealBinary: tool, WorkingDir: dir, RuntimeIdentity: identity, Network: domain.NetworkPolicy{Mode: domain.NetworkInherit}})
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := adapter.Descriptor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	x := startPhaseRun(t, func(e *workerTestEnvironment) {
		e.clock.Advance(time.Since(e.clock.Now()))
		e.backend.Descriptor = descriptor
	})
	seen, steps := 0, 0
	handle, err := adapter.StartTurn(ctx, x.turn, openruntime.EventSinkFunc(func(ctx context.Context, event openruntime.RuntimeEvent) error {
		if event.Type == openruntime.ExecutionStartedEvent {
			seen++
			at := time.Now()
			if err := x.emit(event); err != nil {
				return err
			}
			current, err := x.repository.ConsoleTaskSnapshot(ctx, x.agentID, x.turn.Task.ID)
			if err != nil || current.LatestRun == nil || current.LatestRun.Status != domain.RunAttemptRunning || current.LatestRun.PhaseSequence <= 0 {
				return errors.New("AGY phase not visible while the input step is being handled")
			}
			t.Logf("AGY fixture evidence to committed Console projection: %d us", time.Since(at).Microseconds())
			return nil
		}
		if event.Type == "agy.step_update" {
			if seen != 1 || !strings.Contains(string(event.Payload), `"status":"running"`) || strings.Contains(string(event.Payload), "private-delta") {
				return errors.New("missing or unsafe native step projection")
			}
			steps++
		}
		return x.emit(event)
	}))
	if err != nil {
		t.Fatal(err)
	}
	result, err := handle.Wait(ctx)
	if err != nil || !result.FinalReply || result.Result != "done" || seen != 1 || steps != 2 {
		t.Fatalf("AGY child protocol: starts=%d err=%v", seen, err)
	}
	x.check(t, domain.RunAttemptRunning, 1, true)
	if err := x.finish(result); err != nil {
		t.Fatal(err)
	}
	x.check(t, domain.RunAttemptSucceeded, 2, true)
	input, err := os.ReadFile(filepath.Join(x.turn.Execution.AgentInput.WorkspaceRoot, "input.json"))
	if err != nil || !strings.Contains(string(input), x.turn.Task.Content) {
		t.Fatal("AGY child did not receive frozen task")
	}
}

func TestPhaseAGYACPRequiresMatchingSessionAndLiveUpdate(t *testing.T) {
	x := startPhaseRun(t, func(e *workerTestEnvironment) {
		d := &e.backend.Descriptor
		d.AdapterID, d.RuntimeIdentity.AdapterID = openruntime.AGYACP, openruntime.AGYACP
		d.BackendType, d.LaunchProtocol = "agy", "acp-stdio"
		d.Approval, d.Cancel = openruntime.ApprovalNative, openruntime.CancelNative
	})
	proof := openruntime.ExecutionStarted{RunID: x.turn.RunAttempt.ID, TaskID: x.turn.Task.ID,
		Evidence: openruntime.AGYACPUpdate, ProviderSessionID: "private-thread"}
	result := openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true,
		ProviderSessionID: proof.ProviderSessionID, Result: "done", SideEffectsKnown: true}
	bind := func(source string) openruntime.RuntimeEvent {
		payload, _ := json.Marshal(runtimeSessionPayload{ProviderSessionID: proof.ProviderSessionID, Source: source})
		return openruntime.RuntimeEvent{Type: "session.bound", Payload: payload, OccurredAt: x.clock.Now()}
	}
	if x.emit(proof.Event()) == nil || x.finish(result) == nil || x.emit(bind("resume")) == nil {
		t.Fatal("unbound start, finish, or mismatched session mode accepted")
	}
	wrong := proof
	wrong.ProviderSessionID = "unrelated"
	if x.emit(bind("new"), wrong.Event()) == nil || x.emit(proof.Event()) == nil {
		t.Fatal("session/proof mismatch did not roll back atomically")
	}
	if err := x.emit(bind("new")); err != nil {
		t.Fatal(err)
	}
	wrong = proof
	wrong.Evidence = openruntime.CodexQueuedInput
	if x.emit(wrong.Event()) == nil || x.finish(result) == nil {
		t.Fatal("wrong evidence or premature finish accepted")
	}
	x.check(t, domain.RunAttemptStarting, 1, false)
	if err := x.emit(proof.Event(), proof.Event()); err != nil {
		t.Fatal(err)
	}
	x.check(t, domain.RunAttemptRunning, 1, true)
	other := result
	other.ProviderSessionID = "unrelated"
	if x.finish(other) == nil {
		t.Fatal("finish changed session")
	}
	if err := x.finish(result); err != nil {
		t.Fatal(err)
	}
	x.check(t, domain.RunAttemptSucceeded, 2, true)
}

func TestPhaseLeaseExpiry(t *testing.T) {
	ctx := context.Background()
	x := startPhaseRun(t, codexPhase)
	if err := x.repository.CreatePrincipal(ctx, &domain.Principal{ID: "recovery", Kind: domain.PrincipalSystem, DisplayName: "Recovery", Status: domain.IdentityActive}, &domain.JournalEvent{ID: "event-system", ActorPrincipalID: x.ownerID, EventType: "principal.created", Payload: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	x.clock.Advance(3 * time.Minute)
	if err := x.service.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	run := x.check(t, domain.RunAttemptUncertain, 2, false)
	result, _ := safeoutput.DecodeTurnResult(run.ResultJSON)
	if result == nil || result.Termination == nil || result.Termination.Kind != openruntime.TerminationLeaseExpired || result.SideEffectsKnown {
		t.Fatal("expiry lacked conservative termination evidence")
	}
	proof := openruntime.ExecutionStarted{RunID: run.ID, TaskID: run.TaskID, Evidence: openruntime.CodexQueuedInput, ProviderSessionID: "private-thread"}
	if err := x.service.AppendEvents(ctx, x.workerID, x.session.SessionToken, run.ID, x.batch(proof.Event())); !errors.Is(err, domain.ErrLeaseExpired) {
		t.Fatalf("expired Worker guard: %v", err)
	}
}

func TestPhaseRaceWithFinish(t *testing.T) {
	x := startPhaseRun(t, codexPhase)
	run := x.turn.RunAttempt
	if err := x.emit(openruntime.RuntimeEvent{Type: "session.bound", Payload: json.RawMessage(`{"provider_session_id":"private-thread"}`), OccurredAt: x.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	start := openruntime.ExecutionStarted{TaskID: run.TaskID, RunID: run.ID, Evidence: openruntime.CodexQueuedInput, ProviderSessionID: "private-thread"}.Event()
	ready, startResult, finishResult := make(chan struct{}), make(chan error, 1), make(chan error, 1)
	go func() { <-ready; startResult <- x.emit(start) }()
	go func() {
		<-ready
		finishResult <- x.finish(openruntime.TurnResult{Status: openruntime.TurnResultUncertain, Termination: openruntime.NewTermination(openruntime.TerminationRuntimeDisconnected, x.clock.Now())})
	}()
	close(ready)
	startErr, finishErr := <-startResult, <-finishResult
	if finishErr != nil {
		t.Fatal(finishErr)
	}
	if err := x.emit(start); err == nil {
		t.Fatal("terminal run revived")
	}
	final := x.check(t, domain.RunAttemptUncertain, 2, startErr == nil)
	result, _ := safeoutput.DecodeTurnResult(final.ResultJSON)
	if result == nil || result.Termination == nil || result.Termination.Kind != openruntime.TerminationRuntimeDisconnected || result.SideEffectsKnown {
		t.Fatal("disconnect lost or upgraded")
	}
}

func TestPhaseCancelBeforeStart(t *testing.T) {
	ctx := context.Background()
	x := startPhaseRun(t, codexPhase)
	run := x.turn.RunAttempt
	commands, err := NewCommandService(x.repository, x.broker, x.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = commands.CancelTask(ctx, x.ownerID, run.TaskID, api.CancelTaskRequest{Meta: api.CommandMeta{IdempotencyKey: "early-cancel", ExpectedVersion: x.turn.Task.Version}, RequestedBy: x.ownerID}); err != nil {
		t.Fatal(err)
	}
	start := openruntime.ExecutionStarted{TaskID: run.TaskID, RunID: run.ID, Evidence: openruntime.CodexQueuedInput, ProviderSessionID: "private-thread"}.Event()
	if err := x.emit(openruntime.RuntimeEvent{Type: "session.bound", Payload: json.RawMessage(`{"provider_session_id":"private-thread"}`), OccurredAt: x.clock.Now()}, start); err != nil {
		t.Fatal(err)
	}
	x.check(t, domain.RunAttemptRunning, 1, true)
	item, err := x.client.ClaimMailbox(ctx, claimRequest(x.session, 0))
	if err != nil || item == nil || item.Kind != domain.MailboxKindCancel || item.ExpectedRunVersion != run.Version || item.TargetRunID != run.ID {
		t.Fatalf("cancel lost: %v", err)
	}
	if err := x.finish(openruntime.TurnResult{Status: openruntime.TurnResultUncertain, Termination: openruntime.NewTermination(openruntime.TerminationNativeInterrupt, x.clock.Now())}); err != nil {
		t.Fatal(err)
	}
	final := x.check(t, domain.RunAttemptUncertain, 2, true)
	task, err := x.repository.GetTask(ctx, run.TaskID)
	if err != nil || task.Status != domain.TaskStatusUncertain || task.CancelRequestedBy == nil {
		t.Fatal("cancel intent changed uncertain result")
	}
	result, _ := safeoutput.DecodeTurnResult(final.ResultJSON)
	if result == nil || result.Termination == nil || result.Termination.ActorKnown || result.Termination.Kind != openruntime.TerminationNativeInterrupt {
		t.Fatal("native interruption incorrectly attributed to control")
	}
}

// Exercise the real wrapper and child without using a logged-in profile or
// a model. An authentication failure before a live step must never advance
// the Run or deliver output. TestPhaseAGYProcess verifies the positive path.
func TestPhaseAGYOfflineProcess(t *testing.T) {
	if os.Getenv("OAX_AGY_OFFLINE_PROBE") != "1" {
		t.Skip("requires local agy, agy-graft and mgraftcp")
	}
	wrapper, err := exec.LookPath("agy-graft")
	if err != nil {
		t.Fatal(err)
	}
	real, err := exec.LookPath("agy")
	if err != nil {
		t.Fatal(err)
	}
	helper, err := exec.LookPath("mgraftcp")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
		home := filepath.Join(dir, key)
		if err := os.Mkdir(home, 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, home)
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(key, "http://127.0.0.1:1")
	}
	for _, key := range []string{"SSH_AUTH_SOCK", "NO_PROXY", "no_proxy", "AGY_GRAFT_CONFIG"} {
		t.Setenv(key, "")
	}
	t.Setenv("AGY_GRAFT_REAL_BIN", real)
	t.Setenv("AGY_GRAFT_MGRAFTCP_BIN", helper)
	t.Setenv("AGY_GRAFT_NATIVE_PROXY", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	identity, err := runtimenetwork.InspectRuntimeIdentity(ctx, "agy-batch", "1", wrapper, helper, real)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := agy.NewAdapter(agy.Config{Binary: wrapper, HelperBinary: helper, RealBinary: real, WorkingDir: dir, Timeout: 12 * time.Second, RuntimeIdentity: identity, Network: domain.NetworkPolicy{Mode: domain.NetworkInherit}})
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := adapter.Descriptor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	x := startPhaseRun(t, func(e *workerTestEnvironment) {
		e.clock.Advance(time.Since(e.clock.Now()))
		e.backend.Descriptor = descriptor
	})
	var events []string
	handle, err := adapter.StartTurn(ctx, x.turn, openruntime.EventSinkFunc(func(ctx context.Context, event openruntime.RuntimeEvent) error {
		events = append(events, event.Type)
		return x.emit(event)
	}))
	if err != nil {
		t.Fatal(err)
	}
	result, err := handle.Wait(ctx)
	var cliExit *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &cliExit) || cliExit.ExitCode() != 1 || !strings.Contains(strings.ToLower(result.Error), "auth") ||
		result.FinalReply || result.Status != openruntime.TurnResultUncertain || result.Termination == nil ||
		result.Termination.Kind != openruntime.TerminationRuntimeFailure || len(events) != 1 || events[0] != "agy.result" {
		t.Fatal("expected an isolated pre-execution authentication failure")
	}
	x.check(t, domain.RunAttemptStarting, 1, false)
	if err = x.finish(result); err != nil {
		t.Fatal(err)
	}
	x.check(t, domain.RunAttemptUncertain, 2, false)
	t.Logf("real AGY rejected before input: exit=%d event=%s phase_sequence=0 status=%s final_reply=%v", cliExit.ExitCode(), events[0], result.Status, result.FinalReply)
}
