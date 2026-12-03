package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"openagentx/internal/network/secretstore"
	openruntime "openagentx/internal/runtime"
)

// Integration of the authoritative workflow, release, generation/CAS guards and
// rollback. Actual Worker/network probing is exercised by the isolated E2E.
func TestInheritRevalidationFencingCASAuditAndRollback(t *testing.T) {
	ctx := context.Background()
	fail := false
	repo, _ := openTestRepository(t, func(p FaultPoint) error {
		if fail && p == FaultBeforeCommit {
			return errors.New("commit fault")
		}
		return nil
	})
	f := seedRepository(t, repo)
	desc := messageDescriptor(openruntime.SteerQueued)
	desc.NetworkModes = []string{"inherit"}
	desc.RuntimeIdentity = domain.RuntimeIdentity{AdapterID: desc.AdapterID, AdapterVersion: desc.Version}
	old, oldGuard := registerModeWorker(t, repo, f, desc)
	secrets, err := secretstore.Open(filepath.Join(t.TempDir(), "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := controlplane.NewNetworkWorkflowService(repo, secrets, nil, func() time.Time { return repositoryTestTime })
	if err != nil {
		t.Fatal(err)
	}
	tested, err := workflow.StartModeTest(ctx, f.ownerPrincipal, api.TestNetworkModeRequest{Meta: api.CommandMeta{IdempotencyKey: "inherit-test"}, AgentID: f.agentID, BackendID: "local", Mode: domain.NetworkInherit, WorkerInstanceID: old.ID, Generation: old.Generation})
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		TestID string `json:"test_id"`
	}
	if err = json.Unmarshal(tested, &receipt); err != nil {
		t.Fatal(err)
	}
	work := pullNetworkWork(t, workflow, oldGuard)
	ackNetworkWork(t, workflow, oldGuard, work.Work.ID, api.NetworkWorkAckRequest{State: "succeeded", ProbeResults: successfulProbeResults()})
	_, err = workflow.PublishMode(ctx, f.ownerPrincipal, api.PublishNetworkModeRequest{Meta: api.CommandMeta{IdempotencyKey: "inherit-publish"}, TestID: receipt.TestID, WorkerInstanceID: old.ID, Generation: old.Generation})
	if err != nil {
		t.Fatal(err)
	}
	work = pullNetworkWork(t, workflow, oldGuard)
	policy := policyForWork(work.Work)
	policy.InheritEvidence = strings.Repeat("a", 64)
	ackNetworkWork(t, workflow, oldGuard, work.Work.ID, api.NetworkWorkAckRequest{State: "succeeded", Policy: &policy})
	_, err = repo.ReleaseWorkerLease(ctx, oldGuard, journalEvent("inherit-release", "worker.released", f.agentPrincipal, f.organizationID))
	if err != nil {
		t.Fatal(err)
	}
	next, bindings, err := repo.RegisterWorker(ctx, domain.WorkerRegistration{WorkerInstanceID: "worker-inherit-next", AgentID: f.agentID, PrincipalID: f.agentPrincipal, Transport: domain.WorkerTransportUnix, SessionTokenDigest: "new-token", TokenExpiresAt: repositoryTestTime.Add(time.Hour), LeaseUntil: repositoryTestTime.Add(time.Hour)}, []openruntime.BackendRegistration{{BackendID: "local", Descriptor: desc, Health: openruntime.BackendHealthy, Network: domain.NetworkPolicy{Mode: domain.NetworkInherit}}}, journalEvent("inherit-register", "worker.registered", f.agentPrincipal, f.organizationID))
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings[0].InheritPolicy == nil {
		t.Fatal("released predecessor did not offer verifiable policy")
	}
	listed, err := repo.ListWorkerBackends(ctx, next.ID)
	if err != nil || len(listed) != 1 || listed[0].Health != openruntime.BackendUnavailable {
		t.Fatal("new generation became schedulable before revalidation")
	}
	guard := domain.WorkerWriteGuard{WorkerInstanceID: next.ID, AgentID: f.agentID, PrincipalID: f.agentPrincipal, SessionTokenDigest: "new-token", Generation: next.Generation, FencingToken: next.FencingToken, CheckedAt: repositoryTestTime}
	app := domain.NetworkBindingApplication{BackendID: "local", BindingRevision: 1, State: "applied", Policy: &policy, SourceWorkerID: old.ID, SourceGeneration: old.Generation, Event: journalEvent("inherit-applied", "network_binding.inherit_revalidated.applied", f.agentPrincipal, f.organizationID)}
	beat := func(g domain.WorkerWriteGuard, a domain.NetworkBindingApplication) error {
		_, e := repo.HeartbeatWorker(ctx, g, domain.WorkerStatusOnline, map[string]openruntime.BackendHealth{"local": openruntime.BackendHealthy}, repositoryTestTime.Add(time.Hour), repositoryTestTime.Add(time.Hour), []domain.NetworkBindingApplication{a}, journalEvent("inherit-beat", "worker.heartbeat", f.agentPrincipal, f.organizationID))
		return e
	}
	if err = beat(oldGuard, app); !errors.Is(err, domain.ErrFencingRejected) {
		t.Fatalf("released Worker not fenced: %v", err)
	}
	bad := guard
	bad.FencingToken++
	if err = beat(bad, app); !errors.Is(err, domain.ErrFencingRejected) {
		t.Fatalf("wrong fence accepted: %v", err)
	}
	wrong := app
	wrong.Policy = new(domain.NetworkPolicy)
	*wrong.Policy = policy
	wrong.Policy.InheritEvidence = strings.Repeat("b", 64)
	if err = beat(guard, wrong); !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatalf("changed evidence accepted: %v", err)
	}
	fail = true
	if err = beat(guard, app); err == nil {
		t.Fatal("fault committed")
	}
	fail = false
	current, err := repo.GetNetworkBinding(ctx, f.agentID, "local")
	if err != nil || current.AppliedWorkerID != old.ID {
		t.Fatal("rollback changed binding")
	}
	var count int
	if err = repo.db.QueryRow(`SELECT COUNT(*) FROM event_journal WHERE event_id='inherit-applied'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("rollback leaked audit")
	}
	if err = beat(guard, app); err != nil {
		t.Fatal(err)
	}
	current, err = repo.GetNetworkBinding(ctx, f.agentID, "local")
	if err != nil || current.AppliedWorkerID != next.ID || current.AppliedGeneration != next.Generation {
		t.Fatal("current generation not applied")
	}
	listed, err = repo.ListWorkerBackends(ctx, next.ID)
	if err != nil || len(listed) != 1 || listed[0].Health != openruntime.BackendHealthy {
		t.Fatal("validated generation remained unschedulable")
	}
	if err = repo.db.QueryRow(`SELECT COUNT(*) FROM event_journal WHERE event_id='inherit-applied'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("audit not committed")
	}
	// Idempotent receipt does not duplicate network transition; heartbeat has a
	// new event identity, as the real service does on every authenticated call.
	app.Event = journalEvent("inherit-duplicate", "network_binding.inherit_revalidated.applied", f.agentPrincipal, f.organizationID)
	_, err = repo.HeartbeatWorker(ctx, guard, domain.WorkerStatusOnline, nil, repositoryTestTime.Add(time.Hour), repositoryTestTime.Add(time.Hour), []domain.NetworkBindingApplication{app}, journalEvent("inherit-beat-duplicate", "worker.heartbeat", f.agentPrincipal, f.organizationID))
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.db.QueryRow(`SELECT COUNT(*) FROM event_journal WHERE event_type='network_binding.inherit_revalidated.applied'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("receipt replay duplicated transition")
	}
	// A newer desired binding wins even over a previously successful receipt.
	newTest, err := workflow.StartModeTest(ctx, f.ownerPrincipal, api.TestNetworkModeRequest{Meta: api.CommandMeta{IdempotencyKey: "rebind-test", ExpectedVersion: 1}, AgentID: f.agentID, BackendID: "local", Mode: domain.NetworkInherit, WorkerInstanceID: next.ID, Generation: next.Generation})
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(newTest, &receipt); err != nil {
		t.Fatal(err)
	}
	work = pullNetworkWork(t, workflow, guard)
	ackNetworkWork(t, workflow, guard, work.Work.ID, api.NetworkWorkAckRequest{State: "succeeded", ProbeResults: successfulProbeResults()})
	_, err = workflow.PublishMode(ctx, f.ownerPrincipal, api.PublishNetworkModeRequest{Meta: api.CommandMeta{IdempotencyKey: "rebind", ExpectedVersion: 1}, TestID: receipt.TestID, WorkerInstanceID: next.ID, Generation: next.Generation})
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.HeartbeatWorker(ctx, guard, domain.WorkerStatusOnline, nil, repositoryTestTime.Add(time.Hour), repositoryTestTime.Add(time.Hour), []domain.NetworkBindingApplication{app}, journalEvent("inherit-beat-stale-rebind", "worker.heartbeat", f.agentPrincipal, f.organizationID))
	if err != nil {
		t.Fatal(err)
	}
	current, err = repo.GetNetworkBinding(ctx, f.agentID, "local")
	if err != nil || current.Version != 2 || current.DesiredStatus != "pending" {
		t.Fatal("delayed acknowledgement overrode owner rebind")
	}
	listed, err = repo.ListWorkerBackends(ctx, next.ID)
	if err != nil || len(listed) != 1 || listed[0].Health != openruntime.BackendUnavailable {
		t.Fatal("pending rebind was schedulable")
	}
}
