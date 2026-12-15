package sqlite_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"openagentx/internal/auth/web"
	"openagentx/internal/controlplane"
	"openagentx/internal/mcp"
	"openagentx/internal/mcpoauth"
	"openagentx/internal/persistence/sqlite"
	openruntime "openagentx/internal/runtime"
)

type fields = map[string]any

// Synchronize at subscription, without sleeps or polling the database.
type progressBroker struct {
	*controlplane.MemoryWakeupBroker
	listening chan struct{}
}

func (b *progressBroker) Subscribe(topic string) (<-chan struct{}, func()) {
	ch, stop := b.MemoryWakeupBroker.Subscribe(topic)
	select {
	case b.listening <- struct{}{}:
	default:
	}
	return ch, stop
}

func TestMCPProgressHTTP(t *testing.T) {
	ctx := context.Background()
	f := sqlite.NewMCPHTTPFixture(t)
	const issuer = "https://example.com"
	auth, err := mcpoauth.New(ctx, f.Repo, web.NewManager(web.Config{Store: f.Repo}), issuer)
	if err != nil {
		t.Fatal(err)
	}
	broker := &progressBroker{controlplane.NewMemoryWakeupBroker(), make(chan struct{}, 1)}
	commands, err := controlplane.NewCommandService(f.Repo, broker, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := mcp.New(ctx, issuer, auth, f.Repo, commands)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client := server.Client()
	client.Timeout = 6 * time.Second

	type reply struct {
		status int
		out    fields
	}
	call := func(name string, args fields) reply {
		raw, _ := json.Marshal(fields{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": fields{"name": "oax_" + name, "arguments": args}})
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/mcp", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+f.Bearer)
		resp, err := client.Do(req)
		if err != nil {
			t.Error(err)
			return reply{}
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Error(err)
			return reply{}
		}
		for _, private := range []string{f.Bearer, "DO_NOT_EXPORT", "old-thread", "fencing_token", "provider_session_id", "session_token"} {
			if bytes.Contains(body, []byte(private)) {
				t.Error("private data in MCP response")
				return reply{}
			}
		}
		if resp.StatusCode != http.StatusOK {
			if bytes.Contains(body, []byte("structuredContent")) {
				t.Error("data after revocation")
			}
			return reply{status: resp.StatusCode}
		}
		var rpc struct {
			Result struct {
				Out     fields `json:"structuredContent"`
				IsError bool   `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		var text fields
		if json.Unmarshal(body, &rpc) != nil || rpc.Result.IsError || len(rpc.Result.Content) != 1 ||
			json.Unmarshal([]byte(rpc.Result.Content[0].Text), &text) != nil || !reflect.DeepEqual(text, rpc.Result.Out) {
			t.Errorf("invalid %s response: %v", name, rpc.Result.Out["code"])
			return reply{}
		}
		return reply{status: resp.StatusCode, out: rpc.Result.Out}
	}
	receipt := call("dispatch", fields{"target": "quote", "intent": "query", "content": "test", "idempotency_key": "one"}).out
	id, ok := receipt["task_id"].(string)
	if !ok {
		t.Fatal("no dispatch receipt")
	}
	get := fields{"task_id": id}
	queued := call("get_task", get).out
	if queued["status"] != "queued" || queued["run_status"] != nil || queued["execution"].(fields)["execution_confirmed"] != false {
		t.Fatal("queued task misrepresented")
	}
	f.Start(t, id)
	first := call("wait_task", fields{"task_id": id, "return_on_progress": true, "timeout_seconds": 2}).out
	if first["wait_reason"] != "progress" || first["run_status"] != "running" || first["execution"].(fields)["activity_count"] != float64(1) {
		t.Fatal("missing confirmation")
	}
	cursor := first["execution"].(fields)["activity_sequence"]
	f.Emit(t, "heartbeat", "turn.heartbeat", json.RawMessage(`{"has_output":true}`))
	f.Emit(t, "empty", "turn.output", json.RawMessage(`{"text":" ","has_output":true}`))
	timed := call("wait_task", fields{"task_id": id, "after_activity_sequence": cursor, "timeout_seconds": 1}).out
	if timed["timed_out"] != true || timed["status"] != "running" || timed["execution"].(fields)["activity_sequence"] != cursor {
		t.Fatal("heartbeat, empty output or timeout changed work")
	}
	// Drain the previous timed wait's subscription notice.
	select {
	case <-broker.listening:
	default:
		t.Fatal("timed wait did not subscribe")
	}
	asyncWait := func(args fields) <-chan reply {
		res := make(chan reply, 1)
		go func() { res <- call("wait_task", args) }()
		select {
		case <-broker.listening:
		case <-time.After(2 * time.Second):
			t.Fatal("wait did not subscribe")
		}
		return res
	}
	pending := asyncWait(fields{"task_id": id, "after_activity_sequence": cursor, "timeout_seconds": 4})
	f.Emit(t, "output", "turn.output", json.RawMessage(`{"text":"DO_NOT_EXPORT /private/DO_NOT_EXPORT","has_output":true}`))
	broker.Publish(controlplane.AgentProgressTopic("quote"))
	progress := (<-pending).out
	if progress["wait_reason"] != "progress" || progress["timed_out"] != false || progress["execution"].(fields)["activity_count"] != float64(2) {
		t.Fatal("missed progress")
	}
	f.Emit(t, "bad-step", "agy.step_update", json.RawMessage(`{"status":"running"}`))
	f.Emit(t, "unconfirmed-step", "agy.step_update", json.RawMessage(`{"stage":"step_update","text":"diagnostic","has_output":true}`))
	f.Emit(t, "step", "agy.step_update", json.RawMessage(`{"stage":"step_update","status":"running"}`))
	page := call("list_tasks", fields{"limit": 100}).out["tasks"].([]any)
	var found bool
	for _, item := range page {
		row := item.(fields)
		if row["task_id"] == id {
			found = row["execution"].(fields)["activity_count"] == float64(3) && row["run_status"] == "running"
		}
	}
	if !found {
		t.Fatal("missing batched progress")
	}
	f.Finish(t, openruntime.TurnResult{Status: openruntime.TurnResultUncertain, Error: "DO_NOT_EXPORT", Termination: openruntime.NewTermination(openruntime.TerminationNativeInterrupt, time.Now())})
	final := call("wait_task", get).out
	if final["status"] != "uncertain" || final["wait_reason"] != "terminal" || final["termination"].(fields)["actor_known"] != false || final["error_detail"].(fields)["code"] != "NATIVE_INTERRUPT" {
		t.Fatal("wrong or attributed interruption")
	}
	args := fields{"task_id": id, "expected_version": final["version"], "content": "new query", "idempotency_key": "follow"}
	child := call("reply", args).out
	if child["new_task"] != true || !reflect.DeepEqual(child, call("reply", args).out) {
		t.Fatal("reply did not replay")
	}
	parent := call("get_task", get).out
	links := parent["continuations"].([]any)
	if parent["status"] != "uncertain" || parent["version"] != final["version"] || len(links) != 1 || links[0].(fields)["task_id"] != child["task_id"] {
		t.Fatal("parent history changed or link missing")
	}
	childID := child["task_id"].(string)
	f.Start(t, childID)
	f.Finish(t, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, Result: "partial [TRUNCATED]", ResultTruncated: true})
	cut := call("get_task", fields{"task_id": childID}).out
	if cut["status"] != "uncertain" || cut["result_truncated"] != true || cut["delivery"].(fields)["final_reply_received"] != false || cut["delivery"].(fields)["result_truncated"] != true {
		t.Fatal("truncated result reported complete")
	}
	routeID, routedTask := f.Route(t)
	f.Start(t, routedTask)
	route := call("wait_task", fields{"task_id": routeID, "after_activity_sequence": 0, "timeout_seconds": 2}).out
	routed := route["children"].([]any)[0].(fields)
	if route["wait_reason"] != "progress" || route["activity_sequence"] != routed["execution"].(fields)["activity_sequence"] || routed["task_id"] != routedTask {
		t.Fatal("route missed confirmed progress")
	}
	f.Finish(t, openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, Result: "verified", FinalReply: true})
	completed := call("wait_task", fields{"task_id": routeID, "timeout_seconds": 2}).out
	if completed["wait_reason"] != "terminal" || completed["children"].([]any)[0].(fields)["delivery"].(fields)["final_reply_received"] != true {
		t.Fatal("route lost delivery")
	}
	queuedAgain := call("dispatch", fields{"target": "quote", "intent": "query", "content": "test", "idempotency_key": "two"}).out
	pending = asyncWait(fields{"task_id": queuedAgain["task_id"], "timeout_seconds": 4})
	f.Revoke(t)
	if res := <-pending; res.status != http.StatusUnauthorized {
		t.Fatalf("wait did not stop on revocation: %d", res.status)
	}
	if res := call("get_task", get); res.status != http.StatusUnauthorized {
		t.Fatal("revoked bearer accepted")
	}
}
