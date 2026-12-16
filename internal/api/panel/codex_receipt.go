package panel

import (
	"context"
	"net/http"

	openapi "openagentx/internal/api"
	"openagentx/internal/auth/localpeer"
	"openagentx/internal/domain"
	"openagentx/internal/runtime/codex"
)

type codexReceiptState interface {
	agentOwnerState
	ReconcileCodexReply(context.Context, string, string, domain.CodexReceiptRequest, *domain.CodexReceiptProof) (*domain.CodexReceiptResult, error)
}

func (h *Handler) reconcileCodexReply(w http.ResponseWriter, r *http.Request) {
	if !localpeer.Authenticated(r.Context()) {
		http.Error(w, "local UDS required", http.StatusForbidden)
		return
	}
	actor, ok := h.session(w, r, true)
	if !ok {
		return
	}
	if actor.AuthKind != openapi.AuthKindLocalPeer {
		http.Error(w, "local owner required", http.StatusForbidden)
		return
	}
	state, ok := h.state.(codexReceiptState)
	if !ok {
		http.Error(w, "receipt state unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx := r.Context()
	if err := state.AuthorizeAgentOwner(ctx, actor.ID, actor.UserID); err != nil {
		writeCommandError(w, err)
		return
	}
	var req domain.CodexReceiptRequest
	if err := openapi.DecodeStrictJSONBody(w, r, 4096, &req); err != nil {
		openapi.WriteJSONDecodeError(w, err, "invalid Codex receipt request")
		return
	}
	agent := r.PathValue("agentID")
	check, err := state.ReconcileCodexReply(ctx, actor.ID, agent, req, nil)
	if err != nil {
		writeCommandError(w, err)
		return
	}
	if !req.Confirm {
		writeJSON(w, check)
		return
	}
	// Do not allow even a local command to supply an answer. Independently read
	// the original server and compare the Worker digest before committing it.
	target := codex.RecoveryTarget{TaskID: req.TaskID, RunID: req.RunID, ThreadID: req.ThreadID, TurnID: req.TurnID}
	proof, err := codex.ReadSharedReceipt(ctx, check.Workspace, req.PID, target)
	if err != nil {
		writeCommandError(w, domain.ErrConflict("未能独立核验原会话与最终答复"))
		return
	}
	result, err := state.ReconcileCodexReply(ctx, actor.ID, agent, req, proof)
	if err != nil {
		writeCommandError(w, err)
		return
	}
	writeJSON(w, result)
}
