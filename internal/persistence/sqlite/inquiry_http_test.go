//go:build linux

package sqlite

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/api/panel"
	cliauth "openagentx/internal/auth/cli"
	"openagentx/internal/auth/localpeer"
	"openagentx/internal/domain"
)

// Use the actual UDS peer credentials and HTTP handler, backed by an isolated
// SQLite ledger. No fixture authorizer can manufacture local-owner admission.
func inquiryHTTP(t *testing.T, x sessionFixture) func(api.CreateTaskRequest, int) api.CreateTaskResponse {
	t.Helper()
	ctx := context.Background()
	tx, err := x.r.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	err = insertJournal(ctx, tx, &domain.JournalEvent{ID: "inquiry-owner", AggregateType: "web_user", AggregateID: "external-owner", EventType: "web_user.created", ActorPrincipalID: x.f.ownerPrincipal, Payload: json.RawMessage(`{"roles":["owner"]}`), CreatedAt: repositoryTestTime})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	auth, err := cliauth.NewService(x.r, cliauth.Config{Now: func() time.Time { return repositoryTestTime }})
	if err != nil {
		t.Fatal(err)
	}
	if err = auth.EnableLocalOwner(ctx); err != nil {
		t.Fatal(err)
	}
	handler, err := panel.NewCLIHandler(x.r, x.commands, auth)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("", "oax-inquiry-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	path := filepath.Join(root, "control.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ConnContext: localpeer.ConnContext}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	t.Cleanup(func() { transport.CloseIdleConnections(); server.Close(); <-done })
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	return func(body api.CreateTaskRequest, want int) api.CreateTaskResponse {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest("POST", "http://unix/api/control/v1/tasks", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Idempotency-Key", body.Meta.IdempotencyKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err = io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("HTTP=%d want=%d body=%s", resp.StatusCode, want, raw)
		}
		var result api.CreateTaskResponse
		if want == 200 {
			if err = json.Unmarshal(raw, &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
}

func TestInquiryHTTPRejectsSelfAndFullActiveCyclesWithoutWrites(t *testing.T) {
	for _, depth := range []int{1, 2, 3} {
		t.Run(string(rune('0'+depth)), func(t *testing.T) {
			x := newSessionFixture(t)
			post := inquiryHTTP(t, x)
			root := post(inquiryRequest(x, "http-root"), 200)
			x.begin(t, root.TaskID, "http-root")
			source := x.f.agentID
			if depth >= 2 {
				p, _ := inquiryActiveSource(t, x, "pay", root.TaskID)
				source = p.TargetAgentID
				if depth == 3 {
					p, _ = inquiryActiveSource(t, x, "other", p.ID)
					source = p.TargetAgentID
				}
			}
			req := inquiryRequest(x, "http-cycle")
			req.Inquiry.FromAgentID = source // No parent hint: server must resolve it.
			before := nativeTaskCounts(t, x.r)
			post(req, 409)
			nativeTaskUnchanged(t, x.r, before)
		})
	}
}

func TestInquiryHTTPOfflineRejectsWithoutWrites(t *testing.T) {
	x := newSessionFixture(t)
	post := inquiryHTTP(t, x)
	if _, err := x.r.db.Exec(`UPDATE worker_instances SET status='offline'`); err != nil {
		t.Fatal(err)
	}
	before := nativeTaskCounts(t, x.r)
	post(inquiryRequest(x, "http-offline"), 409)
	nativeTaskUnchanged(t, x.r, before)
}
