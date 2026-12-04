package fleet

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"time"
)

// Include the tmux server and session identity. Pane handles alone can be
// recycled by another server, and respawn-pane preserves the pane handle.
const nativePaneFormat = "#{pid}/#{session_id}/#{session_name}/#{window_id}/#{pane_id}/#{pane_index}/#{pane_pid}/#{pane_dead}"

var nativePaneIdentity = regexp.MustCompile(`^[0-9]+/\$[0-9]+/OAX/(@[0-9]+)/(%[0-9]+)/0/[1-9][0-9]*/0$`)

// PrepareNativeStart records this calling pane before the native preflight.
// Run the returned operation under the verified profile's publication lock.
func (w Workspace) PrepareNativeStart(ctx context.Context, agentID string) (func(func() error) error, error) {
	location, windows, err := w.preflightAttach(ctx)
	if err != nil {
		return nil, err
	}
	// tmux displays VIS-escaped names (for example a literal backslash or
	// "$HOME"). rename-window re-encodes them and cannot restore their exact
	// representation. Keep such a window untouched.
	if strings.Contains(location.WindowName, `\`) {
		return nil, fmt.Errorf("tmux 已转义当前窗口名，无法在启动失败时原样还原；请先手动重命名此窗口")
	}
	if err := validateBindingTarget(windows, location.windowID, agentID); err != nil {
		return nil, err
	}
	if location.BoundAgentID != "" && location.BoundAgentID != agentID {
		return nil, &ConfirmationRequiredError{CurrentAgentID: location.BoundAgentID, TargetAgentID: agentID}
	}
	identity, err := w.readCurrentField(ctx, nativePaneFormat, "native pane identity")
	match := nativePaneIdentity.FindStringSubmatch(identity)
	if err != nil || len(match) != 3 || match[1] != location.windowID || match[2] != w.CurrentTarget {
		return nil, fmt.Errorf("无法确认调用方的 OAX pane 0 进程")
	}
	return func(start func() error) error {
		result, err := w.bindCurrent(ctx, location, agentID, false, identity)
		if err != nil {
			return err
		}
		if err := start(); err != nil {
			if result.Mutated {
				restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				if e := w.undoNativeBinding(restoreCtx, identity, result); e != nil {
					return &PartialFailureError{Cause: err, Compensation: e}
				}
			}
			return err
		}
		// Border labels are optional. An unsuccessful label must never skip
		// waiting for the child or release the live publication lock early.
		if w.PaneLabel != nil {
			label := w.PaneLabel(agentID)
			commands := []string{"set-option -w -t " + location.windowID + " pane-border-status top", "set-option -w -t " + location.windowID + " pane-border-format " + tmuxArgument(label)}
			if err := w.changeNativeBinding(ctx, nativeBoundRecord(identity, agentID), commands); err != nil && w.Warn != nil {
				w.Warn(err)
			}
		}
		return nil
	}, nil
}

var errNativeBindingChanged = errors.New("窗口或 pane 身份已变化，保留当前绑定")

const nativeBindingFormat = nativePaneFormat + "/#{window_name}/#{@openagentx_managed}/#{@openagentx_agent_id}/#{automatic-rename}/#{allow-rename}/#{remain-on-exit}"

func nativeBoundRecord(identity, agentID string) string {
	return identity + "/" + agentID + "/1/" + agentID + "/0/0/on"
}

// Compare and mutate in one tmux command queue. All commands supplied here
// are synchronous builtins. No tmux shell command or external script runs.
func (w Workspace) changeNativeBinding(ctx context.Context, expected string, commands []string) error {
	escaped := strings.NewReplacer("#", "##", ",", "#,", "}", "#}").Replace(expected)
	guard := "#{==:" + nativeBindingFormat + "," + escaped + "}"
	commands = append(commands, "display-message -p applied")
	output, err := w.Runner.Run(ctx, "if-shell", "-F", "-t", w.CurrentTarget, guard, strings.Join(commands, " ; "), "display-message -p changed")
	if err != nil {
		return err
	}
	if strings.TrimSpace(output) != "applied" {
		return errNativeBindingChanged
	}
	return nil
}

func tmuxArgument(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func (w Workspace) publishNativeBinding(ctx context.Context, identity string, result BindingResult) (BindingResult, error) {
	original := result.original
	before, err := w.readCurrentField(ctx, nativeBindingFormat, "native binding")
	if err != nil {
		return BindingResult{}, err
	}
	prefix := identity + "/" + original.Name + "/" + original.Managed.Value + "/" + original.AgentID.Value + "/"
	options, ok := strings.CutPrefix(before, prefix)
	values := strings.Split(options, "/")
	if !ok || len(values) != len(terminalWindowOptions) {
		return BindingResult{}, fmt.Errorf("调用方的终端身份已变化，请重新打开")
	}
	var commands []string
	for i, opt := range terminalWindowOptions {
		old := original.terminalOptions[opt[0]]
		if old.Set {
			value := old.Value
			if opt[0] == "automatic-rename" || opt[0] == "allow-rename" {
				value = map[string]string{"on": "1", "off": "0"}[value]
			}
			if values[i] != value {
				return BindingResult{}, fmt.Errorf("调用方的终端选项已变化")
			}
			if old.Value == opt[1] {
				continue
			}
		}
		commands = append(commands, "set-option -w -t "+original.ID+" "+opt[0]+" "+opt[1])
	}
	if result.Status != BindingReused {
		commands = append(commands, "set-option -w -t "+original.ID+" "+ManagedOption+" 1", "set-option -w -t "+original.ID+" "+AgentIDOption+" "+result.AgentID)
		if original.Name != result.AgentID {
			commands = append(commands, "rename-window -t "+original.ID+" "+result.AgentID)
		}
	}
	result.Mutated = len(commands) > 0
	if err = w.changeNativeBinding(ctx, before, commands); err != nil {
		// Without an acknowledgment we have no ownership proof, even if a
		// concurrent client left the desired mapping. Never undo it.
		if !errors.Is(err, errNativeBindingChanged) && result.Mutated {
			return BindingResult{}, &PartialFailureError{Cause: err, Compensation: fmt.Errorf("未收到 tmux 写入确认，无法确认此次绑定归属")}
		}
		return BindingResult{}, err
	}
	err = w.verifyBinding(ctx, original.ID, result.AgentID)
	if err == nil {
		var current string
		current, err = w.readCurrentField(ctx, nativeBindingFormat, "published native pane")
		if err == nil && current != nativeBoundRecord(identity, result.AgentID) {
			err = errNativeBindingChanged
		}
	}
	if err != nil && result.Mutated {
		restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if e := w.undoNativeBinding(restoreCtx, identity, result); e != nil {
			return BindingResult{}, &PartialFailureError{Cause: err, Compensation: e}
		}
	}
	return result, err
}

func (w Workspace) undoNativeBinding(ctx context.Context, identity string, result BindingResult) error {
	original := result.original
	location, windows, err := w.preflightAttach(ctx)
	if err != nil {
		return err
	}
	current, ok := windowByID(windows, original.ID)
	if !ok || location.windowID != original.ID || verifyWindowIdentity(current, result.AgentID) != nil {
		return fmt.Errorf("绑定已变化，保留当前窗口")
	}
	for _, other := range windows {
		if other.ID != original.ID && other.Name == original.Name {
			return fmt.Errorf("原窗口名已被使用，保留当前绑定")
		}
	}
	var commands []string
	if original.Name != result.AgentID {
		commands = append(commands, "rename-window -t "+original.ID+" -- "+tmuxArgument(strings.ReplaceAll(original.Name, "#", "##")))
	}
	restore := func(name string, value OptionValue) {
		cmd := "set-option -wu -t " + original.ID + " " + name
		if value.Set {
			cmd = "set-option -w -t " + original.ID + " " + name + " " + tmuxArgument(value.Value)
		}
		commands = append(commands, cmd)
	}
	restore(ManagedOption, original.Managed)
	restore(AgentIDOption, original.AgentID)
	for _, opt := range terminalWindowOptions {
		restore(opt[0], original.terminalOptions[opt[0]])
	}
	if err := w.changeNativeBinding(ctx, nativeBoundRecord(identity, result.AgentID), commands); err != nil {
		return err
	}
	restored, windows, err := w.preflightAttach(ctx)
	if err != nil {
		return err
	}
	actual, ok := windowByID(windows, original.ID)
	if !ok || restored.windowID != original.ID || actual.Name != original.Name || actual.Managed != original.Managed || actual.AgentID != original.AgentID || !maps.Equal(actual.terminalOptions, original.terminalOptions) {
		return fmt.Errorf("无法核实原窗口绑定与选项已恢复")
	}
	return nil
}
