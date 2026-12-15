package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	f, desc, old, oldGuard, policy, workflow := prepareInheritSource(t, repo, true)
	_, err := repo.ReleaseWorkerLease(ctx, oldGuard, journalEvent("inherit-release", "worker.released", f.agentPrincipal, f.organizationID))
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
	var receipt struct {
		TestID string `json:"test_id"`
	}
	if err = json.Unmarshal(newTest, &receipt); err != nil {
		t.Fatal(err)
	}
	work := pullNetworkWork(t, workflow, guard)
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

func prepareInheritSource(t *testing.T, repo *Repository, local bool) (repositoryFixture, openruntime.AdapterDescriptor, *domain.WorkerInstance, domain.WorkerWriteGuard, domain.NetworkPolicy, *controlplane.NetworkWorkflowService) {
	t.Helper()
	ctx := context.Background()
	f := seedRepository(t, repo)
	desc := messageDescriptor(openruntime.SteerQueued)
	desc.AdapterID = "codex-app-server"
	desc.NetworkModes = []string{"inherit"}
	desc.RuntimeIdentity = domain.RuntimeIdentity{AdapterID: desc.AdapterID, AdapterVersion: desc.Version}
	old, oldGuard := registerModeWorkerWithOrigin(t, repo, f, desc, local)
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

	return f, desc, old, oldGuard, policy, workflow
}

func TestExpiredInheritRevalidation(t *testing.T) {
	for _, tc := range []string{"direct", "reaped", "no-policy", "unverified", "wrong-adapter", "changed-environment", "deadline", "stale-generation", "stale-binding", "owner-disabled", "failed-probe", "failed-apply", "rollback"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			fail := false
			repo, _ := openTestRepository(t, func(p FaultPoint) error {
				if fail && p == FaultBeforeCommit {
					return errors.New("injected failure")
				}
				return nil
			})
			f, desc, old, oldGuard, policy, _ := prepareInheritSource(t, repo, tc != "unverified")
			now := repositoryTestTime.Add(2 * time.Hour)
			repo.now = func() time.Time { return now }
			if tc == "reaped" {
				if err := repo.CreatePrincipal(ctx, &domain.Principal{ID: "daemon", Kind: domain.PrincipalSystem, DisplayName: "OpenAgentX daemon", Status: domain.IdentityActive}, journalEvent("daemon-created", "principal.created", f.ownerPrincipal, "")); err != nil {
					t.Fatal(err)
				}

				if err := repo.ReconcileExpired(ctx); err != nil {
					t.Fatal(err)
				}
			}
			allowed := map[string]bool{f.agentID + "/local": tc != "no-policy"}
			if tc == "wrong-adapter" {
				desc.Version = "0.0.2-different"
				desc.RuntimeIdentity.AdapterVersion = desc.Version
			}
			reg := domain.WorkerRegistration{WorkerInstanceID: "next", AgentID: f.agentID, PrincipalID: f.agentPrincipal, Transport: domain.WorkerTransportUnix, SessionTokenDigest: "next-digest", TokenExpiresAt: now.Add(time.Hour), LeaseUntil: now.Add(time.Hour), RecoverInherit: allowed}
			next, bindings, err := repo.RegisterWorker(ctx, reg, []openruntime.BackendRegistration{{BackendID: "local", Descriptor: desc, Health: openruntime.BackendHealthy, Network: domain.NetworkPolicy{Mode: domain.NetworkInherit}}}, journalEvent("register-next", "worker.registered", f.agentPrincipal, f.organizationID))
			if err != nil {
				t.Fatal(err)
			}
			if len(bindings) != 1 || bindings[0].InheritPolicy != nil {
				t.Fatal("registration leaked old proof")
			}
			guard := domain.WorkerWriteGuard{WorkerInstanceID: next.ID, AgentID: f.agentID, PrincipalID: f.agentPrincipal, SessionTokenDigest: reg.SessionTokenDigest, Generation: next.Generation, FencingToken: next.FencingToken, CheckedAt: now, RecoverInherit: allowed}
			count := 0
			beat := func(g domain.WorkerWriteGuard, apps ...domain.NetworkBindingApplication) error {
				count++
				_, err := repo.HeartbeatWorker(ctx, g, domain.WorkerStatusOnline, map[string]openruntime.BackendHealth{"local": openruntime.BackendHealthy}, now.Add(time.Hour), now.Add(time.Hour), apps, journalEvent(fmt.Sprintf("beat-%d", count), "worker.heartbeat", f.agentPrincipal, f.organizationID))
				return err
			}
			if err := beat(guard); err != nil {
				t.Fatal(err)
			}
			pull := func() []domain.NetworkBinding {
				t.Helper()
				offer, err := repo.ListWorkerNetworkBindings(ctx, guard)
				if err != nil {
					t.Fatal(err)
				}
				return offer
			}
			ready := func(code string) {
				t.Helper()
				backends, err := repo.ListWorkerBackends(ctx, next.ID)
				if err != nil {
					t.Fatal(err)
				}
				observed, err := repo.GetWorkerInstance(ctx, next.ID)
				if err != nil {
					t.Fatal(err)
				}
				state := api.ProjectAgentReadiness(f.agentID, observed, nil, backends, now)
				if state.Ready != (code == "READY") || state.ReasonCode != code {
					t.Fatalf("readiness=%+v want %s", state, code)
				}
			}
			offers := pull()
			switch tc {
			case "no-policy", "unverified", "wrong-adapter":
				if len(offers) != 0 {
					t.Fatal("untrusted recovery offered")
				}
				ready(openruntime.NetworkGenerationMismatch)
				return
			}
			ready(openruntime.NetworkRevalidating)
			if len(offers) != 1 || offers[0].RecoveryStage != domain.InheritProbe || offers[0].InheritPolicy == nil || offers[0].InheritPolicy.InheritEvidence != "" {
				t.Fatal("probe missing or proof disclosed")
			}
			app := domain.NetworkBindingApplication{BackendID: "local", BindingRevision: policy.BindingRevision, State: "verified", Policy: &policy, SourceWorkerID: old.ID, SourceGeneration: old.Generation, RecoveryStage: domain.InheritProbe, Event: journalEvent("verify", "network_binding.verified", f.agentPrincipal, f.organizationID)}
			if err := beat(oldGuard, app); err == nil {
				t.Fatal("old Worker accepted")
			}
			bad := guard
			bad.FencingToken++
			if err := beat(bad, app); !errors.Is(err, domain.ErrFencingRejected) {
				t.Fatalf("wrong fence: %v", err)
			}
			switch tc {
			case "deadline":
				now = now.Add(domain.InheritRecoveryWindow)
				guard.CheckedAt = now
				if len(pull()) != 0 || !errors.Is(beat(guard, app), domain.ErrStaleVersion) {
					t.Fatal("expired grant accepted")
				}
				ready(openruntime.NetworkOwnerRequired)
				return
			case "owner-disabled":
				guard.RecoverInherit = nil
				if len(pull()) != 0 || !errors.Is(beat(guard, app), domain.ErrStaleVersion) {
					t.Fatal("disabled grant accepted")
				}
				return
			case "stale-generation":
				app.SourceGeneration++
				if !errors.Is(beat(guard, app), domain.ErrStaleVersion) {
					t.Fatal("wrong source accepted")
				}
				ready(openruntime.NetworkRevalidating)
				return
			case "stale-binding":
				app.BindingRevision++
				_ = beat(guard, app)
				if offer := pull(); len(offer) != 1 || offer[0].RecoveryStage != domain.InheritProbe {
					t.Fatal("stale proof advanced state")
				}
				return
			case "changed-environment":
				policy.InheritEvidence = strings.Repeat("b", 64)
			case "failed-probe":
				app.State = "failed"
				app.Diagnostic = domain.NetworkApplyFailedDiagnostic
				policy.InheritEvidence = ""
			case "rollback":
				fail = true
				if err := beat(guard, app); err == nil {
					t.Fatal("fault committed")
				}
				fail = false
				if offer := pull(); len(offer) != 1 || offer[0].RecoveryStage != domain.InheritProbe {
					t.Fatal("rollback lost probe")
				}
			}
			if err := beat(guard, app); err != nil {
				t.Fatal(err)
			}
			if tc == "changed-environment" || tc == "failed-probe" {
				if len(pull()) != 0 {
					t.Fatal("failed probe retried")
				}
				ready(openruntime.NetworkOwnerRequired)
				return
			}
			ready(openruntime.NetworkRevalidating)
			if offer := pull(); len(offer) != 1 || offer[0].RecoveryStage != domain.InheritApply || offer[0].InheritPolicy.InheritEvidence != policy.InheritEvidence {
				t.Fatal("apply not published")
			}
			if err := beat(guard, app); !errors.Is(err, domain.ErrStaleVersion) {
				t.Fatal("old probe accepted")
			}
			app.Event = journalEvent("applied", "network_binding.inherit_revalidated.applied", f.agentPrincipal, f.organizationID)
			app.State, app.RecoveryStage = "applied", domain.InheritApply
			if tc == "failed-apply" {
				app.State = "failed"
				app.Diagnostic = domain.NetworkApplyFailedDiagnostic
			}
			if err := beat(guard, app); err != nil {
				t.Fatal(err)
			}
			if len(pull()) != 0 {
				t.Fatal("repeated application")
			}
			if tc == "failed-apply" {
				ready(openruntime.NetworkOwnerRequired)
				return
			}
			ready("READY")
			b, err := repo.GetNetworkBinding(ctx, f.agentID, "local")
			if err != nil || b.AppliedWorkerID != next.ID || b.AppliedGeneration != next.Generation || b.Version != policy.BindingRevision {
				t.Fatal("CAS not applied")
			}
		})
	}
}
