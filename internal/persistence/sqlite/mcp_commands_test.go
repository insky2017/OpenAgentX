package sqlite

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
)

// Only the isolated OAuth fixtures are seeded here. Commands, worker
// admission, execution, cancellation and result review use the real repository.
func mcpCommandFixture(t *testing.T) (sessionFixture, domain.MCPGrant, domain.MCPGrant) {
	t.Helper()
	x := newSessionFixture(t)
	ctx := context.Background()
	const resource = "https://example.com/mcp"
	if err := x.r.InitMCPOAuth(ctx, resource); err != nil {
		t.Fatal(err)
	}
	if err := x.r.InitMCPCommands(ctx); err != nil {
		t.Fatal(err)
	}
	grant := func(id string) domain.MCPGrant {
		g := domain.MCPGrant{ID: "grant-" + id, ClientID: id, PrincipalID: x.f.ownerPrincipal, OrganizationID: x.f.organizationID, AccessID: "test-access-digest-" + id}
		if err := x.r.RegisterMCPOAuthClient(ctx, MCPOAuthClient{ID: id, Name: id, Method: "none", Registered: true}); err != nil {
			t.Fatal(err)
		}
		now := max(time.Now().Unix(), repositoryTestTime.Unix())
		_, err := x.r.db.Exec(`INSERT INTO mcp_oauth_grants(grant_id,client_id,web_user_id,principal_id,organization_id,resource,scope,created_at,access_digest,access_expires)
		VALUES(?,?,'external-owner',?,?,?,'oax.full',?,?,?)`, g.ID, id, g.PrincipalID, g.OrganizationID, resource, formatTime(time.Unix(now, 0)), g.AccessID, now+3600)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	return x, grant("app-one"), grant("app-two")
}

func mcpDispatch() domain.MCPWrite {
	return domain.MCPWrite{Operation: "oax_dispatch", Target: "quote", Intent: "query", Content: "inspect selected content", IdempotencyKey: "same-key"}
}

func TestMCPCommandRaceReplayAndCrossClientCAS(t *testing.T) {
	x, a, b := mcpCommandFixture(t)
	ctx := context.Background()
	w := mcpDispatch()
	var wg sync.WaitGroup
	const callers = 8
	var results [callers]map[string]any
	var errs [callers]error
	for i := range results {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i], errs[i] = x.commands.MCPWrite(ctx, a, w) }(i)
	}
	wg.Wait()
	for i, got := range results {
		if errs[i] != nil || !reflect.DeepEqual(got, results[0]) || got["status"] != "queued" || got["version"] != int64(1) {
			t.Fatalf("concurrent dispatch %d: %v %v", i, got, errs[i])
		}
	}
	id := results[0]["task_id"].(string)
	if externalCount(t, x.r, "mcp_commands") != 1 {
		t.Fatal("duplicate receipts")
	}
	assertCancelEventCount(t, x.r, id, "task.mcp_command", 1)
	other, err := x.commands.MCPWrite(ctx, b, w)
	if err != nil || other["task_id"] == id {
		t.Fatalf("grant isolation: %v %v", other, err)
	}
	changed := w
	changed.Content += "!"
	if _, err = x.commands.MCPWrite(ctx, a, changed); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("changed content: %v", err)
	}
	reply := domain.MCPWrite{Operation: "oax_reply", TaskID: id, ExpectedVersion: 1, Content: "additional instructions", IdempotencyKey: w.IdempotencyKey}
	msg, err := x.commands.MCPWrite(ctx, b, reply)
	if err != nil || msg["new_task"] != false || msg["task_id"] != id || msg["version"] != int64(2) {
		t.Fatalf("cross-client reply: %v %v", msg, err)
	}
	if _, err = x.commands.MCPWrite(ctx, a, reply); !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatalf("stale reply: %v", err)
	}
	cancel := domain.MCPWrite{Operation: "oax_cancel_task", TaskID: id, ExpectedVersion: 2, IdempotencyKey: w.IdempotencyKey}
	canceled, err := x.commands.MCPWrite(ctx, a, cancel)
	if err != nil || canceled["status"] != "canceled" || canceled["canceled"] != true || canceled["version"] != int64(3) {
		t.Fatalf("cancel: %v %v", canceled, err)
	}
	if _, err = x.commands.MCPWrite(ctx, b, cancel); !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatalf("stale cancellation: %v", err)
	}
	messages, err := x.r.ListMessages(ctx, id)
	if err != nil || len(messages) != 2 || messages[1].ID != msg["message_id"] {
		t.Fatalf("message identity, count=%d err=%v", len(messages), err)
	}
	page, err := x.r.MCPTaskPage(ctx, a, MCPTaskQuery{IDs: []string{id}, Limit: 1})
	if err != nil || len(page) != 1 || page[0].Source != a.ClientID || page[0].RouteID != "" {
		t.Fatalf("wrong task origin: %v", err)
	}
	assertCancelEventCount(t, x.r, id, "task.mcp_command", 3)
	// Re-open a second connection pool and rotate the bearer. Replaying must
	// still return each original response, even after cancellation.
	var dbIndex int
	var name, path string
	if err = x.r.db.QueryRow("PRAGMA database_list").Scan(&dbIndex, &name, &path); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path, Options{Now: x.r.now})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err = reopened.InitMCPCommands(ctx); err != nil {
		t.Fatal(err)
	}
	commands := nativeTaskCommand(t, reopened)
	old := a
	a.AccessID = "rotated-test-access-digest"
	if _, err = reopened.db.Exec("UPDATE mcp_oauth_grants SET access_digest=? WHERE grant_id=?", a.AccessID, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = commands.MCPWrite(ctx, old, w); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expired access replay: %v", err)
	}
	before := nativeTaskCounts(t, reopened)
	for _, test := range []struct {
		g    domain.MCPGrant
		w    domain.MCPWrite
		want map[string]any
	}{{a, w, results[0]}, {b, reply, msg}, {a, cancel, canceled}} {
		got, err := commands.MCPWrite(ctx, test.g, test.w)
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Fatalf("replay %s: %v %v", test.w.Operation, got, err)
		}
	}
	nativeTaskUnchanged(t, reopened, before)
}

func TestMCPReviewAndTerminalReplyKeepPreviousExecution(t *testing.T) {
	x, a, b := mcpCommandFixture(t)
	ctx := context.Background()
	task, err := x.r.GetTask(ctx, x.source)
	if err != nil {
		t.Fatal(err)
	}
	run, err := x.r.GetRunAttempt(ctx, "run-session-source")
	if err != nil {
		t.Fatal(err)
	}
	review := domain.MCPWrite{Operation: "oax_review_task", TaskID: task.ID, ExpectedVersion: task.Version, RunID: run.ID, RunVersion: run.Version, Decision: "accepted", Comment: "checked", IdempotencyKey: "review"}
	stale := review
	stale.RunID = "other-run"
	if _, err = x.commands.MCPWrite(ctx, a, stale); !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatalf("stale run: %v", err)
	}
	receipt, err := x.commands.MCPWrite(ctx, a, review)
	if err != nil || receipt["version"] != task.Version+1 || receipt["decision"] != "accepted" {
		t.Fatalf("review: %v %v", receipt, err)
	}
	replayed, err := x.commands.MCPWrite(ctx, a, review)
	if err != nil || !reflect.DeepEqual(receipt, replayed) {
		t.Fatalf("review replay: %v %v", replayed, err)
	}
	review.Decision = "rejected"
	if _, err = x.commands.MCPWrite(ctx, a, review); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("review changed: %v", err)
	}
	reply := domain.MCPWrite{Operation: "oax_reply", TaskID: task.ID, ExpectedVersion: task.Version, Content: "Explain the outcome", IdempotencyKey: "after-review"}
	if _, err = x.commands.MCPWrite(ctx, b, reply); !errors.Is(err, domain.ErrStaleVersion) {
		t.Fatalf("old parent version: %v", err)
	}
	reply.ExpectedVersion++
	result, err := x.commands.MCPWrite(ctx, b, reply)
	if err != nil || result["parent_task_id"] != task.ID || result["new_task"] != true || result["status"] != "queued" {
		t.Fatalf("follow up: %v %v", result, err)
	}
	child, err := x.r.GetTask(ctx, result["task_id"].(string))
	if err != nil || child.ID == task.ID || child.TargetAgentID != task.TargetAgentID || child.Intent != task.Intent || nullableValue(child.ParentTaskID) != task.ID || !strings.Contains(child.Content, "old reply") {
		t.Fatalf("linked context: %v", err)
	}
	assertReviewKeepsExecution(t, x.r, task, run, task.Version+1)
	before := nativeTaskCounts(t, x.r)
	replayed, err = x.commands.MCPWrite(ctx, b, reply)
	if err != nil || !reflect.DeepEqual(result, replayed) {
		t.Fatalf("follow-up replay: %v %v", replayed, err)
	}
	nativeTaskUnchanged(t, x.r, before)
}

func TestMCPBusyQueuesAndCancelDistinguishesInterrupt(t *testing.T) {
	x, a, b := mcpCommandFixture(t)
	ctx := context.Background()
	w := mcpDispatch()
	w.Intent = "mutation"
	first, err := x.commands.MCPWrite(ctx, a, w)
	if err != nil {
		t.Fatal(err)
	}
	id := first["task_id"].(string)
	x.begin(t, id, "mcp")
	state, err := x.r.MCPAgentReadiness(ctx, a.OrganizationID, w.Target)
	if err != nil || !state.Ready || state.CanStartNow {
		t.Fatalf("busy readiness: %+v %v", state, err)
	}
	second, err := x.commands.MCPWrite(ctx, b, w)
	if err != nil || second["task_id"] == id || second["status"] != "queued" {
		t.Fatalf("queued while busy: %v %v", second, err)
	}
	cancel := domain.MCPWrite{Operation: "oax_cancel_task", TaskID: id, ExpectedVersion: 2, IdempotencyKey: "stop"}
	result, err := x.commands.MCPWrite(ctx, b, cancel)
	if err != nil || result["status"] != "cancel_requested" || result["canceled"] != false {
		t.Fatalf("active cancel: %v %v", result, err)
	}
	var count int
	if err = x.r.db.QueryRow("SELECT count(*) FROM mailbox_items WHERE task_id=? AND kind='cancel' AND lane='control' AND state='pending'", id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("pending interrupt=%d err=%v", count, err)
	}
}

func TestMCPWriteRollbackBeforeCommitHasNoReceiptOrWakeup(t *testing.T) {
	x, a, _ := mcpCommandFixture(t)
	ctx := context.Background()
	broker := controlplane.NewMemoryWakeupBroker()
	wake, unsubscribe := broker.Subscribe(controlplane.AgentMailboxTopic(x.f.agentID))
	defer unsubscribe()
	commands, err := controlplane.NewCommandService(x.r, broker, x.r.now)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop before committing receipt")
	rollback := func(w domain.MCPWrite) {
		t.Helper()
		before := nativeTaskCounts(t, x.r)
		receipts := externalCount(t, x.r, "mcp_commands")
		tasks, err := x.r.ListTasks(ctx, x.f.agentID, 20)
		if err != nil {
			t.Fatal(err)
		}
		items, err := x.r.ListMailbox(ctx, x.f.agentID, 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		x.r.faultInjector = func(p FaultPoint) error {
			if p == FaultBeforeCommit {
				return stop
			}
			return nil
		}
		if result, err := commands.MCPWrite(ctx, a, w); !errors.Is(err, stop) || result != nil {
			t.Fatalf("rollback %s result=%v err=%v", w.Operation, result, err)
		}
		x.r.faultInjector = nil
		nativeTaskUnchanged(t, x.r, before)
		if externalCount(t, x.r, "mcp_commands") != receipts {
			t.Fatal("failed command acquired a receipt")
		}
		if got, err := x.r.ListTasks(ctx, x.f.agentID, 20); err != nil || !reflect.DeepEqual(got, tasks) {
			t.Fatalf("tasks changed: %v", err)
		}
		if got, err := x.r.ListMailbox(ctx, x.f.agentID, 0, 20); err != nil || !reflect.DeepEqual(got, items) {
			t.Fatalf("mailbox changed: %v", err)
		}
		select {
		case <-wake:
			t.Fatal("rollback woke worker")
		default:
		}
	}
	w := mcpDispatch()
	rollback(w)
	receipt, err := commands.MCPWrite(ctx, a, w)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("commit did not wake worker")
	}
	id := receipt["task_id"].(string)
	rollback(domain.MCPWrite{Operation: "oax_reply", TaskID: id, ExpectedVersion: 1, IdempotencyKey: "reply", Content: "follow-up"})
	rollback(domain.MCPWrite{Operation: "oax_cancel_task", TaskID: id, ExpectedVersion: 1, IdempotencyKey: "cancel"})
	task, err := x.r.GetTask(ctx, x.source)
	if err != nil {
		t.Fatal(err)
	}
	run, err := x.r.GetRunAttempt(ctx, "run-session-source")
	if err != nil {
		t.Fatal(err)
	}
	rollback(domain.MCPWrite{Operation: "oax_reply", TaskID: task.ID, ExpectedVersion: task.Version, IdempotencyKey: "linked", Content: "continue"})
	rollback(domain.MCPWrite{Operation: "oax_review_task", TaskID: task.ID, ExpectedVersion: task.Version, RunID: run.ID, RunVersion: run.Version, Decision: "accepted", IdempotencyKey: "review"})
	assertReviewKeepsExecution(t, x.r, task, run, task.Version)
	if _, err = commands.MCPWrite(ctx, a, w); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
		t.Fatal("replay woke worker")
	default:
	}
}

func TestMCPCommandScopeUsesVerifiedOrganization(t *testing.T) {
	x, a, b := mcpCommandFixture(t)
	ctx := context.Background()
	receipt, err := x.commands.MCPWrite(ctx, a, mcpDispatch())
	if err != nil {
		t.Fatal(err)
	}
	b.OrganizationID = "other-org"
	org := domain.Organization{ID: b.OrganizationID, Name: "Other", Status: domain.IdentityActive}
	if err = x.r.CreateOrganization(ctx, &org, journalEvent("other-org-created", "organization.created", b.PrincipalID, org.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err = x.r.db.Exec("UPDATE mcp_oauth_grants SET organization_id=? WHERE grant_id=?", org.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	if err = x.r.ValidateMCPGrant(ctx, b); err != nil {
		t.Fatal(err)
	}
	before := nativeTaskCounts(t, x.r)
	tasks, err := x.r.MCPTaskPage(ctx, b, MCPTaskQuery{IDs: []string{receipt["task_id"].(string)}, Limit: 1})
	if err != nil || len(tasks) != 0 {
		t.Fatalf("foreign task read: %v", err)
	}
	forged := b
	forged.OrganizationID = a.OrganizationID
	if _, err := x.r.MCPTaskPage(ctx, forged, MCPTaskQuery{Limit: 100}); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("forged organization: %v", err)
	}
	if _, err = x.commands.MCPWrite(ctx, b, mcpDispatch()); !errors.Is(err, domain.ErrAgentNotFound) {
		t.Fatalf("foreign agent: %v", err)
	}
	for _, op := range []string{"oax_reply", "oax_cancel_task", "oax_review_task"} {
		w := domain.MCPWrite{Operation: op, TaskID: receipt["task_id"].(string), IdempotencyKey: "foreign", ExpectedVersion: 1}
		switch op {
		case "oax_reply":
			w.Content = "foreign task"
		case "oax_review_task":
			w.RunID, w.RunVersion, w.Decision = "other-run", 1, "accepted"
		}
		if _, err = x.commands.MCPWrite(ctx, b, w); !errors.Is(err, domain.ErrTaskNotFound) {
			t.Fatalf("foreign task %s: %v", op, err)
		}
	}
	nativeTaskUnchanged(t, x.r, before)
}

func TestMCPCommandRejectsStaleAuthorityAndUnavailableTarget(t *testing.T) {
	x, a, b := mcpCommandFixture(t)
	ctx := context.Background()
	w := mcpDispatch()
	first, err := x.commands.MCPWrite(ctx, a, w)
	if err != nil {
		t.Fatal(err)
	}
	before := nativeTaskCounts(t, x.r)
	for _, mutate := range []func(*domain.MCPGrant){
		func(g *domain.MCPGrant) { g.AccessID = "" },
		func(g *domain.MCPGrant) { g.PrincipalID = x.f.agentPrincipal },
		func(g *domain.MCPGrant) { g.ClientID = b.ClientID },
		func(g *domain.MCPGrant) { g.OrganizationID = "other" },
	} {
		invalid := a
		mutate(&invalid)
		if _, err = x.commands.MCPWrite(ctx, invalid, w); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("accepted substituted identity: %v", err)
		}
	}
	for _, target := range []string{"auto", "router", "oaxops", "missing", "other"} {
		bad := w
		bad.Target = target
		if _, err = x.commands.MCPWrite(ctx, b, bad); err == nil {
			t.Fatalf("accepted %s", target)
		}
	}
	for _, statement := range []string{
		`UPDATE runtime_backend_registrations SET health='unavailable'`,
		`UPDATE runtime_backend_registrations SET health='healthy'; UPDATE worker_instances SET status='draining'`,
		`UPDATE worker_instances SET status='offline'`,
		`UPDATE worker_instances SET status='online'; INSERT INTO worker_commands(worker_command_id,worker_instance_id,generation,kind,state,requested_by,idempotency_key,created_at)
		SELECT 'pause',worker_instance_id,generation,'drain','pending','human-owner','pause',updated_at FROM worker_instances`,
	} {
		if _, err = x.r.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
		readiness, err := x.r.MCPAgentReadiness(ctx, b.OrganizationID, w.Target)
		if err != nil || readiness.Ready || readiness.Reason == "" {
			t.Fatalf("unavailable projection: %v %v", readiness, err)
		}
		if _, err = x.commands.MCPWrite(ctx, b, w); !errors.Is(err, domain.ErrAgentNotReady) {
			t.Fatalf("unavailable dispatch: %v", err)
		}
	}
	if replay, err := x.commands.MCPWrite(ctx, a, w); err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatalf("offline replay: %v %v", replay, err)
	}
	if _, err = x.r.db.Exec("UPDATE mcp_oauth_grants SET revoked_at=unixepoch() WHERE grant_id=?", a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = x.commands.MCPWrite(ctx, a, w); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("revoked replay: %v", err)
	}
	if _, err = x.r.db.Exec(`UPDATE web_users SET roles_json='["caller"]'`); err != nil {
		t.Fatal(err)
	}
	if _, err = x.commands.MCPWrite(ctx, b, w); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("role downgrade: %v", err)
	}
	nativeTaskUnchanged(t, x.r, before)
}

func TestMCPContinuationRequiresExplicitSameAgentContext(t *testing.T) {
	x, g, _ := mcpCommandFixture(t)
	ctx := context.Background()
	parent, err := x.r.GetTask(ctx, x.source)
	if err != nil {
		t.Fatal(err)
	}
	req := api.CreateTaskRequest{Meta: api.CommandMeta{IdempotencyKey: "context"}, SenderPrincipalID: g.PrincipalID, OrganizationID: g.OrganizationID, TargetAgentID: parent.TargetAgentID, DispatchMode: domain.DispatchModeDirect, Intent: parent.Intent, ParentTaskID: parent.ID, ContinueContext: true, Content: "follow-up"}
	child, err := x.commands.CreateTask(ctx, g.PrincipalID, req)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := x.commands.CreateTask(ctx, g.PrincipalID, req)
	if err != nil || replay.TaskID != child.TaskID {
		t.Fatalf("context replay: %v", err)
	}
	childTask, err := x.r.GetTask(ctx, child.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	// Same post-expansion text and parent are insufficient without the
	// original intent, even with a pre-existing native session.
	req.ContinueContext = false
	req.Content = childTask.Content
	if _, err = x.commands.CreateTask(ctx, g.PrincipalID, req); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("changed context replay: %v", err)
	}
	req.Meta.IdempotencyKey = "related"
	related, err := x.commands.CreateTask(ctx, g.PrincipalID, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Meta.IdempotencyKey = "other-target"
	req.TargetAgentID = "pay"
	if _, err = x.commands.CreateTask(ctx, g.PrincipalID, req); err != nil {
		t.Fatal(err)
	}
	page, err := x.r.MCPTaskPage(ctx, g, MCPTaskQuery{Limit: 100})
	if err != nil || len(page) != 4 {
		t.Fatalf("page: %d %v", len(page), err)
	}
	for _, row := range page {
		if row.ContinueContext != (row.ID == child.TaskID) {
			t.Fatal("context marker mismatch")
		}
		if row.ID == related.TaskID && (row.ParentTaskID == nil || *row.ParentTaskID != parent.ID) {
			t.Fatal("ordinary child missing")
		}
		if row.ID == parent.ID {
			children, links, err := x.r.MCPTaskLinks(ctx, g, row)
			if err != nil || len(children) != 3 || len(links) != 1 || links[0].TaskID != child.TaskID || links[0].Source != "local" {
				t.Fatalf("wrong continuations: %v", err)
			}
		}
	}
}
