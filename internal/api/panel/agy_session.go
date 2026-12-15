package panel

import (
	"context"
	"net"
	"net/http"
	"time"

	openapi "openagentx/internal/api"
	"openagentx/internal/auth/localpeer"
	"openagentx/internal/domain"
	"openagentx/internal/worker"
)

type agySessionState interface {
	agentOwnerState
	AdoptAGYSession(context.Context, string, string, domain.AGYSessionAdoption, *domain.AGYSessionProof) (*domain.AgentSession, error)
}

func (h *Handler) adoptAGYSession(w http.ResponseWriter, r *http.Request) {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr)
	if !ok || addr.Name == "" || !localpeer.Authenticated(r.Context()) {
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
	state, ok := h.state.(agySessionState)
	if !ok {
		http.Error(w, "session state unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := state.AuthorizeAgentOwner(ctx, actor.ID, actor.UserID); err != nil {
		writeCommandError(w, err)
		return
	}
	var req domain.AGYSessionAdoption
	if err := openapi.DecodeStrictJSONBody(w, r, openapi.MaxInitialSessionBodyBytes, &req); err != nil {
		openapi.WriteJSONDecodeError(w, err, "invalid AGY session request")
		return
	}
	agent := r.PathValue("agentID")
	if _, err := state.AdoptAGYSession(ctx, actor.ID, agent, req, nil); err != nil {
		writeCommandError(w, err)
		return
	}
	// Derive the proof endpoint from our own listening UDS and the fenced
	// Worker identity. Neither proof nor endpoint is supplied by the CLI.
	proof, err := worker.InspectAGYSession(ctx, addr.Name, agent, req)
	if err != nil {
		writeCommandError(w, domain.ErrConflict("无法通过当前 Worker 核验 AGY 历史与工作区，请检查会话 ID、登录与空闲状态"))
		return
	}
	s, err := state.AdoptAGYSession(ctx, actor.ID, agent, req, proof)
	if err != nil {
		writeCommandError(w, err)
		return
	}
	writeJSON(w, domain.AGYSessionResult{Session: s, Proof: *proof})
}
