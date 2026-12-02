package sqlite

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/api/workerapi"
	workerclient "openagentx/internal/client/worker"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func TestHandoffWorkerReadsCommittedSessionAtFinishAndRegistration(t *testing.T) {
	ctx := context.Background()
	x := newSessionFixture(t)
	if _, err := x.r.ReleaseWorkerLease(ctx, x.guard, journalEvent("event-release-first", "worker.released", x.f.agentPrincipal, x.f.organizationID)); err != nil {
		t.Fatal(err)
	}
	svc, err := controlplane.NewWorkerService(x.r, nil, controlplane.WorkerServiceOptions{Now: func() time.Time { return repositoryTestTime }})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := workerapi.NewHandler(svc, workerapi.StaticPrincipal(x.f.agentPrincipal))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client, err := workerclient.NewHTTPWorkerClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	register := func(id string) *api.WorkerSession {
		reg, err := client.RegisterWorker(ctx, api.RegisterRequest{ContractVersion: api.ContractVersion, AgentID: x.f.agentID, WorkerInstanceID: id, Transport: domain.WorkerTransportUnix, Capabilities: []string{"coding"}, Backends: []openruntime.BackendRegistration{{BackendID: "local", Descriptor: x.descriptor, Health: openruntime.BackendHealthy, Network: domain.NetworkPolicy{Mode: domain.NetworkInherit}}}})
		if err != nil {
			t.Fatal(err)
		}
		return reg
	}
	reg := register("worker-publication")
	x.worker = &reg.Worker
	x.guard.WorkerInstanceID = reg.Worker.ID
	x.guard.Generation = reg.Worker.Generation
	x.guard.SessionTokenDigest = fmt.Sprintf("%x", sha256.Sum256([]byte(reg.SessionToken)))
	x.guard.FencingToken = reg.Worker.FencingToken
	if err = client.Heartbeat(ctx, api.HeartbeatRequest{WorkerInstanceID: reg.Worker.ID, Generation: reg.Worker.Generation, FencingToken: reg.Worker.FencingToken, Status: domain.WorkerStatusOnline, BackendHealth: map[string]openruntime.BackendHealth{"local": openruntime.BackendHealthy}}); err != nil {
		t.Fatal(err)
	}
	binding, err := x.r.GetNetworkBinding(ctx, x.f.agentID, "local")
	if err != nil {
		t.Fatal(err)
	}
	applyMessageWorkerNetwork(t, x.r, x.f, x.worker, x.guard, "publication", binding.Version)
	task, err := x.commands.CreateTask(ctx, x.f.ownerPrincipal, x.request("publish"))
	if err != nil {
		t.Fatal(err)
	}
	run := x.begin(t, task.TaskID, "published")
	x.bound(t, run, "new-thread")
	receipt, err := client.FinishRunWithSession(ctx, run.ID, api.FinishRunRequest{
		WorkerInstanceID: reg.Worker.ID, Generation: reg.Worker.Generation, FencingToken: reg.Worker.FencingToken, ExpectedRunVersion: 1, ExpectedTaskVersion: 2,
		Result: openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true, Result: "confirmed", ProviderSessionID: "new-thread"},
	})
	if err != nil || receipt == nil || receipt.ThreadID != "new-thread" || receipt.Version != 1 || receipt.ContextTaskID != task.TaskID || receipt.PendingTaskID != "" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if _, err = x.r.ReleaseWorkerLease(ctx, x.guard, journalEvent("event-release-publication", "worker.released", x.f.agentPrincipal, x.f.organizationID)); err != nil {
		t.Fatal(err)
	}
	next := register("worker-restored")
	if len(next.PublishedSessions) != 1 || next.PublishedSessions[0] != *receipt {
		t.Fatalf("restored publication=%+v", next.PublishedSessions)
	}
}
