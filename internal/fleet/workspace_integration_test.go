package fleet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

const integrationSentinelSeconds = "86400"

func TestIsolatedTmuxTerminalCapabilityLabelDoesNotChangeLivePane(t *testing.T) {
	ctx, runner := isolatedTmux(t)
	manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", WorkerConfig: "/tmp/quote.yaml", Enabled: true}}}
	label := "OAX 状态 Console · 原生交互终端尚未适配"
	workspace := Workspace{Runner: runner,
		ConsoleCommand: func(string) []string { return []string{"sleep", integrationSentinelSeconds} },
		PaneLabel:      func(string) string { return label },
	}
	if _, err := workspace.Reconcile(ctx, manifest); err != nil {
		t.Fatal(err)
	}
	windows, err := workspace.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	window, ok := findWindowByName(windows, "quote")
	if !ok {
		t.Fatal("Agent pane is missing")
	}
	for name, want := range map[string]string{"pane-border-status": "top", "pane-border-format": label} {
		output, err := runner.Run(ctx, "show-options", "-w", "-v", "-t", window.ID, name)
		if err != nil || strings.TrimSpace(output) != want {
			t.Fatalf("%s=%q err=%v", name, output, err)
		}
	}
	pid, err := runner.Run(ctx, "display-message", "-p", "-t", window.ID+".0", "#{pane_pid}")
	if err != nil {
		t.Fatal(err)
	}
	workspace.PaneLabel = func(string) string { return "Codex 受管原生终端" }
	workspace.RespawnDead = true
	if _, err := workspace.Reconcile(ctx, manifest); err != nil {
		t.Fatal(err)
	}
	after, err := runner.Run(ctx, "display-message", "-p", "-t", window.ID+".0", "#{pane_pid}")
	if err != nil || after != pid {
		t.Fatalf("live process changed: %q -> %q (%v)", pid, after, err)
	}
	output, err := runner.Run(ctx, "show-options", "-w", "-v", "-t", window.ID, "pane-border-format")
	if err != nil || strings.TrimSpace(output) != label {
		t.Fatalf("live pane mislabeled: %q (%v)", output, err)
	}
}

func isolatedTmux(t *testing.T) (context.Context, ExecRunner) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	server := fmt.Sprintf("openagentx-adr008-task05-%d-%d", os.Getpid(), time.Now().UnixNano())
	runner := ExecRunner{SocketName: server}
	t.Cleanup(func() {
		_, _ = runner.Run(context.Background(), "kill-server")
	})
	return context.Background(), runner
}

func createManagedIntegrationWindow(t *testing.T, ctx context.Context, runner ExecRunner, session, name, agentID string) string {
	t.Helper()
	var output string
	var err error
	if session == SessionName && name == OverviewWindow {
		output, err = runner.Run(ctx, "new-session", "-d", "-P", "-F", "#{window_id}", "-s", session, "-n", name)
	} else {
		output, err = runner.Run(ctx, "new-window", "-d", "-P", "-F", "#{window_id}", "-t", "="+session, "-n", name, "sleep", integrationSentinelSeconds)
	}
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(output)
	for _, args := range [][]string{
		{"set-option", "-w", "-t", id, "pane-base-index", "0"},
		{"set-option", "-w", "-t", id, ManagedOption, "1"},
	} {
		if _, err := runner.Run(ctx, args...); err != nil {
			t.Fatal(err)
		}
	}
	if agentID == "" {
		if _, err := runner.Run(ctx, "set-option", "-w", "-u", "-t", id, AgentIDOption); err != nil {
			t.Fatal(err)
		}
	} else if _, err := runner.Run(ctx, "set-option", "-w", "-t", id, AgentIDOption, agentID); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestIsolatedTmuxReconcilePreservesPaneZeroOneTwoAndIgnoresOldAgentx(t *testing.T) {
	ctx, runner := isolatedTmux(t)
	overviewID := createManagedIntegrationWindow(t, ctx, runner, SessionName, OverviewWindow, "")
	if _, err := runner.Run(ctx, "split-window", "-d", "-t", overviewID); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(ctx, "split-window", "-d", "-t", overviewID); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(ctx, "new-session", "-d", "-s", "agentx", "-n", "quote"); err != nil {
		t.Fatal(err)
	}

	manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", IdentityFile: "quote.identity.yaml", WorkerConfig: "quote.worker.yaml"}}}
	workspace := Workspace{Runner: runner, ConsoleCommand: func(string) []string { return []string{"sleep", integrationSentinelSeconds} }}
	report, err := workspace.Reconcile(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(report.Created, []string{"quote"}) || !reflect.DeepEqual(report.Reused, []string{"overview"}) {
		t.Fatalf("unexpected report: %+v", report)
	}
	windows, err := workspace.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("OAX inspection included another session: %+v", windows)
	}
	for _, window := range windows {
		switch window.Name {
		case OverviewWindow:
			if !reflect.DeepEqual(window.PaneIndices, []int{0, 1, 2}) || window.AgentID.Set {
				t.Fatalf("overview panes/markers changed: %+v", window)
			}
		case "quote":
			if !window.HasPane(0) || !window.Managed.Set || window.AgentID.Value != "quote" {
				t.Fatalf("Agent window is not compatible: %+v", window)
			}
		default:
			t.Fatalf("unexpected OAX window: %+v", window)
		}
	}
}

func TestIsolatedTmuxCreatesOAXWithoutMigratingExistingAgentx(t *testing.T) {
	ctx, runner := isolatedTmux(t)
	if _, err := runner.Run(ctx, "new-session", "-d", "-s", "agentx", "-n", "legacy-window"); err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", IdentityFile: "a", WorkerConfig: "b"}}}
	workspace := Workspace{Runner: runner, ConsoleCommand: func(string) []string { return []string{"sleep", integrationSentinelSeconds} }}
	report, err := workspace.Reconcile(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !report.SessionCreated || !reflect.DeepEqual(report.Created, []string{"overview", "quote"}) {
		t.Fatalf("unexpected independent OAX report: %+v", report)
	}
	legacy, err := runner.Run(ctx, "list-windows", "-t", "=agentx", "-F", "#{window_name}")
	if err != nil || strings.TrimSpace(legacy) != "legacy-window" {
		t.Fatalf("legacy agentx workspace changed: output=%q err=%v", legacy, err)
	}
}

func TestIsolatedTmuxPrependsManagedWindowsWithoutTakingOverExistingOAX(t *testing.T) {
	ctx, runner := isolatedTmux(t)
	firstOutput, err := runner.Run(ctx, "new-session", "-d", "-P", "-F", "#{window_id}", "-s", SessionName, "-n", "user-first")
	if err != nil {
		t.Fatal(err)
	}
	firstID := strings.TrimSpace(firstOutput)
	if _, err := runner.Run(ctx, "split-window", "-d", "-t", firstID); err != nil {
		t.Fatal(err)
	}
	secondOutput, err := runner.Run(ctx, "new-window", "-d", "-P", "-F", "#{window_id}", "-t", "="+SessionName, "-n", "user-second")
	if err != nil {
		t.Fatal(err)
	}
	secondID := strings.TrimSpace(secondOutput)
	if _, err := runner.Run(ctx, "select-window", "-t", secondID); err != nil {
		t.Fatal(err)
	}

	activeWindowID := func() string {
		t.Helper()
		output, err := runner.Run(ctx, "list-windows", "-t", "="+SessionName, "-F", "#{window_id} #{window_active}")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[1] == "1" {
				return fields[0]
			}
		}
		t.Fatalf("active OAX window missing from %q", output)
		return ""
	}
	if active := activeWindowID(); active != secondID {
		t.Fatalf("failed to establish active user window: got %s want %s", active, secondID)
	}

	manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", IdentityFile: "a", WorkerConfig: "b"}}}
	workspace := Workspace{Runner: runner, ConsoleCommand: func(string) []string { return []string{"sleep", integrationSentinelSeconds} }}
	report, err := workspace.Reconcile(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if report.SessionCreated || !reflect.DeepEqual(report.Created, []string{"overview", "quote"}) ||
		!reflect.DeepEqual(report.Unmanaged, []string{"user-first", "user-second"}) {
		t.Fatalf("unexpected report: %+v", report)
	}
	windows, err := workspace.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gotNames := make([]string, 0, len(windows))
	for _, window := range windows {
		gotNames = append(gotNames, window.Name)
	}
	if !reflect.DeepEqual(gotNames, []string{"overview", "quote", "user-first", "user-second"}) {
		t.Fatalf("unexpected OAX window order: %v", gotNames)
	}
	first, ok := windowByID(windows, firstID)
	if !ok || first.Name != "user-first" || !reflect.DeepEqual(first.PaneIndices, []int{0, 1}) || first.Managed.Set || first.AgentID.Set {
		t.Fatalf("first user window changed: %+v", first)
	}
	second, ok := windowByID(windows, secondID)
	if !ok || second.Name != "user-second" || !reflect.DeepEqual(second.PaneIndices, []int{0}) || second.Managed.Set || second.AgentID.Set {
		t.Fatalf("second user window changed: %+v", second)
	}
	if active := activeWindowID(); active != secondID {
		t.Fatalf("Reconcile switched active user window: got %s want %s", active, secondID)
	}
}

func TestIsolatedTmuxStartsConsoleOnlyAfterPaneAndMarkersAreVerified(t *testing.T) {
	ctx, runner := isolatedTmux(t)
	evidencePath := filepath.Join(t.TempDir(), "console-started.txt")
	helperPath := filepath.Join(t.TempDir(), "record-console-preconditions.sh")
	helper := `#!/bin/sh
{
  tmux list-panes -t '=OAX:=quote' -F '#{pane_index}'
  tmux show-options -w -v -t '=OAX:=quote' @openagentx_managed
  tmux show-options -w -v -t '=OAX:=quote' @openagentx_agent_id
} > "$1"
`
	if err := os.WriteFile(helperPath, []byte(helper), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", IdentityFile: "a", WorkerConfig: "b"}}}
	workspace := Workspace{Runner: runner, ConsoleCommand: func(string) []string { return []string{helperPath, evidencePath} }}
	if _, err := workspace.Reconcile(ctx, manifest); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var evidence []byte
	for time.Now().Before(deadline) {
		evidence, _ = os.ReadFile(evidencePath)
		if string(evidence) == "0\n1\nquote\n" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if string(evidence) != "0\n1\nquote\n" {
		t.Fatalf("Console observed invalid startup preconditions: %q", evidence)
	}

	windows, err := workspace.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	quote, ok := findWindowByName(windows, "quote")
	if !ok || !quote.HasPane(0) {
		t.Fatalf("Console exit removed its remain-on-exit window: %+v", windows)
	}
	deadline = time.Now().Add(3 * time.Second)
	var dead string
	for time.Now().Before(deadline) {
		dead, err = runner.Run(ctx, "list-panes", "-t", quote.ID, "-F", "#{pane_dead}")
		if err == nil && strings.TrimSpace(dead) == "1" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || strings.TrimSpace(dead) != "1" {
		t.Fatalf("Console helper pane was not retained after exit: dead=%q err=%v", dead, err)
	}
}

func TestIsolatedTmuxExplicitlyRecoversCompatibleDeadPaneZeroAndPreservesAuxiliaryPanes(t *testing.T) {
	ctx, runner := isolatedTmux(t)
	manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", WorkerConfig: "/tmp/quote.yaml", Enabled: true}}}
	initial := Workspace{Runner: runner, ConsoleCommand: func(string) []string { return []string{"sleep", integrationSentinelSeconds} }}
	if _, err := initial.Reconcile(ctx, manifest); err != nil {
		t.Fatal(err)
	}
	windows, err := initial.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	quote, ok := findWindowByName(windows, "quote")
	if !ok {
		t.Fatalf("quote window missing: %+v", windows)
	}
	for range 2 {
		if _, err := runner.Run(ctx, "split-window", "-d", "-t", quote.ID, "sleep", integrationSentinelSeconds); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runner.Run(ctx, "respawn-pane", "-k", "-t", quote.ID+".0", "--", "sh", "-c", "exit 0"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		windows, err = initial.Inspect(ctx)
		if err == nil {
			quote, ok = findWindowByName(windows, "quote")
			if ok && quote.PaneZeroSeen && quote.PaneZeroDead {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ok || !quote.PaneZeroDead {
		t.Fatalf("pane 0 did not become dead: %+v err=%v", quote, err)
	}

	recovering := Workspace{Runner: runner, RespawnDead: true, ConsoleCommand: func(string) []string { return []string{"sleep", integrationSentinelSeconds} }}
	report, err := recovering.Reconcile(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(report.Respawned, []string{"quote"}) {
		t.Fatalf("report=%+v", report)
	}
	quote = requireIntegrationWindow(t, ctx, recovering, quote.ID)
	if quote.PaneZeroDead || !reflect.DeepEqual(quote.PaneIndices, []int{0, 1, 2}) {
		t.Fatalf("recovered topology=%+v", quote)
	}

	report, err = recovering.Reconcile(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Respawned) != 0 || !reflect.DeepEqual(report.Reused, []string{"overview", "quote"}) {
		t.Fatalf("live pane was not reused: %+v", report)
	}
}

func TestIsolatedTmuxConsoleSessionExitDoesNotTerminateIndependentWorker(t *testing.T) {
	worker := exec.Command("sleep", integrationSentinelSeconds)
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = worker.Process.Kill()
		_, _ = worker.Process.Wait()
	})

	ctx, runner := isolatedTmux(t)
	manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", WorkerConfig: "/tmp/quote.yaml", Enabled: true}}}
	workspace := Workspace{Runner: runner, ConsoleCommand: func(string) []string { return []string{"sh", "-c", "exit 0"} }}
	if _, err := workspace.Reconcile(ctx, manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(ctx, "kill-server"); err != nil {
		t.Fatal(err)
	}
	if err := worker.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("independent Worker stopped with Console/tmux: %v", err)
	}
}

func TestIsolatedTmuxPreservesIrrelevantUnmanagedDuplicateNamesWithoutPaneZero(t *testing.T) {
	ctx, runner := isolatedTmux(t)
	createManagedIntegrationWindow(t, ctx, runner, SessionName, OverviewWindow, "")
	for range 2 {
		output, err := runner.Run(ctx, "new-window", "-d", "-P", "-F", "#{window_id}", "-t", "="+SessionName, "-n", "scratch", "sleep", integrationSentinelSeconds)
		if err != nil {
			t.Fatal(err)
		}
		windowID := strings.TrimSpace(output)
		if _, err := runner.Run(ctx, "set-option", "-w", "-t", windowID, "pane-base-index", "1"); err != nil {
			t.Fatal(err)
		}
	}

	manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", IdentityFile: "a", WorkerConfig: "b"}}}
	workspace := Workspace{Runner: runner, ConsoleCommand: func(string) []string { return []string{"sleep", integrationSentinelSeconds} }}
	report, err := workspace.Reconcile(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(report.Unmanaged, []string{"scratch", "scratch"}) {
		t.Fatalf("duplicate unmanaged windows were not preserved in report: %+v", report)
	}
	windows, err := workspace.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	quote, ok := findWindowByName(windows, "quote")
	if !ok {
		t.Fatalf("created Agent window missing: %+v", windows)
	}
	attachRunner := runner
	attachRunner.CurrentTarget = quote.ID + ".0"
	location, err := (Workspace{Runner: attachRunner}).PreflightAttach(ctx)
	if err != nil || location.BoundAgentID != "quote" {
		t.Fatalf("irrelevant unmanaged windows blocked Attach: location=%+v err=%v", location, err)
	}
}

func TestIsolatedTmuxBindCurrentPreservesPanesAndRequiresConfirmation(t *testing.T) {
	ctx, runner := isolatedTmux(t)
	createManagedIntegrationWindow(t, ctx, runner, SessionName, OverviewWindow, "")
	output, err := runner.Run(ctx, "new-window", "-d", "-P", "-F", "#{window_id}", "-t", "="+SessionName, "-n", "scratch", "sleep", integrationSentinelSeconds)
	if err != nil {
		t.Fatal(err)
	}
	windowID := strings.TrimSpace(output)
	if _, err := runner.Run(ctx, "set-option", "-w", "-t", windowID, "pane-base-index", "0"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := runner.Run(ctx, "split-window", "-d", "-t", windowID); err != nil {
			t.Fatal(err)
		}
	}

	currentRunner := runner
	currentRunner.CurrentTarget = windowID + ".0"
	workspace := Workspace{Runner: currentRunner, PaneLabel: NativeTerminalLabel}
	assertLabel := func(want string) {
		t.Helper()
		label, err := runner.Run(ctx, "show-options", "-w", "-v", "-t", windowID, "pane-border-format")
		if err != nil || strings.TrimSpace(label) != want {
			t.Fatalf("native label=%q want %q err=%v", label, want, err)
		}
	}
	location, err := workspace.PreflightAttach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := workspace.BindCurrent(ctx, location, "quote", false)
	if err != nil || result.Status != BindingCreated || !result.Mutated || result.OriginalName != "scratch" || result.CurrentName != "quote" {
		t.Fatalf("initial real tmux binding failed: result=%+v err=%v", result, err)
	}
	quote := requireIntegrationWindow(t, ctx, workspace, windowID)
	if quote.Name != "quote" || quote.Managed != (OptionValue{Set: true, Value: "1"}) || quote.AgentID != (OptionValue{Set: true, Value: "quote"}) || !reflect.DeepEqual(quote.PaneIndices, []int{0, 1, 2}) {
		t.Fatalf("initial binding changed name/markers/panes incorrectly: %+v", quote)
	}
	assertLabel("OAX · quote · Codex 原生终端")

	location, err = workspace.PreflightAttach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err = workspace.BindCurrent(ctx, location, "quote", false)
	if err != nil || result.Status != BindingReused || result.Mutated {
		t.Fatalf("same-Agent real tmux binding was not idempotent: result=%+v err=%v", result, err)
	}
	if unchanged := requireIntegrationWindow(t, ctx, workspace, windowID); !reflect.DeepEqual(unchanged, quote) {
		t.Fatalf("idempotent binding mutated real tmux state: before=%+v after=%+v", quote, unchanged)
	}
	assertLabel("OAX · quote · Codex 原生终端")

	location, err = workspace.PreflightAttach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err = workspace.BindCurrent(ctx, location, "risk", false)
	var confirmation *ConfirmationRequiredError
	if !errors.As(err, &confirmation) || result.Status != BindingConfirmationRequired || result.Mutated {
		t.Fatalf("different-Agent binding did not require confirmation: result=%+v err=%v", result, err)
	}
	if unchanged := requireIntegrationWindow(t, ctx, workspace, windowID); !reflect.DeepEqual(unchanged, quote) {
		t.Fatalf("unconfirmed binding mutated real tmux state: before=%+v after=%+v", quote, unchanged)
	}
	assertLabel("OAX · quote · Codex 原生终端")

	result, err = workspace.BindCurrent(ctx, location, "risk", true)
	if err != nil || result.Status != BindingCreated || !result.Mutated || result.OriginalName != "quote" || result.CurrentName != "risk" {
		t.Fatalf("confirmed real tmux rebinding failed: result=%+v err=%v", result, err)
	}
	risk := requireIntegrationWindow(t, ctx, workspace, windowID)
	if risk.Name != "risk" || risk.Managed != (OptionValue{Set: true, Value: "1"}) || risk.AgentID != (OptionValue{Set: true, Value: "risk"}) || !reflect.DeepEqual(risk.PaneIndices, []int{0, 1, 2}) {
		t.Fatalf("confirmed rebinding changed name/markers/panes incorrectly: %+v", risk)
	}
	assertLabel("OAX · risk · Codex 原生终端")
}

func TestIsolatedTmuxAttachRejectsWrongPaneAndMissingPaneZero(t *testing.T) {
	t.Run("wrong pane", func(t *testing.T) {
		ctx, runner := isolatedTmux(t)
		windowID := createManagedIntegrationWindow(t, ctx, runner, SessionName, OverviewWindow, "")
		if _, err := runner.Run(ctx, "rename-window", "-t", windowID, "quote"); err != nil {
			t.Fatal(err)
		}
		if _, err := runner.Run(ctx, "set-option", "-w", "-t", windowID, AgentIDOption, "quote"); err != nil {
			t.Fatal(err)
		}
		if _, err := runner.Run(ctx, "split-window", "-d", "-t", windowID); err != nil {
			t.Fatal(err)
		}
		wrongPaneRunner := runner
		wrongPaneRunner.CurrentTarget = windowID + ".1"
		if _, err := (Workspace{Runner: wrongPaneRunner}).PreflightAttach(ctx); err == nil || !strings.Contains(err.Error(), ".1") {
			t.Fatalf("wrong pane was not rejected clearly: %v", err)
		}
	})

	t.Run("missing pane zero", func(t *testing.T) {
		ctx, runner := isolatedTmux(t)
		windowID := createManagedIntegrationWindow(t, ctx, runner, SessionName, OverviewWindow, "")
		if _, err := runner.Run(ctx, "set-option", "-w", "-t", windowID, "pane-base-index", "1"); err != nil {
			t.Fatal(err)
		}
		manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", IdentityFile: "a", WorkerConfig: "b"}}}
		workspace := Workspace{Runner: runner, ConsoleCommand: func(string) []string { return []string{"sleep", integrationSentinelSeconds} }}
		if err := workspace.Preflight(ctx, manifest); err == nil || !strings.Contains(err.Error(), "pane 0") {
			t.Fatalf("missing pane zero was not rejected: %v", err)
		}
	})
}

func TestIsolatedTmuxRejectsDuplicateNameAndMarkerBeforeReconcileMutation(t *testing.T) {
	for name, configure := range map[string]func(t *testing.T, ctx context.Context, runner ExecRunner){
		"duplicate name": func(t *testing.T, ctx context.Context, runner ExecRunner) {
			createManagedIntegrationWindow(t, ctx, runner, SessionName, "quote", "quote")
			if _, err := runner.Run(ctx, "new-window", "-d", "-n", "quote", "-t", "="+SessionName, "sleep", integrationSentinelSeconds); err != nil {
				t.Fatal(err)
			}
		},
		"duplicate marker": func(t *testing.T, ctx context.Context, runner ExecRunner) {
			createManagedIntegrationWindow(t, ctx, runner, SessionName, "quote", "quote")
			createManagedIntegrationWindow(t, ctx, runner, SessionName, "risk", "quote")
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, runner := isolatedTmux(t)
			createManagedIntegrationWindow(t, ctx, runner, SessionName, OverviewWindow, "")
			configure(t, ctx, runner)
			manifest := Manifest{Version: 1, Session: SessionName, Agents: []Agent{{AgentID: "quote", IdentityFile: "a", WorkerConfig: "b"}}}
			workspace := Workspace{Runner: runner, ConsoleCommand: func(string) []string { return []string{"sleep", integrationSentinelSeconds} }}
			if _, err := workspace.Reconcile(ctx, manifest); err == nil {
				t.Fatal("expected isolated tmux conflict")
			}
		})
	}
}

func findWindowByName(windows []Window, name string) (Window, bool) {
	for _, window := range windows {
		if window.Name == name {
			return window, true
		}
	}
	return Window{}, false
}

func requireIntegrationWindow(t *testing.T, ctx context.Context, workspace Workspace, windowID string) Window {
	t.Helper()
	windows, err := workspace.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	window, ok := windowByID(windows, windowID)
	if !ok {
		t.Fatalf("tmux window %s disappeared: %+v", windowID, windows)
	}
	return window
}
