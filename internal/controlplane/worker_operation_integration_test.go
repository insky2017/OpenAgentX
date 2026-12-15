package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/api/workerapi"
	workerclient "openagentx/internal/client/worker"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

// The peer accepted a complete POST but disconnected before executing it.
// Only a matching negative seal can authorize a fresh heartbeat after an EOF.
func TestWorkerSealedHeartbeatAllowsReconnection(t *testing.T) {
	e := newWorkerTestEnvironment(t, nil)
	h, err := workerapi.NewHandler(e.service, workerapi.StaticPrincipal(e.workerID))
	if err != nil {
		t.Fatal(err)
	}
	var requests, lookups atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/operations/resolve") {
			lookups.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") && requests.Add(1) == 1 {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Error(err)
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	c, err := workerclient.NewHTTPWorkerClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := c.RegisterWorker(ctx, api.RegisterRequest{ContractVersion: api.ContractVersion, AgentID: e.agentID, WorkerInstanceID: "heartbeat-worker", Transport: domain.WorkerTransportUnix, Capabilities: []string{"coding"}, Backends: []openruntime.BackendRegistration{e.backend}})
	if err != nil {
		t.Fatal(err)
	}
	w := s.Worker
	req := api.HeartbeatRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken, Status: domain.WorkerStatusOnline, BackendHealth: map[string]openruntime.BackendHealth{"local": openruntime.BackendHealthy}}
	if err := c.Heartbeat(ctx, req); !workerclient.CanReconnect(err) || requests.Load() != 1 || lookups.Load() != 1 {
		t.Fatalf("expected an authoritative negative receipt without replay: %v", err)
	}
	if err := c.Heartbeat(ctx, req); err != nil || requests.Load() != 2 || lookups.Load() != 1 {
		t.Fatalf("new heartbeat ordinal failed: %v", err)
	}
}

// A real HTTP write reaches SQLite and commits, then loses its entire reply.
// Receipt lookups (and registration) still use the real handler.
func TestWorkerLostWriteResponsesAcrossAllLanes(t *testing.T) {
	e := newWorkerTestEnvironment(t, nil)
	h, err := workerapi.NewHandler(e.service, workerapi.StaticPrincipal(e.workerID))
	if err != nil {
		t.Fatal(err)
	}
	var writes, lookups atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/operations/resolve") {
			lookups.Add(1)
			h.ServeHTTP(w, r)
			return
		}
		if r.Header.Get(api.WorkerOperationHeader) == "" {
			h.ServeHTTP(w, r)
			return
		}
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		if out.Code < 200 || out.Code >= 300 {
			t.Errorf("unexpected original %s status %d", r.URL.Path, out.Code)
			w.WriteHeader(out.Code)
			io.Copy(w, out.Body)
			return
		}
		writes.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	defer server.Close()
	c, err := workerclient.NewHTTPWorkerClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := c.RegisterWorker(ctx, api.RegisterRequest{ContractVersion: api.ContractVersion, AgentID: e.agentID, WorkerInstanceID: "receipt-worker", Transport: domain.WorkerTransportUnix, Capabilities: []string{"coding"}, Backends: []openruntime.BackendRegistration{e.backend}})
	if err != nil {
		t.Fatal(err)
	}
	w := s.Worker
	if err = c.Heartbeat(ctx, api.HeartbeatRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken, Status: domain.WorkerStatusOnline, BackendHealth: map[string]openruntime.BackendHealth{"local": openruntime.BackendHealthy}}); err != nil {
		t.Fatal(err)
	}
	_, err = e.workflow.StartModeTest(ctx, e.ownerID, api.TestNetworkModeRequest{Meta: api.CommandMeta{IdempotencyKey: "network-test"}, AgentID: e.agentID, BackendID: "local", Mode: domain.NetworkInherit, WorkerInstanceID: w.ID, Generation: w.Generation})
	if err != nil {
		t.Fatal(err)
	}
	pull := api.NetworkWorkPullRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken}
	test, err := c.PullNetworkWork(ctx, pull)
	if err != nil || test == nil || test.Work.Kind != domain.NetworkWorkTest {
		t.Fatalf("test claim: %v", err)
	}
	ack := api.NetworkWorkAckRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken, State: "succeeded", ProbeResults: successfulWorkerTestInheritProbes()}
	if err = c.AcknowledgeNetworkWork(ctx, test.Work.ID, ack); err != nil {
		t.Fatal(err)
	}
	if _, err = e.workflow.PublishMode(ctx, e.ownerID, api.PublishNetworkModeRequest{Meta: api.CommandMeta{IdempotencyKey: "network-publish"}, TestID: test.Work.ID, WorkerInstanceID: w.ID, Generation: w.Generation}); err != nil {
		t.Fatal(err)
	}
	apply, err := c.PullNetworkWork(ctx, pull)
	if err != nil || apply == nil || apply.Work.Kind != domain.NetworkWorkApply {
		t.Fatalf("apply claim: %v", err)
	}
	a := apply.Work
	ack.ProbeResults = nil
	ack.Policy = &domain.NetworkPolicy{Mode: a.Mode, PolicyVersion: a.PolicyVersion, BindingRevision: a.BindingRevision, ManifestDigest: a.ManifestDigest, RuntimeIdentity: a.RuntimeIdentity}
	if err = c.AcknowledgeNetworkWork(ctx, a.ID, ack); err != nil {
		t.Fatal(err)
	}

	cmd := createWorkerCommand(t, newWorkerAdminTestService(t, e, e.broker), e, s, "receipt")
	claim, err := c.ClaimWorkerCommand(ctx, controlClaimRequest(s, 0))
	if err != nil || claim == nil || claim.ID != cmd.ID || claim.Attempts != 1 {
		t.Fatalf("command: %v", err)
	}
	if err = c.AcknowledgeWorkerCommand(ctx, cmd.ID, api.ControlAckRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken, State: domain.WorkerCommandApplied}); err != nil {
		t.Fatal(err)
	}

	task := e.createTask(t, "receipt")
	item, err := c.ClaimMailbox(ctx, claimRequest(s, 1))
	if err != nil || item == nil || item.ID != task.MailboxItem.ID {
		t.Fatalf("mailbox: %v", err)
	}
	start, err := c.BeginAttempt(ctx, item.ID, api.BeginAttemptRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken, AgentID: e.agentID, ExpectedItemState: domain.MailboxStateClaimed})
	if err != nil {
		t.Fatal(err)
	}
	turn := start.Turn
	if turn.Execution.Spec.Model != "model-1" || turn.Task.ID != task.Task.ID || len(turn.Messages) != 1 || turn.Messages[0].Content != turn.Task.Content {
		t.Fatal("frozen input changed")
	}
	id := turn.RunAttempt.ID
	if err = c.AppendRunEvents(ctx, id, api.EventBatch{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken, ExpectedRunVersion: 1, Events: []openruntime.RuntimeEvent{{Type: "turn.output", Payload: json.RawMessage(`{"text":"working"}`), OccurredAt: e.clock.Now()}}}); err != nil {
		t.Fatal(err)
	}
	_, err = e.repository.CreateMessage(ctx, turn.Task.Version, &domain.Message{ID: "follow-message", TaskID: task.Task.ID, SenderPrincipalID: e.ownerID, Kind: domain.MessageKindSupplement, Content: "follow"}, &domain.MailboxItem{ID: "follow-item", Lane: domain.MailboxLaneControl, TargetRunID: id, ExpectedRunVersion: 1}, &domain.JournalEvent{ID: "follow-event", OrganizationID: e.orgID, EventType: "message.created", ActorPrincipalID: e.ownerID, Payload: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	ctrl, err := c.ClaimMailbox(ctx, claimRequest(s, 0))
	if err != nil || ctrl == nil || ctrl.ID != "follow-item" {
		t.Fatalf("message: %v", err)
	}
	if err = c.AcceptMailboxItem(ctx, ctrl.ID, api.AcceptRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken, ExpectedItemState: domain.MailboxStateClaimed, Outcome: domain.MailboxStateAccepted}); err != nil {
		t.Fatal(err)
	}
	if err = c.FinishRun(ctx, id, api.FinishRunRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken, ExpectedTaskVersion: 3, ExpectedRunVersion: 1, Result: openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, Result: "delivered", SideEffectsKnown: true}}); err != nil {
		t.Fatal(err)
	}
	runs, err := e.repository.ListRunAttemptsForTask(ctx, task.Task.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].ID != id || runs[0].Status != domain.RunAttemptSucceeded {
		t.Fatal("expected one settled Run")
	}
	events, err := e.repository.ListTaskJournalBefore(ctx, task.Task.ID, 1<<62, 60)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, event := range events {
		seen[event.EventType]++
	}
	if seen["run_attempt.started"] != 1 || seen["runtime.turn.output"] != 1 || writes.Load() != 13 || lookups.Load() != 13 {
		t.Fatalf("journal=%v writes=%d resolutions=%d", seen, writes.Load(), lookups.Load())
	}
	t.Logf("instance=%s G%d writes=%d receipts=%d runs=1 outputs=1", w.ID, w.Generation, writes.Load(), lookups.Load())
}

func TestWorkerOperationSealFencesLateWrite(t *testing.T) {
	e := newWorkerTestEnvironment(t, nil)
	s := e.register(t, "sealed-worker")
	e.heartbeat(t, s)
	w := s.Worker
	req := api.ResolveOperationRequest{NetworkBindingPullRequest: api.NetworkBindingPullRequest{WorkerInstanceID: w.ID, Generation: w.Generation, FencingToken: w.FencingToken}, Operation: domain.WorkerOperation{Kind: domain.OpMailboxClaim, Ordinal: 1, Digest: strings.Repeat("a", 64)}}
	ctx := context.Background()
	resolve := func() (*api.ResolveOperationResponse, error) {
		return e.service.ResolveOperation(ctx, e.workerID, s.SessionToken, req)
	}
	if got, err := resolve(); err != nil || got.Receipt.State != domain.OpUnknown {
		t.Fatalf("no read proof: %v", err)
	}
	req.Seal = true
	if _, err := e.service.ResolveOperation(ctx, e.workerID, "invalid-token", req); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatal("accepted foreign credential")
	}
	req.FencingToken++
	if _, err := resolve(); !errors.Is(err, domain.ErrFencingRejected) {
		t.Fatal("accepted mismatch")
	}
	req.FencingToken--
	for i := 0; i < 2; i++ {
		if got, err := resolve(); err != nil || got.Receipt.State != domain.OpNotCommitted {
			t.Fatalf("seal: %v", err)
		}
	}
	task := e.createTask(t, "late")
	claim := func() (*domain.MailboxItem, error) {
		return e.service.ClaimMailbox(api.WithWorkerOperation(ctx, req.Operation), e.workerID, s.SessionToken, claimRequest(s, 1))
	}
	if _, err := claim(); !errors.Is(err, domain.ErrWorkerOperationRecorded) {
		t.Fatalf("late write: %v", err)
	}
	req.Operation.Digest = strings.Repeat("b", 64)
	if _, err := resolve(); err == nil {
		t.Fatal("digest collision accepted")
	}
	req.Operation.Ordinal++
	if item, err := claim(); err != nil || item.ID != task.MailboxItem.ID {
		t.Fatalf("fresh claim: %v", err)
	}
	if got, err := resolve(); err != nil || got.Receipt.State != domain.OpCommitted || got.Mailbox.Attempts != 1 {
		t.Fatalf("receipt: %v", err)
	}
	req.Operation.Ordinal--
	if _, err := resolve(); !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatalf("receipt floor: %v", err)
	}
	e.clock.Advance(2 * time.Minute)
	if _, err := resolve(); !errors.Is(err, domain.ErrLeaseExpired) {
		t.Fatalf("obsolete Worker: %v", err)
	}
}
