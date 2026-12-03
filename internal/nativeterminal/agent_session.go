package nativeterminal

import (
	"errors"
	"os"
	"path/filepath"

	"openagentx/internal/domain"
	"openagentx/internal/runtime/codex"
	"openagentx/internal/worker"
)

func codexStateDir(configPath, agent string, backend worker.RuntimeBackendConfig) string {
	dir, _ := backend.Options["state_dir"].(string)
	if dir == "" {
		dir = filepath.Join("codex", agent)
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(configPath), dir)
	}
	return dir
}

// Local CLI rejection avoids consuming the handoff idempotency key. The
// Worker repeats the lock check after the daemon has installed pending_task_id.
func CheckLocalHandoffView(configPath, agent, backendID, socket string) error {
	cfg, err := worker.LoadProcessConfig(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if cfg.AgentID != agent || cfg.Transport != domain.WorkerTransportUnix || filepath.Clean(cfg.UnixSocket) != filepath.Clean(socket) {
		return nil
	}
	for _, backend := range cfg.RuntimeBackendConfig {
		if backend.BackendID == backendID && backend.AdapterID == "codex-app-server" {
			return codex.CheckHandoffView(codexStateDir(configPath, agent, backend))
		}
	}
	return nil
}
