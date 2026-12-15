package api

import "time"

const OwnerHandoffsPath = "/api/control/v1/handoffs"

// HandoffOwner is constructed from a live Web session, never from a request body.
type HandoffOwner struct {
	PrincipalID, UserID, SessionDigest, CSRFDigest string `json:"-"`
}

// The browser only sees identifying hints from an existing local preparation.
// Workspace paths, complete thread IDs, instructions and configuration stay local.
type HandoffItem struct {
	AgentID      string `json:"agent_id"`
	DisplayName  string `json:"display_name"`
	Summary      string `json:"summary"`
	Workspace    string `json:"workspace_name"`
	ThreadSuffix string `json:"thread_suffix"`
	Draft        string `json:"draft"`
	Registered   bool   `json:"registered"`
}

type HandoffPreview struct {
	HandoffItem
	Thread           string     `json:"thread_status"`
	Writer           string     `json:"writer"`
	Target           string     `json:"worker_target"`
	CanHandoff       bool       `json:"can_handoff"`
	Reason           string     `json:"reason,omitempty"`
	Revision         string     `json:"revision,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	RequiresPassword bool       `json:"requires_password"`
}

type HandoffResult struct {
	AgentID     string `json:"agent_id"`
	Registered  bool   `json:"registered"`
	Ready       bool   `json:"ready"`
	CanStartNow bool   `json:"can_start_now"`
	Generation  int64  `json:"generation,omitempty"`
	Reason      string `json:"reason,omitempty"`
}
