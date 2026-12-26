package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"openagentx/internal/domain"
)

// Opt in to a real, isolated managed daemon. No account or model turn needed.
func TestRealSharedDaemon(t *testing.T) {
	if os.Getenv("OAX_TEST_SHARED_DAEMON") != "1" {
		t.Skip("set OAX_TEST_SHARED_DAEMON=1 for the isolated Codex daemon test")
	}
	root, err := os.MkdirTemp("", "oax-shared-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	home := filepath.Join(root, ".codex")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:2")
	// Run the official server as a child so no persistent updater is installed.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", "app-server", "--listen", "unix://", "--managed-daemon")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "CODEX_HOME=" + home, "CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED=1", "OPENAI_BASE_URL=http://127.0.0.1:1"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	endpoint, err := DaemonEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	var front *RPCClient
	for {
		front, err = DialRPC(ctx, endpoint)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer front.Close()
	if err = front.Initialize(ctx, "oax_test_front"); err != nil {
		t.Fatal(err)
	}
	var workers []*Adapter
	for _, id := range []string{"alpha", "beta"} {
		var response threadResponse
		if err = front.Call(ctx, "thread/start", map[string]any{"cwd": root, "sandbox": "read-only", "model": "gpt-5"}, &response); err != nil {
			t.Fatal(err)
		}
		tid := response.Thread.ID
		if tid == "" {
			t.Fatal("empty thread")
		}
		// Codex defers empty history persistence until the first metadata write.
		if err = front.Call(ctx, "thread/name/set", map[string]any{"threadId": tid, "name": id}, nil); err != nil {
			t.Fatal(err)
		}
		a, err := NewAdapter(Config{AgentID: id, ThreadID: tid, StateDir: filepath.Join(root, id), WorkingDir: root, Endpoint: endpoint, Models: []string{"gpt-5"}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if !a.closed {
				_ = a.Close()
			}
		}()
		if err = a.Health(ctx); err != nil {
			t.Fatal(err)
		}
		if a.process != nil || a.listener != nil || a.State().PID != front.daemonPID || !a.CheckClaimReady(ctx) {
			t.Fatal("worker did not join the existing daemon")
		}
		if err = VerifyManagedSocket(ctx, a.config.StateDir, endpoint, a.State().PID); err != nil {
			t.Fatal(err)
		}
		if err = VerifyManagedSocket(ctx, a.config.StateDir, endpoint, a.State().PID+1); err == nil {
			t.Fatal("accepted stale PID")
		}
		if env, target, err := a.NetworkProbeEnvironment(ctx, domain.NetworkInherit); err != nil || target != "http://127.0.0.1:1" || !slices.Contains(env, "OPENAGENTX_CODEX_DAEMON_ENDPOINT="+endpoint) {
			t.Fatal("missing shared daemon network evidence", err)
		}
		if _, err = a.CloneForNetworkProbe(domain.NetworkPolicy{Mode: domain.NetworkDirect}); err == nil {
			t.Fatal("accepted direct networking on a shared daemon")
		}
		workers = append(workers, a)
	}
	if err = workers[0].Close(); err != nil {
		t.Fatal(err)
	}
	if workers[0].ThreadID() == workers[1].ThreadID() || !workers[1].CheckClaimReady(ctx) {
		t.Fatal("second Worker affected by first Worker's close")
	}
	if status, err := joinedStatus(ctx, front, workers[0].ThreadID()); err != nil || status != "idle" {
		t.Fatal("foreground lost original thread", err)
	}
}
