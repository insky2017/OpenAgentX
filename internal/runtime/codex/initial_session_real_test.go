package codex

import (
	"context"
	"openagentx/internal/domain"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Opt-in official Runtime integration. Uses a new isolated CODEX_HOME and sends
// no model input, Task or turn; the caller supplies an immutable evidence root.
func TestRealCodexInitialSessionNoModel(t *testing.T) {
	root := os.Getenv("OAX_CODEX_BOOTSTRAP_ROOT")
	if root == "" {
		t.Skip("set OAX_CODEX_BOOTSTRAP_ROOT to an isolated evidence directory")
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatalf("evidence root must be new: %v", err)
	}
	home := filepath.Join(root, "home")
	workspace := filepath.Join(root, "workspace")
	for _, p := range []string{home, workspace} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"gpt-6-astra\"\napproval_policy = \"never\"\nsandbox_mode = \"danger-full-access\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	binary := os.Getenv("OAX_CODEX_BOOTSTRAP_BINARY")
	if binary == "" {
		binary = "codex"
	}
	cfg := Config{AgentID: "bootstrap", Binary: binary, WorkingDir: workspace, StateDir: filepath.Join(root, "state"), Models: []string{"gpt-6-astra"}, Environment: []string{"CODEX_HOME=" + home, "OPENAI_BASE_URL=http://127.0.0.1:1"}}
	a, err := NewAdapter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err = a.Health(ctx); err != nil {
		t.Fatal(err)
	}
	input := &domain.AgentExecutionInput{ProfileVersion: 1, WorkspaceRoot: workspace, InstructionsContent: "Isolated initial session. Do not start model work."}
	published, err := a.InitializeSession(ctx, input, func(thread string) (*domain.AgentSession, error) {
		return &domain.AgentSession{AgentID: "isolated", BackendID: "codex", ThreadID: thread, Version: 1}, nil
	})
	if err != nil {
		t.Fatalf("official initial session: %v", err)
	}
	if !a.CheckClaimReady(ctx) {
		t.Fatal("initialized session is not ready")
	}
	var read threadResponse
	if err = a.client.Call(ctx, "thread/read", map[string]any{"threadId": published.ThreadID, "includeTurns": true}, &read); err != nil || read.Thread.ID != published.ThreadID || len(read.Thread.Turns) != 0 {
		t.Fatalf("first-open thread is not durable empty history: turns=%d error=%v", len(read.Thread.Turns), err)
	}
	if err = a.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewAdapter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if err = restarted.ApplyPublishedSession(ctx, *published); err != nil {
		t.Fatal(err)
	}
	if err = restarted.Health(ctx); err != nil {
		t.Fatalf("restart could not resume same official thread: %v", err)
	}
	if restarted.ThreadID() != published.ThreadID || !restarted.CheckClaimReady(ctx) {
		t.Fatal("restart changed or lost initial thread")
	}
	read = threadResponse{}
	if err = restarted.client.Call(ctx, "thread/read", map[string]any{"threadId": published.ThreadID, "includeTurns": true}, &read); err != nil || len(read.Thread.Turns) != 0 {
		t.Fatalf("restart history changed turns=%d error=%v", len(read.Thread.Turns), err)
	}
}
