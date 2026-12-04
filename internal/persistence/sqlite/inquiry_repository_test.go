package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func inquiryRequest(x sessionFixture, key string) api.CreateTaskRequest {
	return api.CreateTaskRequest{Meta: api.CommandMeta{IdempotencyKey: key}, SenderPrincipalID: x.f.ownerPrincipal, TargetAgentID: x.f.agentID, OrganizationID: x.f.organizationID, DispatchMode: domain.DispatchModeCoordinated, Intent: domain.TaskIntentQuery, Content: "只核查事实", Inquiry: &domain.InquiryContext{}}
}

func TestInquiryUsesV7BootstrapSessionAndOrdinaryRun(t *testing.T) {
	x := newSessionFixture(t)
	ctx := context.Background()
	if n := externalCount(t, x.r, "agent_sessions"); n != 0 {
		t.Fatalf("fixture must cover an empty agent_sessions: %d", n)
	}
	req := inquiryRequest(x, "inquiry-normal")
	created, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := x.r.GetSessionBinding(ctx, created.TaskID, x.f.agentID, "local")
	if err != nil || b.ProviderSessionID != "old-thread" {
		t.Fatalf("lost bootstrap thread: %+v %v", b, err)
	}
	before := nativeTaskCounts(t, x.r)
	if replay, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, req); err != nil || replay.TaskID != created.TaskID {
		t.Fatalf("replay %+v %v", replay, err)
	}
	nativeTaskUnchanged(t, x.r, before)
	run := x.begin(t, created.TaskID, "inquiry")
	x.bound(t, run, "old-thread")
	if err = x.finish(run, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true, Result: "verified answer", ProviderSessionID: "old-thread"}); err != nil {
		t.Fatal(err)
	}
	task, err := x.r.GetTask(ctx, created.TaskID)
	if err != nil || task.Status != domain.TaskStatusSucceeded || task.Result == nil || *task.Result != "verified answer" {
		t.Fatalf("task=%+v %v", task, err)
	}
	if externalCount(t, x.r, "agent_sessions") != 0 {
		t.Fatal("inquiry changed the authoritative session table")
	}
}

func TestInquiryOfflineDrainingAndUnreadyNeverEnqueue(t *testing.T) {
	for _, state := range []string{"offline", "draining", "expired", "backend", "resume_unavailable", "paused", "session", "self", "unknown"} {
		t.Run(state, func(t *testing.T) {
			x := newSessionFixture(t)
			req := inquiryRequest(x, "reject-"+state)
			switch state {
			case "offline", "draining":
				_, _ = x.r.db.Exec(`UPDATE worker_instances SET status=?`, state)
			case "expired":
				_, _ = x.r.db.Exec(`UPDATE worker_instances SET lease_until=?`, formatTime(repositoryTestTime.Add(-time.Second)))
			case "paused":
				if _, err := x.r.db.Exec(`INSERT INTO worker_commands(worker_command_id,worker_instance_id,generation,kind,state,requested_by,idempotency_key,created_at) VALUES('pause',?,?,'drain','pending',?,'pause',?)`, x.worker.ID, x.worker.Generation, x.f.ownerPrincipal, formatTime(repositoryTestTime)); err != nil {
					t.Fatal(err)
				}
			case "session":
				if _, err := x.r.db.Exec(`UPDATE session_bindings SET state='invalid'`); err != nil {
					t.Fatal(err)
				}
			case "backend":
				_, _ = x.r.db.Exec(`UPDATE runtime_backend_registrations SET health='unavailable'`)
			case "resume_unavailable":
				x.descriptor.SessionModes = []domain.SessionMode{domain.SessionModeNew}
				raw, err := json.Marshal(x.descriptor)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := x.r.db.Exec(`UPDATE runtime_backend_registrations SET descriptor_json=?`, string(raw)); err != nil {
					t.Fatal(err)
				}
			case "self":
				req.Inquiry.FromAgentID = x.f.agentID
			case "unknown":
				req.TargetAgentID = "missing"
			}
			before := nativeTaskCounts(t, x.r)
			if _, err := x.commands.CreateTask(context.Background(), x.f.ownerPrincipal, req); err == nil {
				t.Fatal("accepted unavailable/self target")
			}
			nativeTaskUnchanged(t, x.r, before)
		})
	}
}

// Fixture-only active sources use real repository transitions; no production
// database or running Agent is involved.
func inquiryActiveSource(t *testing.T, x sessionFixture, agent, parent string) (*domain.Task, *domain.RunAttempt) {
	t.Helper()
	ctx := context.Background()
	f := x.f
	f.agentID = agent
	f.agentPrincipal = "principal-" + agent
	task, msg, item, event := newTaskDelivery(f, "caller-"+agent)
	if parent != "" {
		task.ParentTaskID = &parent
	}
	created, err := x.r.CreateTask(ctx, task, msg, item, event)
	if err != nil {
		t.Fatal(err)
	}
	w := &domain.WorkerInstance{ID: "worker-inquiry-" + agent, AgentID: agent, Generation: 1, Transport: domain.WorkerTransportUnix, AuthenticatedPrincipal: f.agentPrincipal, Status: domain.WorkerStatusOnline, LeaseUntil: repositoryTestTime.Add(time.Hour), FencingToken: 1}
	if err = x.r.CreateWorkerInstance(ctx, w, journalEvent("worker-"+agent, "worker.registered", f.ownerPrincipal, f.organizationID)); err != nil {
		t.Fatal(err)
	}
	run := &domain.RunAttempt{ID: "run-inquiry-" + agent, TaskID: task.ID, AgentID: agent, Version: 1, Status: domain.RunAttemptRunning, WorkerInstanceID: w.ID, FencingToken: w.FencingToken, LeaseUntil: w.LeaseUntil, ExecutionSpecVersion: 1, RequestedExecutionJSON: `{}`, ResolvedExecutionJSON: `{}`, AdapterID: "fake", BackendID: "local", Model: "model-1", ReasoningMode: domain.ReasoningEffort, ReasoningValue: "high"}
	if _, err = x.r.BeginRunAttempt(ctx, created.Task.Version, run, journalEvent("task-start-"+agent, "task.running", f.ownerPrincipal, f.organizationID), journalEvent("run-start-"+agent, "run_attempt.started", f.ownerPrincipal, f.organizationID)); err != nil {
		t.Fatal(err)
	}
	return task, run
}

func TestInquiryFullActiveAncestorChainAndStaleParent(t *testing.T) {
	for _, depth := range []int{2, 3} {
		t.Run(string(rune('0'+depth)), func(t *testing.T) {
			x := newSessionFixture(t)
			ctx := context.Background()
			root, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, inquiryRequest(x, "root"))
			if err != nil {
				t.Fatal(err)
			}
			x.begin(t, root.TaskID, "root")
			parent, run := inquiryActiveSource(t, x, "pay", root.TaskID)
			if depth == 3 {
				parent, run = inquiryActiveSource(t, x, "other", parent.ID)
			}
			req := inquiryRequest(x, "cycle")
			req.Inquiry.FromAgentID = parent.TargetAgentID
			// Omitted parent must resolve from the current Run, not evade the loop.
			before := nativeTaskCounts(t, x.r)
			_, err = x.commands.CreateTask(ctx, x.f.ownerPrincipal, req)
			nativeTaskErrorCode(t, err, "CONFLICT")
			nativeTaskUnchanged(t, x.r, before)
			req.ParentTaskID = x.source
			req.Inquiry.RunID = run.ID
			_, err = x.commands.CreateTask(ctx, x.f.ownerPrincipal, req)
			nativeTaskErrorCode(t, err, "CONFLICT")
			nativeTaskUnchanged(t, x.r, before)
		})
	}
}

func TestInquiryBusyQueueAndQueuedCancelCAS(t *testing.T) {
	x := newSessionFixture(t)
	ctx := context.Background()
	first, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, inquiryRequest(x, "busy-first"))
	if err != nil {
		t.Fatal(err)
	}
	run := x.begin(t, first.TaskID, "busy-first")
	second, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, inquiryRequest(x, "busy-second"))
	if err != nil || !second.TargetBusy {
		t.Fatalf("busy receipt=%+v %v", second, err)
	}

	replay, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, inquiryRequest(x, "busy-second"))
	if err != nil || replay.TaskID != second.TaskID || !replay.TargetBusy {
		t.Fatalf("busy replay=%+v %v", replay, err)
	}
	cancel := api.CancelTaskRequest{Meta: api.CommandMeta{IdempotencyKey: "timeout", ExpectedVersion: second.TaskVersion}, RequestedBy: x.f.ownerPrincipal, OnlyQueued: true}
	result, err := x.commands.CancelTask(ctx, x.f.ownerPrincipal, second.TaskID, cancel)
	if err != nil || result.Task.Status != domain.TaskStatusCanceled || result.Sequence != 0 {
		t.Fatalf("queued cancel=%+v %v", result, err)
	}
	active, _ := x.r.GetTask(ctx, first.TaskID)
	cancel.Meta.ExpectedVersion = active.Version
	before := nativeTaskCounts(t, x.r)
	_, err = x.commands.CancelTask(ctx, x.f.ownerPrincipal, first.TaskID, cancel)
	nativeTaskErrorCode(t, err, "CONFLICT")
	nativeTaskUnchanged(t, x.r, before)
	x.bound(t, run, "old-thread")
	if err = x.finish(run, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true, Result: "not interrupted", ProviderSessionID: "old-thread"}); err != nil {
		t.Fatal(err)
	}
	// A queued -> running race rejects the stale version and the queued-only
	// condition; the exact running version must also be rejected above.
	if _, err = x.commands.CancelTask(ctx, x.f.ownerPrincipal, first.TaskID, cancel); err == nil {
		t.Fatal("terminal cancel accepted")
	}
}

func TestInquiryFaultRollback(t *testing.T) {
	x := newSessionFixture(t)
	before := nativeTaskCounts(t, x.r)
	failure := errors.New("inquiry transaction fault")
	r := newRepository(x.r.db, Options{Now: func() time.Time { return repositoryTestTime }, FaultInjector: func(p FaultPoint) error {
		if p == FaultBeforeCommit {
			return failure
		}
		return nil
	}})
	_, err := nativeTaskCommand(t, r).CreateTask(context.Background(), x.f.ownerPrincipal, inquiryRequest(x, "rollback"))
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	nativeTaskUnchanged(t, x.r, before)
}

func TestInquiryUsesExistingManagedBindingWithoutSessionRow(t *testing.T) {
	x := newSessionFixture(t)
	ctx := context.Background()
	service, err := controlplane.NewExternalSessionService(x.r, nil, func() time.Time { return repositoryTestTime })
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = service.Bind(ctx, x.f.ownerPrincipal, domain.BindExternalSessionInput{AgentID: x.f.agentID, Mode: "managed", ManagedContextTaskID: x.source, ManagedBackendID: "local", AllowedPeerAgentIDs: []string{"pay"}})
	if err != nil {
		t.Fatal(err)
	}
	if externalCount(t, x.r, "agent_sessions") != 0 {
		t.Fatal("fixture must have no agent_sessions row")
	}
	current, err := x.r.ReadAgentSession(ctx, x.f.agentID, "local")
	if err != nil || current.Version != 0 || current.ThreadID != "old-thread" {
		t.Fatalf("fallback=%+v %v", current, err)
	}
	created, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, inquiryRequest(x, "managed-bootstrap"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := x.r.GetSessionBinding(ctx, created.TaskID, x.f.agentID, "local")
	if err != nil || b.ProviderSessionID != current.ThreadID {
		t.Fatalf("inquiry binding=%+v %v", b, err)
	}
	run := x.begin(t, created.TaskID, "managed-bootstrap")
	x.bound(t, run, current.ThreadID)
	if err = x.finish(run, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true, Result: "existing managed context", ProviderSessionID: current.ThreadID}); err != nil {
		t.Fatal(err)
	}
	if externalCount(t, x.r, "agent_sessions") != 0 {
		t.Fatal("ask inserted authoritative session row")
	}
}

func TestInquiryQueuedToStartingRaceDoesNotCancelRun(t *testing.T) {
	x := newSessionFixture(t)
	ctx := context.Background()
	queued, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, inquiryRequest(x, "cancel-race"))
	if err != nil {
		t.Fatal(err)
	}
	run := x.begin(t, queued.TaskID, "cancel-race")
	before := nativeTaskCounts(t, x.r)
	_, err = x.commands.CancelTask(ctx, x.f.ownerPrincipal, queued.TaskID, api.CancelTaskRequest{Meta: api.CommandMeta{IdempotencyKey: "observed-queued", ExpectedVersion: queued.TaskVersion}, RequestedBy: x.f.ownerPrincipal, OnlyQueued: true})
	nativeTaskErrorCode(t, err, "CONFLICT")
	nativeTaskUnchanged(t, x.r, before)
	x.bound(t, run, "old-thread")
	if err = x.finish(run, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true, Result: "finished after waiter timed out", ProviderSessionID: "old-thread"}); err != nil {
		t.Fatal(err)
	}
}
