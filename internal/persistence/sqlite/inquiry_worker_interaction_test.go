package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/api/workerapi"
	workerclient "openagentx/internal/client/worker"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"openagentx/internal/network/secretstore"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/runtime/fake"
	"openagentx/internal/worker"
)

func TestInquiryAdmissionUsesClockAfterWriterLock(t *testing.T) {
	x := newSessionFixture(t)
	before := nativeTaskCounts(t, x.r)
	var current atomic.Int64
	current.Store(repositoryTestTime.UnixNano())
	r := newRepository(x.r.db, Options{Now: func() time.Time { return time.Unix(0, current.Load()).UTC() }})
	service := nativeTaskCommand(t, r)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lock, err := r.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	r.readers = x.r.readers
	beforeWait := r.db.Stats().WaitCount
	done := make(chan error, 1)
	go func() {
		_, err := service.CreateTask(ctx, x.f.ownerPrincipal, inquiryRequest(x, "locked-inquiry"))
		done <- err
	}()
	for r.db.Stats().WaitCount == beforeWait {
		select {
		case <-ctx.Done():
			t.Fatal("no blocked admission")
		case <-time.After(time.Millisecond):
		}
	}
	current.Store(x.worker.LeaseUntil.Add(time.Second).UnixNano())
	if err = lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	err = <-done
	nativeTaskErrorCode(t, err, "CONFLICT")
	nativeTaskUnchanged(t, r, before)
}

func TestInquiryBeginRequiresPinnedBackendAndThread(t *testing.T) {
	x := newSessionFixture(t)
	ctx := context.Background()
	created, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, inquiryRequest(x, "pinned"))
	if err != nil {
		t.Fatal(err)
	}
	task, err := x.r.GetTask(ctx, created.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	backends, err := x.r.ListWorkerBackends(ctx, x.worker.ID)
	if err != nil || len(backends) != 1 {
		t.Fatal("missing test backend", err)
	}
	planner := controlplane.M1TurnPlanner{Bindings: x.r}
	plan, err := planner.Plan(ctx, *task, nil, backends)
	if err != nil || plan.SessionBinding == nil {
		t.Fatal("expected resident resume", err)
	}
	alternative := backends[0]
	alternative.BackendID = "standby"
	backends[0].Health = openruntime.BackendUnavailable
	fallback, err := planner.Plan(ctx, *task, nil, append(backends, alternative))
	if err != nil || fallback.Execution.Spec.BackendID != "standby" || fallback.SessionBinding != nil {
		t.Fatal("missing ordinary new-session fallback", err)
	}
	item, err := x.r.TryClaimMailbox(ctx, x.guard, 1, x.guard.CheckedAt.Add(time.Hour), journalEvent("pinned-claim", "mailbox.claimed", x.f.agentPrincipal, x.f.organizationID))
	if err != nil || item == nil {
		t.Fatal("claim", err)
	}
	before := nativeTaskCounts(t, x.r)
	for _, name := range []string{"fallback", "new_mode", "wrong_thread", "wrong_backend"} {
		t.Run(name, func(t *testing.T) {
			exec := plan.Execution
			binding := *plan.SessionBinding
			planned := &binding
			switch name {
			case "fallback":
				exec = fallback.Execution
				planned = nil
			case "new_mode":
				exec.Spec.Session.Mode = domain.SessionModeNew
			case "wrong_thread":
				binding.ProviderSessionID = "another-thread"
			case "wrong_backend":
				binding.BackendID = "standby"
			}
			resolved, _ := json.Marshal(exec)
			run := &domain.RunAttempt{ID: "run-pinned", TaskID: task.ID, AgentID: x.f.agentID, Version: 1, Status: domain.RunAttemptStarting,
				WorkerInstanceID: x.worker.ID, FencingToken: x.worker.FencingToken, LeaseUntil: x.guard.CheckedAt.Add(time.Hour), ExecutionSpecVersion: 1,
				RequestedExecutionJSON: "{}", ResolvedExecutionJSON: string(resolved), AdapterID: x.descriptor.AdapterID, BackendID: exec.Spec.BackendID, Model: exec.Spec.Model, ReasoningMode: exec.Spec.Reasoning.Mode}
			if name == "fallback" {
				// Isolate the final admission guard from the independently guarded
				// network policy on the simulated standby backend.
				tx, err := x.r.begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if err = validateSessionRunAdmissionTx(ctx, tx, task, run, planned); !errors.Is(err, domain.ErrUnsupportedCapability) {
					t.Fatalf("fallback=%v", err)
				}
				return
			}
			_, _, err := x.r.BeginClaimedRunAttempt(ctx, x.guard, item.ID, task.Version, run, planned, "", nil, nil, nil, nil)
			if !errors.Is(err, domain.ErrUnsupportedCapability) {
				t.Fatalf("invalid plan accepted or wrong guard: %v", err)
			}
		})
	}
	nativeTaskUnchanged(t, x.r, before)
	if _, err = x.r.GetRunAttempt(ctx, "run-pinned"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unexpected persisted attempt: %v", err)
	}
}

type inquiryFinishClient struct {
	*workerclient.UnixHTTPWorkerClient
	finished chan struct{}
}

func (c *inquiryFinishClient) FinishRun(ctx context.Context, id string, req api.FinishRunRequest) error {
	if err := c.UnixHTTPWorkerClient.FinishRun(ctx, id, req); err != nil {
		return err
	}
	c.finished <- struct{}{}
	return nil
}

func TestInquiryClaimedTimeoutLeavesResidentWorkerAcceptingWork(t *testing.T) {
	r, f, _ := externalFixture(t)
	clock := func() time.Time { return repositoryTestTime }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	secrets, err := secretstore.Open(filepath.Join(t.TempDir(), "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := controlplane.NewNetworkWorkflowService(r, secrets, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	tested, applied := make(chan struct{}, 1), make(chan struct{}, 1)
	svc, err := controlplane.NewWorkerService(r, nil, controlplane.WorkerServiceOptions{Now: clock, NetworkWorkflow: workflow})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := workerapi.NewHandler(svc, workerapi.StaticPrincipal(f.agentPrincipal))
	if err != nil {
		t.Fatal(err)
	}
	reg := make(chan api.WorkerSession, 1)
	polling := make(chan struct{}, 1)
	held := make(chan string, 1)
	setup, deliver := make(chan struct{}), make(chan struct{})
	finished := make(chan struct{}, 3)
	var disposed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		path := q.URL.Path
		if strings.HasSuffix(path, "/mailbox/claim") {
			select {
			case polling <- struct{}{}:
			default:
			}
			select {
			case <-setup:
			case <-q.Context().Done():
				return
			}
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, q)
		if strings.HasPrefix(path, "/api/v1/network-work/") && strings.HasSuffix(path, "/ack") && out.Code/100 == 2 {
			if strings.Contains(path, "/network-mode-apply-") {
				applied <- struct{}{}
			} else {
				tested <- struct{}{}
			}
		}
		if path == api.WorkerRegisterPath {
			var s api.WorkerSession
			if err := json.Unmarshal(out.Body.Bytes(), &s); err != nil {
				t.Error(err)
				return
			}
			reg <- s
		}
		if strings.HasSuffix(path, "/mailbox/claim") && out.Code == 200 {
			var response api.ClaimResponse
			if err := json.Unmarshal(out.Body.Bytes(), &response); err != nil {
				t.Error(err)
				return
			}
			if response.Item != nil {
				task, err := r.GetTask(q.Context(), response.Item.TaskID)
				if err != nil {
					t.Error(err)
					return
				}
				if task.IdempotencyKey == "held" {
					held <- response.Item.ID
					select {
					case <-deliver:
					case <-q.Context().Done():
						return
					}
				}
			}
		}
		if strings.HasSuffix(path, "/begin-attempt") && out.Code == http.StatusConflict {
			var failure api.ErrorResponse
			if json.Unmarshal(out.Body.Bytes(), &failure) == nil && failure.Code == api.ErrorQueuedClaimCanceled {
				disposed.Add(1)
			}
		}
		w.WriteHeader(out.Code)
		w.Write(out.Body.Bytes())
	}))
	defer server.Close()
	client, err := workerclient.NewHTTPWorkerClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	d := messageDescriptor(openruntime.SteerNative)
	d.AdapterID = "fixture"
	d.RuntimeIdentity.AdapterID = d.AdapterID
	d.SessionModes = []domain.SessionMode{domain.SessionModeNew, domain.SessionModeResume}
	adapter, err := fake.NewAutoAdapter(d, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true, Result: "confirmed", ProviderSessionID: "anchor", SideEffectsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := worker.NewBackendPool([]worker.RuntimeBackend{{ID: "local", Adapter: adapter}})
	if err != nil {
		t.Fatal(err)
	}
	runner, err := worker.NewRunner(worker.Config{AgentID: f.agentID, WorkerInstanceID: "resident-inquiry-worker", MailboxWait: time.Second, HeartbeatInterval: time.Second}, &inquiryFinishClient{client, finished}, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	done := make(chan error, 1)
	go func() { done <- runner.Run(workerCtx) }()
	wait := func(ch <-chan struct{}, label string) {
		t.Helper()
		select {
		case <-ch:
		case err := <-done:
			t.Fatalf("Worker exited before %s: %v", label, err)
		case <-ctx.Done():
			t.Fatalf("timeout waiting for %s", label)
		}
	}
	var s api.WorkerSession
	select {
	case s = <-reg:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal("registration timeout")
	}
	wait(polling, "initial heartbeat")
	// Have the resident Worker process both network jobs. A server-only
	// receipt cannot open its local admission gate.
	result, err := workflow.StartModeTest(ctx, f.ownerPrincipal, api.TestNetworkModeRequest{
		Meta: api.CommandMeta{IdempotencyKey: "test-inquiry"}, AgentID: f.agentID, BackendID: "local", Mode: domain.NetworkInherit, WorkerInstanceID: s.Worker.ID, Generation: s.Worker.Generation,
	})
	var test struct {
		TestID string `json:"test_id"`
	}
	if err != nil || json.Unmarshal(result, &test) != nil || test.TestID == "" {
		t.Fatalf("start network test: %v", err)
	}
	wait(tested, "network test")
	if _, err = workflow.PublishMode(ctx, f.ownerPrincipal, api.PublishNetworkModeRequest{
		Meta: api.CommandMeta{IdempotencyKey: "publish-inquiry"}, TestID: test.TestID, WorkerInstanceID: s.Worker.ID, Generation: s.Worker.Generation,
	}); err != nil {
		t.Fatal(err)
	}
	wait(applied, "network application")
	commands := nativeTaskCommand(t, r)
	warm := nativeTaskRequest(f, "warm", "anchor")
	warm.RuntimeSession.BackendID = "local"
	if _, err = commands.CreateTask(ctx, f.ownerPrincipal, warm); err != nil {
		t.Fatal(err)
	}
	close(setup)
	wait(finished, "bootstrap session finish")
	x := sessionFixture{r: r, f: f}
	// Prevent the first inquiry from reaching Begin before its real claim is
	// canceled. The ordinary task ledger, mailbox and transport are all real.
	first, err := commands.CreateTask(ctx, f.ownerPrincipal, inquiryRequest(x, "held"))
	if err != nil {
		t.Fatal(err)
	}
	var itemID string
	select {
	case itemID = <-held:
	case err := <-done:
		t.Fatal("Worker exited before committed claim", err)
	case <-ctx.Done():
		t.Fatal("timeout waiting for committed inquiry claim")
	}
	if _, err = commands.CancelTask(ctx, f.ownerPrincipal, first.TaskID, api.CancelTaskRequest{Meta: api.CommandMeta{IdempotencyKey: "timeout", ExpectedVersion: first.TaskVersion}, RequestedBy: f.ownerPrincipal, OnlyQueued: true}); err != nil {
		t.Fatal(err)
	}
	req := api.BeginAttemptRequest{WorkerInstanceID: s.Worker.ID, AgentID: f.agentID, Generation: s.Worker.Generation, FencingToken: s.Worker.FencingToken + 1, ExpectedItemState: domain.MailboxStateClaimed}
	if _, err = client.BeginAttempt(ctx, itemID, req); !errors.Is(err, domain.ErrFencingRejected) {
		t.Fatalf("incorrect fence received %v", err)
	}
	req.Generation++
	if _, err = client.BeginAttempt(ctx, itemID, req); !errors.Is(err, domain.ErrSessionGenerationConflict) {
		t.Fatalf("incorrect generation and fence received %v", err)
	}
	next, err := commands.CreateTask(ctx, f.ownerPrincipal, inquiryRequest(x, "next"))
	if err != nil {
		t.Fatal(err)
	}
	close(deliver)
	wait(finished, "next resident inquiry finish")
	stopWorker()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("Worker shutdown timeout")
	}
	canceled, err := r.GetTask(ctx, first.TaskID)
	if err != nil || canceled.Status != domain.TaskStatusCanceled {
		t.Fatal("cancellation not durable", err)
	}
	final, err := r.GetTask(ctx, next.TaskID)
	if err != nil || final.Status != domain.TaskStatusSucceeded {
		t.Fatal("next inquiry incomplete", err)
	}
	var runs int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM run_attempts WHERE task_id=?`, first.TaskID).Scan(&runs); err != nil || runs != 0 || disposed.Load() != 1 {
		t.Fatalf("canceled runs=%d precise dispositions=%d err=%v", runs, disposed.Load(), err)
	}
	t.Log("canceled_inquiry_runs=0 disposition=1 next_inquiry=succeeded worker_instance_unchanged=true")
}
