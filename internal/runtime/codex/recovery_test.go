package codex

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

// Simulate a restarted Worker using a real Linux process group and writer
// FLOCK. The persisted run is a fixture, not a provider/model end-to-end run.
func TestRestoredRecoveryRequiresExitedProcessReleasedWriterAndExactRun(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "thread-writer-locks"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Binary: "/bin/true", Models: []string{"test-model"}, DiscoverModels: true, StateDir: t.TempDir(), Environment: []string{"CODEX_HOME=" + home}}
	old, err := NewAdapter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sleep", "90")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	ref, _, err := readIdentity(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	old.state = SessionState{State: "running", ThreadID: "test-thread", TurnID: "test-turn", TaskID: "test-task", RunID: "test-run", PID: ref.PID, ProcessStart: ref.StartTime}
	if err = old.writeStateLocked(); err != nil {
		t.Fatal(err)
	}
	loaded, err := NewAdapter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = loaded.Descriptor(ctx); err != nil || loaded.process != nil {
		t.Fatalf("startup unexpectedly opened a host: %v", err)
	}
	obs := loaded.InspectRecovery(ctx)
	if !obs.Unresolved || obs.Eligible || obs.Process != "alive" {
		t.Fatalf("live lost host accepted: %+v", obs)
	}
	lock, err := os.OpenFile(filepath.Join(home, "thread-writer-locks", "test-thread.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if obs = loaded.InspectRecovery(ctx); obs.Process != "exited" || obs.Eligible {
		t.Fatalf("live writer accepted: %+v", obs)
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	// A detached tool can survive the old host in a different process group.
	child := exec.Command("/bin/sleep", "90")
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill() })
	childID, _, err := readIdentity(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	loaded.state.RecoveryChildren = []processIdentity{childID}
	if observation := loaded.InspectRecovery(ctx); observation.Eligible {
		t.Fatal("living detached descendant accepted")
	}
	if err = child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	if obs = loaded.InspectRecovery(ctx); !obs.Eligible || obs.Thread != "writer_released" {
		t.Fatalf("stopped host was not eligible: %+v", obs)
	}
	history := filepath.Join(cfg.StateDir, "tasks", "test-task.json")
	oldHistory, err := os.ReadFile(history)
	if err != nil {
		t.Fatal(err)
	}
	r := RecoveryReceipt{RecoveryTarget: obs.RecoveryTarget, PrincipalID: "owner", AgentID: "test-agent", WorkerID: "test-worker", Generation: 1, BackendID: "local"}
	wrong := r
	wrong.RunID = "another-run"
	if _, err := loaded.ConfirmRecovery(ctx, wrong); err == nil {
		t.Fatal("different Run passed CAS")
	}
	// Fail the real atomic rename, then retry from the same unresolved state.
	backup := loaded.StatePath() + ".bak"
	if err = os.Rename(loaded.StatePath(), backup); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(loaded.StatePath(), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = loaded.ConfirmRecovery(ctx, r); err == nil || !loaded.InspectRecovery(ctx).Unresolved {
		t.Fatal("failed persistence opened admission")
	}
	if err = os.Remove(loaded.StatePath()); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(backup, loaded.StatePath()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	receipts := make(chan RecoveryReceipt, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			after, err := loaded.ConfirmRecovery(ctx, r)
			if err != nil || after.Unresolved || after.LastRecovery == nil {
				t.Errorf("confirm: %+v %v", after, err)
				return
			}
			receipts <- *after.LastRecovery
		}()
	}
	wg.Wait()
	close(receipts)
	first, second := <-receipts, <-receipts
	if first != second || first.RunID != r.RunID || first.ConfirmedAt.IsZero() {
		t.Fatalf("different confirmations: %+v %+v", first, second)
	}
	fresh, err := NewAdapter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	after := fresh.InspectRecovery(ctx)
	currentHistory, err := os.ReadFile(history)
	if err != nil || after.Unresolved || after.LastRecovery == nil || !after.LastRecovery.ConfirmedAt.Equal(first.ConfirmedAt) || !bytes.Equal(oldHistory, currentHistory) {
		t.Fatalf("restart/mirror mismatch: %+v %v", after, err)
	}
}
