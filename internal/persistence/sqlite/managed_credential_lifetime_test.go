package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	externalapi "openagentx/internal/api/external"
	cliauth "openagentx/internal/auth/cli"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

// These are real HTTP + SQLite integration tests. Native context rows are
// explicit fixtures; no provider/model execution is claimed. Time is advanced
// through the repository/service clocks, never by editing persisted deadlines.
func lifetimeHTTP(t *testing.T, x managedFixture) func(string, string, string, any, any) int {
	t.Helper()
	auth, err := cliauth.NewService(x.r, cliauth.Config{Now: x.r.now})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := externalapi.NewHandler(x.s, auth)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return func(method, path, token string, input, output any) int {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, server.URL+externalapi.Prefix+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if in, ok := input.(domain.SendExternalMessageInput); ok {
			req.Header.Set("Idempotency-Key", in.IdempotencyKey)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte(token)) {
			t.Fatal("API leaked credential")
		}
		if output != nil && resp.StatusCode == 200 {
			if err = json.Unmarshal(body, output); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("HTTP %s %s -> %d", method, path, resp.StatusCode)
		return resp.StatusCode
	}
}

func reopenLifetime(t *testing.T, x *managedFixture, now time.Time) {
	t.Helper()
	var sequence int
	var name, path string
	if err := x.r.db.QueryRow(`PRAGMA database_list`).Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := x.r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := Open(context.Background(), path, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	s, err := controlplane.NewExternalSessionService(r, nil, r.now)
	if err != nil {
		t.Fatal(err)
	}
	x.r, x.s = r, s
	t.Logf("reopened persisted SQLite; logical time=%s", now.Format(time.RFC3339))
}

func preserveLifetimeEvidence(t *testing.T, x managedFixture) {
	t.Helper()
	dir := os.Getenv("OAX_MANAGED_LIFETIME_EVIDENCE_DIR")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_")+".sqlite")
	// Read-only snapshot of committed state; no test transition bypasses an API.
	if _, err := x.r.db.Exec(`VACUUM INTO ?`, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	t.Logf("private SQLite evidence=%s sha256=%x", path, sum)
}

func TestManagedUntilRevokedPersistsAcrossThirtyDaysHTTP(t *testing.T) {
	x := newManagedFixture(t)
	ctx := context.Background()
	_, externalToken := externalBind(t, x.s, x.f.ownerPrincipal, "other", "pay")
	for _, b := range x.bindings {
		if b.ExpiryPolicy != domain.ExternalCredentialUntilRevoked || b.TokenExpiresAt != nil {
			t.Fatal("new managed issuance is finite")
		}
		var stored string
		if err := x.r.db.QueryRow(`SELECT token_expires_at FROM external_session_bindings WHERE agent_id=?`, b.AgentID).Scan(&stored); err != nil || stored != "1970-01-01T00:00:00Z" {
			t.Fatalf("v6 sentinel=%q err=%v", stored, err)
		}
		raw, _ := json.Marshal(b)
		if !bytes.Contains(raw, []byte(`"token_expires_at":null`)) || bytes.Contains(raw, []byte("1970-01")) {
			t.Fatal("API exposes storage sentinel")
		}
	}
	reopenLifetime(t, &x, repositoryTestTime.Add(31*24*time.Hour))
	call := lifetimeHTTP(t, x)
	for agent, token := range x.tokens {
		var b domain.ExternalSessionBinding
		if call("GET", "status", token, nil, &b) != 200 || b.AgentID != agent || !b.CredentialActiveAt(x.r.now()) {
			t.Fatal("new managed credential expired")
		}
	}
	if call("GET", "status", externalToken, nil, nil) != 401 {
		t.Fatal("external deadline relaxed")
	}
	in := domain.SendExternalMessageInput{TargetAgentID: "pay", Scope: "pay.contract", Kind: domain.ExternalMessageConsultation, Content: "Read-only lifetime integration evidence", IdempotencyKey: "day31"}
	var m domain.ExternalMessage
	if call("POST", "messages", x.tokens[x.f.agentID], in, &m) != 200 || m.TaskID == "" {
		t.Fatal("no durable consultation")
	}
	var replay domain.ExternalMessage
	if call("POST", "messages", x.tokens[x.f.agentID], in, &replay) != 200 || replay.TaskID != m.TaskID || replay.SenderAgentID != x.f.agentID {
		t.Fatal("idempotency/identity lost")
	}
	run, guard := x.beginLifetime(t, m.TaskID, "pay")
	if err := x.finish(run, guard, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true, Result: "Persisted protocol result; provider execution is outside this test."}); err != nil {
		t.Fatal(err)
	}
	if externalCount(t, x.r, "managed_message_tasks") != 2 || externalCount(t, x.r, "external_messages") != 2 {
		t.Fatal("day31 reply did not continue")
	}
	rows, err := x.s.Inbox(ctx, x.tokens[x.f.agentID], 0, 100)
	if err != nil || len(rows) != 1 || rows[0].TaskID == "" {
		t.Fatal("missing durable result consumption", err)
	}
	if _, err = x.r.GetSessionBinding(ctx, rows[0].TaskID, x.f.agentID, "local"); err != nil {
		t.Fatal(err)
	}
	t.Logf("day31 durable consultation=%s run=%s continuation=%s; tasks=%d messages=%d", m.TaskID, run.ID, rows[0].TaskID, externalCount(t, x.r, "tasks"), externalCount(t, x.r, "external_messages"))
	preserveLifetimeEvidence(t, x)
}

func rotateLifetime(t *testing.T, x managedFixture, agent string, expected int64) (*domain.ExternalSessionBinding, string, error) {
	t.Helper()
	b := x.bindings[agent]
	return x.s.Bind(context.Background(), x.f.ownerPrincipal, domain.BindExternalSessionInput{AgentID: agent, Mode: "managed", ManagedContextTaskID: b.ManagedContextTaskID, ManagedBackendID: b.ManagedBackendID, AllowedPeerAgentIDs: b.AllowedPeerAgentIDs, ExpectedGeneration: expected})
}

func TestManagedLifetimeRotationRevocationAndGeneration(t *testing.T) {
	for _, scenario := range []string{"target_rotated_before_run", "requester_rotated_before_result", "target_revoked_before_result", "requester_revoked_before_result"} {
		t.Run(scenario, func(t *testing.T) {
			x := newManagedFixture(t)
			ctx := context.Background()
			reopenLifetime(t, &x, repositoryTestTime.Add(31*24*time.Hour))
			m := x.send(t, "generation-check")
			if scenario == "target_rotated_before_run" {
				old := x.tokens["pay"]
				b, token, err := rotateLifetime(t, x, "pay", 1)
				if err != nil {
					t.Fatal(err)
				}
				if b.ID != x.bindings["pay"].ID || b.ThreadID != x.bindings["pay"].ThreadID || b.Generation != 2 {
					t.Fatal("rotation changed identity")
				}
				if _, err = x.s.Status(ctx, old); !errors.Is(err, domain.ErrUnauthorized) {
					t.Fatal("old secret valid", err)
				}
				if _, err = x.s.Status(ctx, token); err != nil {
					t.Fatal(err)
				}
				count := externalCount(t, x.r, "event_journal")
				if _, _, err = rotateLifetime(t, x, "pay", 1); !errors.Is(err, domain.ErrStaleVersion) {
					t.Fatal("stale CAS accepted", err)
				}
				if count != externalCount(t, x.r, "event_journal") {
					t.Fatal("stale CAS changed journal")
				}
				if _, _, err := x.tryBeginLifetime(t, m.TaskID, "pay"); err == nil || !strings.Contains(err.Error(), "managed collaboration binding changed") {
					t.Fatal("old generation admitted", err)
				}
				if externalCount(t, x.r, "run_attempts") != 0 {
					t.Fatal("rejected admission persisted a Run")
				}
				if err = x.s.Revoke(ctx, x.f.ownerPrincipal, "pay", 1); !errors.Is(err, domain.ErrStaleVersion) {
					t.Fatal("stale revocation accepted", err)
				}
				if err = x.s.Revoke(ctx, x.f.ownerPrincipal, "pay", 2); err != nil {
					t.Fatal(err)
				}
				if _, err = x.s.Status(ctx, token); !errors.Is(err, domain.ErrUnauthorized) {
					t.Fatal("revoked secret valid", err)
				}
				t.Log("rotation preserves ID/thread, rejects old secret and stale CAS, queued old generation rejected; current generation revocation immediately denies token")
			} else {
				run, guard := x.beginLifetime(t, m.TaskID, "pay")
				agent := x.f.agentID
				if scenario == "target_revoked_before_result" {
					agent = "pay"
				}
				if strings.Contains(scenario, "rotated") {
					if _, _, err := rotateLifetime(t, x, agent, 1); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := x.s.Revoke(ctx, x.f.ownerPrincipal, agent, 1); err != nil {
						t.Fatal(err)
					}
				}
				if err := x.finish(run, guard, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true, Result: "completed before continuation check"}); err != nil {
					t.Fatal(err)
				}
				if externalCount(t, x.r, "external_messages") != 2 || externalCount(t, x.r, "managed_message_tasks") != 1 {
					t.Fatal("changed generation automatically continued or lost result")
				}
				var state string
				if err := x.r.db.QueryRow(`SELECT state FROM managed_message_tasks WHERE task_id=?`, m.TaskID).Scan(&state); err != nil || state != "needs_review" {
					t.Fatal("missing review state", err)
				}
				t.Log("completed result preserved; changed/revoked binding blocks automatic continuation and records needs_review")
			}
			preserveLifetimeEvidence(t, x)
		})
	}
}

func TestLegacyManagedDeadlineIsNotResurrected(t *testing.T) {
	for _, scenario := range []string{"authentication_and_delivery", "admission", "answering_binding_continuation", "requester_binding_continuation"} {
		t.Run(scenario, func(t *testing.T) {
			x := newManagedFixture(t)
			ctx := context.Background()
			expiry := repositoryTestTime.Add(30 * 24 * time.Hour)
			// Model the pre-upgrade issuer through the repository contract. No direct
			// SQL updates are used to change binding policy, generation or expiry.
			agent := "pay"
			if scenario == "requester_binding_continuation" {
				agent = x.f.agentID
			}
			b := *x.bindings[agent]
			b.ExpiryPolicy = domain.ExternalCredentialAbsolute
			b.TokenExpiresAt = &expiry
			b.Generation++
			bound, err := x.r.BindExternalSession(ctx, x.f.ownerPrincipal, b, 1)
			if err != nil {
				t.Fatal(err)
			}
			x.bindings[agent] = bound
			m := x.send(t, "legacy-deadline")
			reopenLifetime(t, &x, expiry.Add(-time.Minute))
			var run *domain.RunAttempt
			var guard domain.WorkerWriteGuard
			if strings.Contains(scenario, "continuation") {
				run, guard = x.beginLifetime(t, m.TaskID, "pay")
			}
			x.r.now = func() time.Time { return expiry.Add(time.Second) }
			x.s, err = controlplane.NewExternalSessionService(x.r, nil, x.r.now)
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "authentication_and_delivery":
				call := lifetimeHTTP(t, x)
				if call("GET", "status", x.tokens[agent], nil, nil) != 401 {
					t.Fatal("old managed expiry resurrected")
				}
				in := domain.SendExternalMessageInput{TargetAgentID: "pay", Scope: "pay.contract", Kind: domain.ExternalMessageConsultation, Content: "must reject expired target", IdempotencyKey: "expired-target"}
				if _, err = x.s.Send(ctx, x.tokens[x.f.agentID], in); err == nil {
					t.Fatal("expired target accepted work")
				}
			case "admission":
				if _, _, err := x.tryBeginLifetime(t, m.TaskID, "pay"); err == nil || !strings.Contains(err.Error(), "managed collaboration binding changed") {
					t.Fatal("expired binding admitted", err)
				}
				if externalCount(t, x.r, "run_attempts") != 0 {
					t.Fatal("rejected admission persisted a Run")
				}
			default:
				if err = x.finish(run, guard, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, FinalReply: true, Result: "answer at deadline"}); err != nil {
					t.Fatal(err)
				}
				if externalCount(t, x.r, "managed_message_tasks") != 1 || externalCount(t, x.r, "external_messages") != 2 {
					t.Fatal("expired binding continued or lost result")
				}
			}
			var stored string
			if err = x.r.db.QueryRow(`SELECT token_expires_at FROM external_session_bindings WHERE agent_id=?`, agent).Scan(&stored); err != nil || stored != formatTime(expiry) {
				t.Fatal("legacy date silently migrated", err)
			}
			t.Logf("legacy absolute deadline=%s preserved and enforced in %s", stored, scenario)
			preserveLifetimeEvidence(t, x)
		})
	}
}

func (x managedFixture) tryBeginLifetime(t *testing.T, taskID, agent string) (*domain.RunAttempt, domain.WorkerWriteGuard, error) {
	t.Helper()
	ctx := context.Background()
	principal := x.f.agentPrincipal
	if agent == "pay" {
		principal = "principal-pay"
	}
	tokenDigest := sha256.Sum256([]byte("managed-worker-token-" + agent))
	reg := domain.WorkerRegistration{WorkerInstanceID: "managed-worker-" + agent, AgentID: agent, Transport: domain.WorkerTransportUnix, PrincipalID: principal, Capabilities: []string{"coding"}, SessionTokenDigest: hex.EncodeToString(tokenDigest[:]), TokenExpiresAt: x.r.now().Add(time.Hour), LeaseUntil: x.r.now().Add(time.Hour)}
	d := messageDescriptor(openruntime.SteerQueued)
	worker, _, err := x.r.RegisterWorker(ctx, reg, []openruntime.BackendRegistration{{BackendID: "local", Descriptor: d, Health: openruntime.BackendHealthy, Network: domain.NetworkPolicy{Mode: domain.NetworkInherit}}}, journalEvent("managed-worker-register-"+agent, "worker.registered", principal, x.f.organizationID))
	if err != nil {
		t.Fatal(err)
	}
	guard := domain.WorkerWriteGuard{WorkerInstanceID: worker.ID, AgentID: agent, PrincipalID: principal, SessionTokenDigest: reg.SessionTokenDigest, Generation: worker.Generation, FencingToken: worker.FencingToken, CheckedAt: x.r.now()}
	if _, err = x.r.HeartbeatWorker(ctx, guard, domain.WorkerStatusOnline, nil, x.r.now().Add(time.Hour), x.r.now().Add(time.Hour), nil, journalEvent("managed-worker-online-"+agent, "worker.heartbeat", principal, x.f.organizationID)); err != nil {
		t.Fatal(err)
	}
	resolved, _ := json.Marshal(domain.ResolvedExecutionSpec{Version: 1, Spec: domain.ExecutionSpec{BackendID: "local", Session: domain.SessionSpec{Mode: domain.SessionModeResume, ContextID: taskID}}})
	run := &domain.RunAttempt{ID: "managed-run-" + agent, TaskID: taskID, AgentID: agent, Version: 1, Status: domain.RunAttemptRunning, WorkerInstanceID: worker.ID, FencingToken: worker.FencingToken, LeaseUntil: x.r.now().Add(time.Hour), ExecutionSpecVersion: 1, RequestedExecutionJSON: `{}`, ResolvedExecutionJSON: string(resolved), AdapterID: d.AdapterID, BackendID: "local", Model: d.Models[0], ReasoningMode: domain.ReasoningBackendDefault}
	_, err = x.r.BeginRunAttempt(ctx, 1, run, journalEvent("managed-running-"+agent, "task.running", principal, x.f.organizationID), journalEvent("managed-started-"+agent, "run_attempt.started", principal, x.f.organizationID))
	return run, guard, err
}

func (x managedFixture) beginLifetime(t *testing.T, taskID, agent string) (*domain.RunAttempt, domain.WorkerWriteGuard) {
	t.Helper()
	run, guard, err := x.tryBeginLifetime(t, taskID, agent)
	if err != nil {
		t.Fatal(err)
	}
	return run, guard
}
