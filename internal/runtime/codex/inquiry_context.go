package codex

import (
	"errors"
	"path/filepath"

	"openagentx/internal/domain"
)

// ConfigureInquiryContext is called by the Worker before starting its Runtime.
// Task/Run changes use the existing atomic state publication, not os.Setenv on
// the Worker (which cannot update an already-running app-server's environment).
func (a *Adapter) ConfigureInquiryContext(agentID, socket string) error {
	if err := domain.ValidateIdentifier("agent_id", agentID); err != nil {
		return err
	}
	if socket != "" && !filepath.IsAbs(socket) {
		return errors.New("inquiry control socket must be absolute")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.process != nil || a.client != nil {
		return errors.New("Runtime already started")
	}
	a.config.AgentID, a.config.ControlSocket = agentID, socket
	return a.writeStateLocked()
}
