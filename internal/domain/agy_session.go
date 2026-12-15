package domain

import (
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// AGYSessionAdoption names a provider conversation, never an OAX Task.
// Both directories must be explicitly confirmed when changing the pointer.
type AGYSessionAdoption struct {
	BackendID        string `json:"backend_id"`
	WorkerID         string `json:"worker_id"`
	Generation       int64  `json:"generation"`
	ConversationID   string `json:"conversation_id"`
	Apply            bool   `json:"apply"`
	ExpectedThreadID string `json:"expected_thread_id"`
	ExpectedVersion  int64  `json:"expected_version"`
	SourceWorkspace  string `json:"source_workspace"`
	WorkspaceRoot    string `json:"workspace_root"`
}

func (a AGYSessionAdoption) Validate() error {
	id, err := uuid.Parse(a.ConversationID)
	if err != nil || id == uuid.Nil || id.String() != a.ConversationID ||
		ValidateIdentifier("backend_id", a.BackendID) != nil || ValidateOpaqueID("worker_id", a.WorkerID) != nil || a.Generation < 1 {
		return ErrInvalidInput("invalid AGY conversation or Worker identity")
	}
	if a.Apply {
		if err := (NewSessionRequest{BackendID: a.BackendID, ExpectedVersion: a.ExpectedVersion, ExpectedThreadID: a.ExpectedThreadID}).Validate(); err != nil {
			return err
		}
		for _, p := range []string{a.SourceWorkspace, a.WorkspaceRoot} {
			if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsAny(p, "\x00\r\n") {
				return ErrInvalidInput("confirm both absolute workspace paths")
			}
		}
	}
	return nil
}

// The Worker supplies this proof directly to the local control plane. No
// transcript, account data or provider titles cross the process boundary.
type AGYSessionProof struct {
	ConversationID  string `json:"conversation_id"`
	SourceWorkspace string `json:"source_workspace"`
	WorkspaceRoot   string `json:"workspace_root"`
	HistoryVerified bool   `json:"history_verified"`
}

type AGYSessionResult struct {
	Session *AgentSession   `json:"session"`
	Proof   AGYSessionProof `json:"proof"`
}
