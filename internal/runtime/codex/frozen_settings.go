package codex

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"openagentx/internal/domain"
)

type sandboxSettings struct {
	Type          string          `json:"type"`
	NetworkAccess json.RawMessage `json:"networkAccess"`
	WritableRoots []string        `json:"writableRoots"`
}

type nativeSettings struct {
	CWD      string          `json:"cwd"`
	Model    string          `json:"model"`
	Effort   string          `json:"effort"`
	Approval json.RawMessage `json:"approvalPolicy"`
	Sandbox  sandboxSettings `json:"sandboxPolicy"`
}

type frozenSettings struct {
	cwd, model, effort, approval, sandbox string
}

func frozenFor(cwd string, spec domain.ExecutionSpec) frozenSettings {
	f := frozenSettings{cwd: cwd, model: spec.Model, approval: spec.ApprovalPolicy, sandbox: spec.Sandbox}
	if spec.Reasoning.Mode == domain.ReasoningEffort {
		f.effort = spec.Reasoning.Value
	}
	return f
}

func (f frozenSettings) compatible(s nativeSettings) error {
	if s.CWD == "" || filepath.Clean(s.CWD) != filepath.Clean(f.cwd) {
		return errors.New("Codex thread working directory differs from the frozen Run")
	}
	if f.approval != "" {
		var policy string
		if json.Unmarshal(s.Approval, &policy) != nil || policy != f.approval {
			return errors.New("Codex approval policy differs from the frozen Run")
		}
	}
	if f.sandbox != "" {
		want := map[string]string{"read-only": "readOnly", "workspace-write": "workspaceWrite", "danger-full-access": "dangerFullAccess"}[f.sandbox]
		if s.Sandbox.Type != want || want != "dangerFullAccess" && string(s.Sandbox.NetworkAccess) != "false" {
			return errors.New("Codex sandbox permissions differ from the frozen Run")
		}
		if want == "workspaceWrite" {
			if s.Sandbox.WritableRoots == nil {
				return errors.New("Codex sandbox omitted its writable roots")
			}
			for _, root := range s.Sandbox.WritableRoots {
				rel, err := filepath.Rel(f.cwd, root)
				if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					return errors.New("Codex sandbox has writable roots outside the frozen workspace")
				}
			}
		}
	}
	return nil
}

func (f frozenSettings) matchesModel(s nativeSettings) bool {
	return f.model == s.Model && (f.effort == "" || f.effort == s.Effort)
}

// Cache the reduced settings from the stream in wire order. The async UI
// listener may still be handling an older event when a queued Run is admitted.
func (c *RPCClient) enableSettingsTracking() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settings == nil {
		c.settings = make(map[string]nativeSettings)
		c.settingsChanged = make(chan struct{})
	}
}

func (c *RPCClient) settingsFor(id string, seed *threadResponse) nativeSettings {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.settings[id]
	if !ok && seed != nil {
		s = nativeSettings{CWD: seed.CWD, Model: seed.Model, Effort: seed.Effort, Approval: seed.Approval, Sandbox: seed.Sandbox}
		c.settings[id] = s
	}
	return s
}

func (c *RPCClient) observeSettingsLocked(m *RPCMessage) {
	if m.Method != "thread/settings/updated" || c.settings == nil {
		return
	}
	var p struct {
		ThreadID string          `json:"threadId"`
		Settings json.RawMessage `json:"threadSettings"`
	}
	if err := json.Unmarshal(m.Params, &p); err != nil || p.ThreadID == "" {
		return
	}
	var snapshot nativeSettings
	if json.Unmarshal(p.Settings, &snapshot) != nil {
		snapshot = nativeSettings{}
	}
	c.settings[p.ThreadID] = snapshot
	close(c.settingsChanged)
	c.settingsChanged = make(chan struct{})
	if c.workerSettingThread == p.ThreadID && c.workerSetting.matchesModel(snapshot) {
		m.workerSettings = true
		c.workerSettingThread = ""
	}
}

func (c *RPCClient) awaitModel(ctx context.Context, tid string, frozen frozenSettings) error {
	for {
		c.mu.Lock()
		match := frozen.matchesModel(c.settings[tid])
		changed := c.settingsChanged
		c.mu.Unlock()
		if match {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return c.Err()
		case <-changed:
		}
	}
}
