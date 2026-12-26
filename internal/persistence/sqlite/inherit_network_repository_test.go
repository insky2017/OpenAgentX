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
	f, desc, old, oldGuard, policy, workflow := prepareRecoverySource(t, repo, true, domain.NetworkInherit)
	_, err := repo.ReleaseWorkerLease(ctx, oldGuard, journalEvent("inherit-release", "worker.released", f.agentPrincipal, f.organizationID))
	if err != nil {
		t.Fatal(err)
	}
	registrationEvent := journalEvent("inherit-register", "worker.registered", f.agentPrincipal, f.organizationID)
	registrationEvent.Payload = []byte(`{"verified_local":true}`)
	next, bindings, err := repo.RegisterWorker(ctx, domain.WorkerRegistration{WorkerInstanceID: "worker-inherit-next", AgentID: f.agentID, PrincipalID: f.agentPrincipal, Transport: domain.WorkerTransportUnix, SessionTokenDigest: "new-token", TokenExpiresAt: repositoryTestTime.Add(time.Hour), LeaseUntil: repositoryTestTime.Add(time.Hour)}, []openruntime.BackendRegistration{{BackendID: "local", Descriptor: desc, Health: openruntime.BackendHealthy, Network: domain.NetworkPolicy{Mode: domain.NetworkInherit}}}, registrationEvent)
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings[0].InheritPolicy != nil {
		t.Fatal("registration leaked old network policy")
	}
	listed, err := repo.ListWorkerBackends(ctx, next.ID)
	if err != nil || len(listed) != 1 || listed[0].Health != openruntime.BackendUnavailable {
		t.Fatal("new generation became schedulable before revalidation")
	}
	guard := domain.WorkerWriteGuard{VerifiedLocal: true, WorkerInstanceID: next.ID, AgentID: f.agentID, PrincipalID: f.agentPrincipal, SessionTokenDigest: "new-token", Generation: next.Generation, FencingToken: next.FencingToken, CheckedAt: repositoryTestTime}
	if _, err := repo.HeartbeatWorker(ctx, guard, domain.WorkerStatusOnline, nil, repositoryTestTime.Add(time.Hour), repositoryTestTime.Add(time.Hour), nil, journalEvent("next-online", "worker.heartbeat", f.agentPrincipal, f.organizationID)); err != nil {
		t.Fatal(err)
	}
	offer, err := repo.ListWorkerNetworkBindings(ctx, guard)
	if err != nil || len(offer) != 1 || offer[0].RecoveryStage != domain.InheritApply || offer[0].InheritPolicy == nil || offer[0].InheritPolicy.InheritEvidence != "" {
		t.Fatalf("released predecessor offer invalid: %v", err)
	}
	app := domain.NetworkBindingApplication{RecoveryStage: domain.InheritApply, BackendID: "local", BindingRevision: 1, State: "applied", Policy: &policy, SourceWorkerID: old.ID, SourceGeneration: old.Generation, Event: journalEvent("inherit-applied", "network_binding.inherit_revalidated.applied", f.agentPrincipal, f.organizationID)}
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
	wrong.Policy.RuntimeIdentity.ExecutableSHA256 = strings.Repeat("b", 64)
	if err = beat(guard, wrong); !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatalf("wrong Runtime accepted: %v", err)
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
	if !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatalf("expected stale rebind, got %v", err)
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

func prepareRecoverySource(t *testing.T, repo *Repository, local bool, mode domain.NetworkMode) (repositoryFixture, openruntime.AdapterDescriptor, *domain.WorkerInstance, domain.WorkerWriteGuard, domain.NetworkPolicy, *controlplane.NetworkWorkflowService) {
	t.Helper()
	ctx := context.Background()
	f := seedRepository(t, repo)
	desc := messageDescriptor(openruntime.SteerQueued)
	desc.AdapterID = "codex-app-server"
	desc.NetworkModes = []string{"inherit", "direct"}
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
	tested, err := workflow.StartModeTest(ctx, f.ownerPrincipal, api.TestNetworkModeRequest{Meta: api.CommandMeta{IdempotencyKey: "inherit-test"}, AgentID: f.agentID, BackendID: "local", Mode: mode, WorkerInstanceID: old.ID, Generation: old.Generation})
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
	if mode == domain.NetworkInherit {
		policy.InheritEvidence = strings.Repeat("a", 64)
	}
	ackNetworkWork(t, workflow, oldGuard, work.Work.ID, api.NetworkWorkAckRequest{State: "succeeded", Policy: &policy})

	return f, desc, old, oldGuard, policy, workflow
}

func TestNetworkRecoveryAfterLeaseLoss(t *testing.T) {
	for _, tc := range []string{"inherit", "direct", "gap", "reaped", "unverified-source", "unverified-worker", "unverified-request", "unsupported", "wrong-generation", "wrong-mode", "missing-proof", "retry"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			repo, _ := openTestRepository(t, nil)
			mode := domain.NetworkInherit
			if tc == "direct" {
				mode = domain.NetworkDirect
			}
			f, desc, old, _, original, _ := prepareRecoverySource(t, repo, tc != "unverified-source", mode)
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
			desc.RuntimeIdentity.ExecutableSHA256 = strings.Repeat("c", 64)
			if tc == "unsupported" {
				desc.NetworkModes = []string{"direct"}
			}
			register := func(id string) domain.WorkerWriteGuard {
				t.Helper()
				reg := domain.WorkerRegistration{WorkerInstanceID: id, AgentID: f.agentID, PrincipalID: f.agentPrincipal, Transport: domain.WorkerTransportUnix, SessionTokenDigest: id + "-digest", TokenExpiresAt: now.Add(time.Hour), LeaseUntil: now.Add(time.Hour)}
				event := journalEvent("register-"+id, "worker.registered", f.agentPrincipal, f.organizationID)
				if tc != "unverified-worker" {
					event.Payload = []byte(`{"verified_local":true}`)
				}
				next, bindings, err := repo.RegisterWorker(ctx, reg, []openruntime.BackendRegistration{{BackendID: "local", Descriptor: desc, Health: openruntime.BackendHealthy, Network: domain.NetworkPolicy{Mode: domain.NetworkInherit}}}, event)
				if err != nil || len(bindings) != 1 || bindings[0].InheritPolicy != nil {
					t.Fatalf("registration error or old proof leaked: %v", err)
				}
				return domain.WorkerWriteGuard{WorkerInstanceID: id, AgentID: f.agentID, PrincipalID: f.agentPrincipal, SessionTokenDigest: reg.SessionTokenDigest, Generation: next.Generation, FencingToken: next.FencingToken, CheckedAt: now, VerifiedLocal: true}
			}
			if tc == "gap" {
				register("missed")
				now = now.Add(2 * time.Hour)
			}
			g := register("next")
			n := 0
			beat := func(status domain.WorkerStatus, apps ...domain.NetworkBindingApplication) error {
				n++
				health := openruntime.BackendHealthy
				if status == domain.WorkerStatusDegraded {
					health = openruntime.BackendUnavailable
				}
				_, err := repo.HeartbeatWorker(ctx, g, status, map[string]openruntime.BackendHealth{"local": health}, now.Add(time.Hour), now.Add(time.Hour), apps, journalEvent(fmt.Sprintf("beat-%d", n), "worker.heartbeat", f.agentPrincipal, f.organizationID))
				return err
			}
			if err := beat(domain.WorkerStatusOnline); err != nil {
				t.Fatal(err)
			}
			pull := func() []domain.NetworkBinding {
				t.Helper()
				b, err := repo.ListWorkerNetworkBindings(ctx, g)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			ready := func(code string) {
				t.Helper()
				backends, err := repo.ListWorkerBackends(ctx, g.WorkerInstanceID)
				if err != nil {
					t.Fatal(err)
				}
				w, err := repo.GetWorkerInstance(ctx, g.WorkerInstanceID)
				if err != nil {
					t.Fatal(err)
				}
				state := api.ProjectAgentReadiness(f.agentID, w, nil, backends, now)
				if state.Ready != (code == "READY") || state.ReasonCode != code {
					t.Fatalf("readiness=%+v want %s", state, code)
				}
			}
			created := createTask(t, repo, f, "network-queued")
			claim := func(want bool) {
				t.Helper()
				item, err := repo.TryClaimMailbox(ctx, g, 1, now.Add(time.Minute), journalEvent("claim-queued", "mailbox.claimed", f.agentPrincipal, f.organizationID))
				if err != nil || (item != nil) != want || (item != nil && item.ID != created.MailboxItem.ID) {
					t.Fatalf("claim wanted=%t, got=%v err=%v", want, item != nil, err)
				}
				if !want {
					persisted, err := repo.GetMailboxItem(ctx, created.MailboxItem.ID)
					if err != nil || persisted.State != domain.MailboxStatePending || persisted.Attempts != 0 {
						t.Fatalf("unready claim consumed work: %v", err)
					}
				}
			}
			claim(false)
			offers := pull()
			switch tc {
			case "unverified-source", "unverified-worker", "unsupported":
				if len(offers) != 0 {
					t.Fatal("unexpected offer")
				}
				ready(openruntime.NetworkGenerationMismatch)
				return
			}
			ready(openruntime.NetworkRevalidating)
			if len(offers) != 1 || offers[0].RecoveryStage != domain.InheritApply || offers[0].InheritPolicy == nil || offers[0].RuntimeIdentity != desc.RuntimeIdentity || offers[0].InheritPolicy.InheritEvidence != "" {
				t.Fatal("invalid offer")
			}
			policy := *offers[0].InheritPolicy
			expected := original
			expected.RuntimeIdentity = desc.RuntimeIdentity
			if !sameNetworkPolicy(policy, expected) {
				t.Fatal("offer changed selected mode policy")
			}
			if mode == domain.NetworkInherit {
				policy.InheritEvidence = strings.Repeat("b", 64)
			}
			app := domain.NetworkBindingApplication{BackendID: "local", BindingRevision: policy.BindingRevision, State: "applied", Policy: &policy, SourceWorkerID: old.ID, SourceGeneration: old.Generation, RecoveryStage: domain.InheritApply, Event: journalEvent("applied", "network_binding."+string(mode)+"_revalidated.applied", f.agentPrincipal, f.organizationID)}
			switch tc {
			case "unverified-request":
				g.VerifiedLocal = false
				if len(pull()) != 0 || beat(domain.WorkerStatusOnline, app) == nil {
					t.Fatal("unverified peer accepted")
				}
				return
			case "wrong-generation", "wrong-mode", "missing-proof":
				switch tc {
				case "wrong-generation":
					app.SourceGeneration++
				case "wrong-mode":
					policy.Mode = domain.NetworkDirect
					policy.InheritEvidence = ""
				case "missing-proof":
					policy.InheritEvidence = ""
				}
				if beat(domain.WorkerStatusOnline, app) == nil {
					t.Fatal("bad receipt accepted")
				}
				ready(openruntime.NetworkRevalidating)
				claim(false)
				return
			case "retry":
				failed := app
				failed.Policy = offers[0].InheritPolicy
				failed.State, failed.Diagnostic = "failed", domain.NetworkRecheckEndpointDiagnostic
				failed.Event = journalEvent("failed", "network_binding.inherit_revalidated.failed", f.agentPrincipal, f.organizationID)
				if err := beat(domain.WorkerStatusDegraded, failed); err != nil {
					t.Fatal(err)
				}
				now = now.Add(5 * time.Minute)
				g.CheckedAt = now
				var reason string
				if err := repo.db.QueryRow(`SELECT json_extract(payload_json,'$.diagnostic') FROM event_journal WHERE event_id='failed'`).Scan(&reason); err != nil || reason != failed.Diagnostic {
					t.Fatalf("diagnostic lost: %v", err)
				}
				ready(openruntime.NetworkRevalidating)
				claim(false)
				if next := pull(); len(next) != 1 || next[0].AppliedGeneration != old.Generation {
					t.Fatal("failed verification not retried")
				}
			}
			if err := beat(domain.WorkerStatusOnline, app); err != nil {
				t.Fatal(err)
			}
			if len(pull()) != 0 {
				t.Fatal("repeated application")
			}
			ready("READY")
			b, err := repo.GetNetworkBinding(ctx, f.agentID, "local")
			if err != nil || b.AppliedWorkerID != g.WorkerInstanceID || b.AppliedGeneration != g.Generation || b.RuntimeIdentity != desc.RuntimeIdentity || b.Version != original.BindingRevision || b.ManifestDigest != original.ManifestDigest || b.PolicyVersion != original.PolicyVersion {
				t.Fatalf("recovery lost binding: %v", err)
			}
			var changed bool
			var from, to int64
			if err := repo.db.QueryRow(`SELECT json_extract(payload_json,'$.runtime_identity_changed'),json_extract(payload_json,'$.source_generation'),json_extract(payload_json,'$.worker_generation') FROM event_journal WHERE event_id='applied'`).Scan(&changed, &from, &to); err != nil || !changed || from != old.Generation || to != g.Generation {
				t.Fatalf("audit lost: %v", err)
			}
			claim(true)
		})
	}
}

func TestUnboundBackendBlocksMailboxWorkButAllowsControl(t *testing.T) {
	ctx := context.Background()
	repo, _ := openTestRepository(t, nil)
	f := seedRepository(t, repo)
	desc := messageDescriptor(openruntime.SteerNative)
	worker, guard := registerModeWorkerWithOrigin(t, repo, f, desc, true)
	createTask(t, repo, f, "unbound")
	claim := func(id string) *domain.MailboxItem {
		t.Helper()
		item, err := repo.TryClaimMailbox(ctx, guard, 1, guard.CheckedAt.Add(time.Minute), journalEvent(id, "mailbox.claimed", f.agentPrincipal, f.organizationID))
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	if claim("unbound-work") != nil {
		t.Fatal("unbound backend claimed work")
	}
	created, _ := beginMessageRun(t, repo, f, worker, desc, "control")
	message, err := createRoutedMessage(t, repo, f, created.Task.ID, 2, "control")
	if err != nil {
		t.Fatal(err)
	}
	if item := claim("unbound-control"); item == nil || item.ID != message.MailboxItem.ID || item.Lane != domain.MailboxLaneControl {
		t.Fatal("unbound backend could not claim control")
	}
}

func TestAppliedNamedProfileCannotCrossGenerationOnHeartbeat(t *testing.T) {
	ctx := context.Background()
	repo, _ := openTestRepository(t, nil)
	f := seedRepository(t, repo)
	b := createPublishedNetworkBinding(t, repo, f)
	desc := messageDescriptor(openruntime.SteerQueued)
	desc.NetworkModes = []string{"inherit", "named_profile"}
	old, g := registerModeWorkerWithOrigin(t, repo, f, desc, true)
	apply := func(guard domain.WorkerWriteGuard, id string) {
		t.Helper()
		_, err := repo.HeartbeatWorker(ctx, guard, domain.WorkerStatusOnline, nil, guard.CheckedAt.Add(time.Hour), guard.CheckedAt.Add(time.Hour),
			[]domain.NetworkBindingApplication{networkApplication(*b, "applied", "ack-"+id)}, journalEvent("beat-"+id, "worker.heartbeat", f.agentPrincipal, f.organizationID))
		if err != nil {
			t.Fatal(err)
		}
	}
	apply(g, "old")
	if _, err := repo.ReleaseWorkerLease(ctx, g, journalEvent("release-named", "worker.released", f.agentPrincipal, f.organizationID)); err != nil {
		t.Fatal(err)
	}
	_, next, _ := registerNetworkWorker(t, repo, f)
	next.VerifiedLocal = true
	apply(next, "next")
	offers, err := repo.ListWorkerNetworkBindings(ctx, next)
	if err != nil || len(offers) != 0 {
		t.Fatalf("named profile offered across generation: %v", err)
	}
	current, err := repo.GetNetworkBinding(ctx, f.agentID, b.BackendID)
	if err != nil || current.AppliedWorkerID != old.ID || current.AppliedGeneration != old.Generation || current.Mode != domain.NetworkNamedProfile || current.ProfileID != b.ProfileID {
		t.Fatalf("named profile moved to unverified Worker: %v", err)
	}
}
