package fleet

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fleetmodel "openagentx/internal/fleet"
)

func TestNativePaneResumesLoginShell(t *testing.T) {
	// The subprocess exercises the real CLI failure path inside the pane's PTY.
	// A second invocation from its restored shell must return to that same shell.
	if workers := os.Getenv("OAX_PANE_TEST_WORKERS"); workers != "" {
		os.Exit(ExecuteAgent([]string{"open", "quote", "--native", "--worker-dir", workers,
			"--socket", filepath.Join(filepath.Dir(workers), "offline.sock")}, DefaultDependencies()))
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux unavailable")
	}
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh unavailable")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := newFleetFixture(t)
	writeManifest(t, f, "quote")
	setCodexWorker(t, f, "quote")
	config := filepath.Join(f.workerDir, "quote.yaml")
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(f.home, "workspace with spaces")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, append(data, []byte("    options:\n      working_dir: "+project+"\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	const probe = `[[ -o interactive && -o login && ! -e $ZDOTDIR/entered ]] || exit 42
print -r -- $$ > "$ZDOTDIR/entered"
"$OAX_PANE_TEST_EXE" -test.run '^TestNativePaneResumesLoginShell$'
print -r -- "$?|$$|$PWD" > "$ZDOTDIR/result"
`
	if err := os.WriteFile(filepath.Join(f.home, ".zshrc"), []byte(probe), 0600); err != nil {
		t.Fatal(err)
	}
	runner := fleetmodel.ExecRunner{
		SocketName: fmt.Sprintf("oax-shell-%d-%d", os.Getpid(), time.Now().UnixNano()),
		Env: []string{"HOME=" + f.home, "XDG_CONFIG_HOME=" + f.home, "ZDOTDIR=" + f.home,
			"OPENAGENTX_HOME=" + filepath.Dir(f.workerDir), "OAX_PANE_TEST_WORKERS=" + f.workerDir, "OAX_PANE_TEST_EXE=" + exe},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	run := func(args ...string) string {
		t.Helper()
		out, err := runner.Run(ctx, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	pane := run("new-session", "-d", "-s", "OAX", "-n", "quote", "-PF", "#{pane_id}", "sleep", "60")
	defer runner.Run(context.Background(), "kill-server")
	run("set-option", "-t", "OAX", "default-shell", zsh)
	for _, opt := range [][2]string{{"automatic-rename", "off"}, {"pane-base-index", "0"}, {"remain-on-exit", "on"},
		{fleetmodel.ManagedOption, "1"}, {fleetmodel.AgentIDOption, "quote"}} {
		run("set-option", "-w", "-t", pane, opt[0], opt[1])
	}
	run("respawn-pane", "-k", "-t", pane, "--", exe, "-test.run", "^TestNativePaneResumesLoginShell$")
	root := run("display-message", "-p", "-t", pane, "#{pane_pid}")
	want := "1|" + root + "|" + project
	for {
		result, err := os.ReadFile(filepath.Join(f.home, "result"))
		if err == nil && len(result) > 0 {
			if got := strings.TrimSpace(string(result)); got != want {
				t.Fatalf("shell returned %q, want %q", got, want)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("shell did not execute the probe: %v", ctx.Err())
		}
		time.Sleep(30 * time.Millisecond)
	}
	if got := run("display-message", "-p", "-t", pane, "#{pane_dead}:#{pane_current_command}"); got != "0:zsh" {
		t.Fatalf("restored pane: %s", got)
	}
}

// Exercises the real tmux boundary and checks that native dispatch occurs only
// after adoption succeeds. The native opener seam does not run a model or a Worker.
func TestIsolatedTmuxNativeOpenIdentity(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux unavailable")
	}
	for _, scenario := range []string{"exact-pane", "same-identity", "overview", "pane-one", "other-identity", "duplicate-name", "duplicate-marker", "non-oax", "missing-pane", "missing-target"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			runner := fleetmodel.ExecRunner{SocketName: fmt.Sprintf("oax-native-identity-%d-%d", os.Getpid(), time.Now().UnixNano())}
			t.Cleanup(func() { _, _ = runner.Run(context.Background(), "kill-server") })
			run := func(args ...string) string {
				t.Helper()
				out, err := runner.Run(ctx, args...)
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(out)
			}
			session := "OAX"
			if scenario == "non-oax" {
				session = "other"
			}
			target := run("new-session", "-d", "-P", "-F", "#{window_id}", "-s", session, "-n", "scratch", "sleep", "86400")
			run("set-option", "-w", "-t", target, "pane-base-index", "0")
			run("set-option", "-w", "-t", target, "automatic-rename", "off")
			run("split-window", "-d", "-t", target, "sleep", "86400")
			pane := run("display-message", "-p", "-t", target+".0", "#{pane_id}")
			// Keep another window active: an implicit tmux target would bind the wrong one.
			other := run("new-window", "-P", "-F", "#{window_id}", "-t", "="+session, "-n", "unrelated", "sleep", "86400")
			run("set-option", "-w", "-t", other, "automatic-rename", "off")
			switch scenario {
			case "exact-pane", "same-identity", "other-identity":
				agent := "quote"
				if scenario == "other-identity" {
					agent = "risk"
				}
				run("rename-window", "-t", target, agent)
				run("set-option", "-w", "-t", target, fleetmodel.ManagedOption, "1")
				run("set-option", "-w", "-t", target, fleetmodel.AgentIDOption, agent)
			case "overview":
				run("rename-window", "-t", target, "overview")
			case "pane-one":
				pane = run("display-message", "-p", "-t", target+".1", "#{pane_id}")
			case "duplicate-name":
				run("rename-window", "-t", other, "quote")
			case "duplicate-marker":
				run("rename-window", "-t", target, "quote")
				for _, id := range []string{target, other} {
					run("set-option", "-w", "-t", id, fleetmodel.ManagedOption, "1")
					run("set-option", "-w", "-t", id, fleetmodel.AgentIDOption, "quote")
				}
			case "missing-pane":
				pane = ""
			case "missing-target":
				pane = "%99999999"
			}
			before := run("list-panes", "-a", "-F", "#{pane_id}:#{pane_index}:#{pane_pid}")
			beforeTarget := run("show-options", "-w", "-t", target)
			beforeOther := run("show-options", "-w", "-t", other)
			t.Setenv("TMUX", "isolated-native-test")
			t.Setenv("TMUX_PANE", pane)
			called := false
			var stderr bytes.Buffer
			deps := Dependencies{Tmux: runner, IsInteractive: func() bool { return true }, Err: &stderr, OpenNative: func(_ context.Context, req NativeOpenRequest) error {
				start := func() error { called = true; return nil }
				if req.StartInPane != nil {
					return req.StartInPane(start)
				}
				return start()
			}}
			err := openAgentNative(ctx, agentOptions{id: "quote"}, deps)
			success := scenario == "exact-pane" || scenario == "same-identity"
			if success {
				if err != nil || !called {
					t.Fatalf("native dispatch rejected: called=%v err=%v", called, err)
				}
			} else if err == nil || called {
				t.Fatalf("unsafe native dispatch: called=%v err=%v", called, err)
			}
			if after := run("list-panes", "-a", "-F", "#{pane_id}:#{pane_index}:#{pane_pid}"); after != before {
				t.Fatalf("pane processes changed: %s -> %s", before, after)
			}
			if after := run("show-options", "-w", "-t", other); after != beforeOther {
				t.Fatalf("unrelated window options changed: %s -> %s", beforeOther, after)
			}
			if success && scenario != "non-oax" {
				for name, want := range map[string]string{fleetmodel.ManagedOption: "1", fleetmodel.AgentIDOption: "quote", "automatic-rename": "off", "allow-rename": "off", "remain-on-exit": "on", "pane-border-format": "OAX · quote · Codex 原生终端"} {
					if got := run("show-options", "-w", "-v", "-t", target, name); got != want {
						t.Fatalf("%s=%q want %q", name, got, want)
					}
				}
				if got := run("display-message", "-p", "-t", target, "#{window_name}"); got != "quote" {
					t.Fatalf("window name=%s", got)
				}
			} else if after := run("show-options", "-w", "-t", target); after != beforeTarget {
				t.Fatalf("rejected/skipped native adoption changed options: %s -> %s", beforeTarget, after)
			}
			t.Logf("isolated server=%s scenario=%s exact pane=%s native opener called=%v processes=%q result=%v", runner.SocketName, scenario, pane, called, before, err)
		})
	}
}

func TestNativeStartFailurePreservesPaneOwnership(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux unavailable")
	}
	for _, scenario := range []string{"preflight-refused", "encoded-name", "exec-failed", "already-bound", "concurrent-rename", "concurrent-option", "concurrent-respawn", "child-exited"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			runner := fleetmodel.ExecRunner{SocketName: fmt.Sprintf("oax-native-undo-%d-%d", os.Getpid(), time.Now().UnixNano())}
			defer runner.Run(context.Background(), "kill-server")
			run := func(args ...string) string {
				t.Helper()
				out, err := runner.Run(ctx, args...)
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSuffix(out, "\n")
			}
			name := `scratch 'tab' ; here`
			if scenario == "encoded-name" {
				name += " $HOME"
			}
			target := run("new-session", "-d", "-P", "-F", "#{pane_id}", "-s", "OAX", "-n", name, "sleep", "60")
			if scenario == "already-bound" {
				run("rename-window", "-t", target, "quote")
				run("set-option", "-w", "-t", target, fleetmodel.ManagedOption, "1")
				run("set-option", "-w", "-t", target, fleetmodel.AgentIDOption, "quote")
			}
			run("set-option", "-w", "-t", target, "automatic-rename", "off")
			run("set-option", "-w", "-t", target, "pane-border-format", "original label")
			t.Setenv("TMUX", "isolated")
			t.Setenv("TMUX_PANE", target)
			name = run("display-message", "-p", "-t", target, "#{window_name}")
			before := run("show-options", "-w", "-t", target)
			start := func() error {
				if got := run("display-message", "-p", "-t", target, "#{window_name}/#{@openagentx_agent_id}"); got != "quote/quote" {
					t.Fatalf("bound at start: %q", got)
				}
				switch scenario {
				case "concurrent-rename":
					run("rename-window", "-t", target, "user-selected")
				case "concurrent-option":
					run("set-option", "-w", "-t", target, "remain-on-exit", "off")
				case "concurrent-respawn":
					run("respawn-pane", "-k", "-t", target, "sleep", "45")
				case "child-exited":
					return nil
				}
				return fmt.Errorf("fixture exec.Start failed")
			}
			deps := Dependencies{Tmux: runner, Err: os.Stderr, IsInteractive: func() bool { return true }, OpenNative: func(_ context.Context, req NativeOpenRequest) error {
				if scenario == "preflight-refused" {
					return fmt.Errorf("fixture refused")
				}
				if err := req.StartInPane(start); err != nil {
					return err
				}
				return fmt.Errorf("fixture child exited")
			}}
			startInPane, err := (fleetmodel.Workspace{Runner: runner, CurrentTarget: target}).PrepareNativeStart(ctx, "quote")
			if err == nil {
				err = deps.OpenNative(ctx, NativeOpenRequest{StartInPane: startInPane})
			}
			if err == nil {
				t.Fatal("native failure reported success")
			}
			got := run("display-message", "-p", "-t", target, "#{window_name}/#{@openagentx_agent_id}")
			switch scenario {
			case "exec-failed", "encoded-name", "preflight-refused":
				if got != name+"/" || run("show-options", "-w", "-t", target) != before {
					t.Fatalf("original state not restored: window=%q error=%v options=%s", got, err, run("show-options", "-w", "-t", target))
				}
			case "concurrent-rename":
				if got != "user-selected/quote" || !strings.Contains(err.Error(), "partial-failure") {
					t.Fatalf("window=%q error=%v", got, err)
				}
			case "concurrent-option", "concurrent-respawn":
				if got != "quote/quote" || !strings.Contains(err.Error(), "partial-failure") {
					t.Fatalf("window=%q error=%v", got, err)
				}
				if scenario == "concurrent-option" && run("show-options", "-wv", "-t", target, "remain-on-exit") != "off" {
					t.Fatal("concurrent option overwritten")
				}
			default:
				if got != "quote/quote" {
					t.Fatalf("existing/used binding removed: %q", got)
				}
			}
		})
	}
}

func TestResumeNativeFlag(t *testing.T) {
	for _, test := range []struct {
		command string
		args    []string
		ok      bool
	}{
		{"resume", []string{"quote", "--native"}, true},
		{"resume", []string{"quote", "--native", "--no-open"}, false},
		{"resume", []string{"quote", "--native", "--console"}, false},
		{"pause", []string{"quote", "--native"}, false},
	} {
		o, err := parseAgentOptions(test.command, test.args, DefaultDependencies())
		if (err == nil) != test.ok || (test.ok && (!o.native || o.id != "quote")) {
			t.Fatalf("%s %v: native=%t id=%q err=%v", test.command, test.args, o.native, o.id, err)
		}
	}
}

// Run a real user edit at the exact boundary after the tmux server acknowledges
// publication and before BindCurrent verifies it. Only timing is injected.
type nativePublicationHook struct {
	fleetmodel.CommandRunner
	after func()
}

func (r *nativePublicationHook) Run(ctx context.Context, args ...string) (string, error) {
	out, err := r.CommandRunner.Run(ctx, args...)
	if err == nil && args[0] == "if-shell" && r.after != nil {
		fn := r.after
		r.after = nil
		fn()
	}
	return out, err
}

func TestNativeBindingVerificationDoesNotOverwriteUserEdit(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux unavailable")
	}
	for _, change := range []string{"rename", "marker", "respawn"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			runner := fleetmodel.ExecRunner{SocketName: fmt.Sprintf("oax-native-verify-%d-%d", os.Getpid(), time.Now().UnixNano())}
			defer runner.Run(context.Background(), "kill-server")
			run := func(args ...string) string {
				t.Helper()
				out, err := runner.Run(ctx, args...)
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(out)
			}
			pane := run("new-session", "-d", "-P", "-F", "#{pane_id}", "-s", "OAX", "-n", "scratch", "sleep", "30")
			initialPID := run("display-message", "-p", "-t", pane, "#{pane_pid}")
			hook := nativePublicationHook{CommandRunner: runner, after: func() {
				switch change {
				case "rename":
					run("rename-window", "-t", pane, "changed")
				case "marker":
					run("set-option", "-w", "-t", pane, fleetmodel.AgentIDOption, "other")
				case "respawn":
					run("respawn-pane", "-k", "-t", pane, "sleep", "25")
				}
			}}
			start, err := (fleetmodel.Workspace{Runner: &hook, CurrentTarget: pane}).PrepareNativeStart(ctx, "quote")
			if err != nil {
				t.Fatal(err)
			}
			started := false
			err = start(func() error { started = true; return nil })
			if started || err == nil || !strings.Contains(err.Error(), "partial-failure") {
				t.Fatalf("start=%v err=%v", started, err)
			}
			proof := run("display-message", "-p", "-t", pane, "#{window_name}/#{@openagentx_agent_id}")
			pid := run("display-message", "-p", "-t", pane, "#{pane_pid}")
			want := map[string]string{"rename": "changed/quote", "marker": "quote/other", "respawn": "quote/quote"}[change]
			if proof != want || ((pid != initialPID) != (change == "respawn")) {
				t.Fatalf("proof=%s pids=%s/%s", proof, initialPID, pid)
			}
			t.Logf("isolated edit=%s retained=%s pane=%s pid_before=%s pid_after=%s child_started=%v", change, proof, pane, initialPID, pid, started)
		})
	}
}
