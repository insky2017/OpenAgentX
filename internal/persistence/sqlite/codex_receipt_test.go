package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func TestLateReplyIsAuditedAtomicAndDoesNotSettleTheRunAgain(t *testing.T) {
	r, guard, run := sessionBindingFixture(t, nil)
	ctx := context.Background()
	const thread = "original-private-thread"
	if err := r.AppendRunEvents(ctx, guard, run.ID, run.Version, []*domain.JournalEvent{sessionEvent("bind-delayed", thread, guard)}); err != nil {
		t.Fatal(err)
	}
	if err := r.FinishRun(ctx, guard, run.ID, 2, run.Version, openruntime.TurnResult{Status: openruntime.TurnResultUncertain, ProviderSessionID: thread, Error: "no dispatch confirmation"}, nil, 0, nil, journalEvent("receipt-task", "task.settled", guard.PrincipalID, ""), journalEvent("receipt-run", "run_attempt.finished", guard.PrincipalID, "")); err != nil {
		t.Fatal(err)
	}
	old, err := r.GetTask(ctx, run.TaskID)
	if err != nil || old.Result != nil || old.Status != domain.TaskStatusUncertain {
		t.Fatalf("unexpected initial task %v", err)
	}
	before, err := r.GetRunAttempt(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := r.ListMessages(ctx, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	fixture := func(query string, args ...any) {
		t.Helper()
		if _, e := r.db.Exec(query, args...); e != nil {
			t.Fatal(e)
		}
	}
	now := formatTime(repositoryTestTime)
	fixture(`INSERT INTO web_users VALUES('external-owner',?,'owner','test-only','["owner"]','active',?,?,?)`, old.SenderPrincipalID, now, now, now)
	fixture(`UPDATE runtime_backend_registrations SET runtime_admission='unresolved' WHERE worker_instance_id=?`, guard.WorkerInstanceID)
	fixture(`UPDATE mailbox_items SET state='accepted' WHERE target_agent_id=? AND state='pending'`, run.AgentID)
	input := openruntime.CodexPrompt(openruntime.TurnRequest{Task: *old, RunAttempt: *run, Messages: messages})
	const reply = "original final answer"
	req := domain.CodexReceiptRequest{TaskID: old.ID, RunID: run.ID, BackendID: run.BackendID, WorkerID: guard.WorkerInstanceID, Generation: guard.Generation, PID: 123, ThreadID: thread, TurnID: "private-turn", InputSHA256: replyDigest(input), ReplySHA256: replyDigest(reply)}
	owner := old.SenderPrincipalID
	if _, e := r.ReconcileCodexReply(ctx, guard.PrincipalID, run.AgentID, req, nil); e == nil {
		t.Fatal("agent must not recover its own result")
	}
	for _, change := range []func(*domain.CodexReceiptRequest){
		func(q *domain.CodexReceiptRequest) { q.Generation++ },
		func(q *domain.CodexReceiptRequest) { q.RunID = "different-run" },
		func(q *domain.CodexReceiptRequest) { q.ThreadID = "different-thread" },
		func(q *domain.CodexReceiptRequest) { q.InputSHA256 = replyDigest("new prompt") },
	} {
		bad := req
		change(&bad)
		if _, e := r.ReconcileCodexReply(ctx, owner, run.AgentID, bad, nil); e == nil {
			t.Fatal("accepted changed identity or input")
		}
	}
	check, err := r.ReconcileCodexReply(ctx, owner, run.AgentID, req, nil)
	if err != nil || check.Recorded || check.Version != old.Version {
		t.Fatalf("preflight: %v", err)
	}
	proof := domain.CodexReceiptProof{ThreadID: thread, TurnID: req.TurnID, RunID: run.ID, Workspace: check.Workspace, InputSHA256: req.InputSHA256, ReplySHA256: req.ReplySHA256, Reply: reply}
	req.Confirm = true
	bad := proof
	bad.Reply = "another answer"
	if _, e := r.ReconcileCodexReply(ctx, owner, run.AgentID, req, &bad); e == nil {
		t.Fatal("wrong reply accepted")
	}
	crash := errors.New("fail before commit")
	faulty := newRepository(r.db, Options{Now: r.now, FaultInjector: func(p FaultPoint) error {
		if p == FaultBeforeCommit {
			return crash
		}
		return nil
	}})
	if _, e := faulty.ReconcileCodexReply(ctx, owner, run.AgentID, req, &proof); !errors.Is(e, crash) {
		t.Fatalf("fault: %v", e)
	}
	unchanged, e := r.GetTask(ctx, old.ID)
	if e != nil || unchanged.Result != nil || unchanged.Version != old.Version {
		t.Fatal("partial write after fault")
	}
	for i := 0; i < 2; i++ {
		out, e := r.ReconcileCodexReply(ctx, owner, run.AgentID, req, &proof)
		if e != nil || !out.Recorded || out.Version != old.Version+1 {
			t.Fatalf("retry %d: %v", i, e)
		}
	}
	updated, e := r.GetTask(ctx, old.ID)
	if e != nil || updated.Result == nil || *updated.Result != reply || updated.Status != old.Status || updated.CompletionBasis != "" || updated.Version != old.Version+1 || *updated.Error != *old.Error {
		t.Fatal("receipt must only add the reply")
	}
	after, e := r.GetRunAttempt(ctx, run.ID)
	if e != nil || after.Status != before.Status || after.Version != before.Version || after.ResultJSON != before.ResultJSON {
		t.Fatal("original Run mutated")
	}
	var count int
	var audit string
	if e := r.db.QueryRow(`SELECT count(*),payload_json FROM event_journal WHERE event_type='task.reply_recovered'`).Scan(&count, &audit); e != nil || count != 1 || strings.Contains(audit, reply) || strings.Contains(audit, thread) || strings.Contains(audit, req.TurnID) {
		t.Fatal("bad public audit")
	}
	if ok, e := r.HasRecoveredReply(ctx, *updated, run.ID); e != nil || !ok {
		t.Fatal("panel did not verify reply")
	}
	if ok, _ := r.HasRecoveredReply(ctx, *updated, "different-run"); ok {
		t.Fatal("projected reply onto a different attempt")
	}
	if err := r.InitMCPOAuth(ctx, "https://example.com/mcp"); err != nil {
		t.Fatal(err)
	}
	if err := r.InitMCPCommands(ctx); err != nil {
		t.Fatal(err)
	}
	tx, e := r.beginRead(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	s := &MCPTaskSnapshot{Task: *updated}
	if e := mcpLatestAttempts(ctx, tx, map[string]*MCPTaskSnapshot{old.ID: s}, []any{old.OrganizationID, old.ID}); e != nil || !s.ReplyRecovered || s.RunStatus != domain.RunAttemptUncertain {
		t.Fatalf("missing MCP receipt: %v", e)
	}
}
