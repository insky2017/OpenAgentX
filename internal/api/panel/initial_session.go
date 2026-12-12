package panel

import (
	"context"
	"net/http"
	openapi "openagentx/internal/api"
	"openagentx/internal/auth/localpeer"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
)

type initialSessionState interface {
	InitializeAgentSession(context.Context, string, string, domain.InitialSessionRequest) (*domain.AgentSession, error)
}

func (h *Handler) initializeAgentSession(w http.ResponseWriter, r *http.Request) {
	if !localpeer.Authenticated(r.Context()) {
		http.Error(w, "local UDS required", 403)
		return
	}
	actor, ok := h.session(w, r, true)
	if !ok {
		return
	}
	if actor.AuthKind != openapi.AuthKindLocalPeer && actor.AuthKind != openapi.AuthKindBearer {
		http.Error(w, "CLI owner required", 403)
		return
	}
	authorizer, ok := h.state.(agentOwnerState)
	if !ok {
		http.Error(w, "owner state unavailable", 503)
		return
	}
	if err := authorizer.AuthorizeAgentOwner(r.Context(), actor.ID, actor.UserID); err != nil {
		writeCommandError(w, err)
		return
	}
	var req domain.InitialSessionRequest
	if err := openapi.DecodeStrictJSONBody(w, r, openapi.MaxInitialSessionBodyBytes, &req); err != nil {
		openapi.WriteJSONDecodeError(w, err, "invalid initial session request")
		return
	}
	state, ok := h.state.(initialSessionState)
	if !ok {
		http.Error(w, "initial sessions unavailable", 503)
		return
	}
	s, err := state.InitializeAgentSession(r.Context(), actor.ID, r.PathValue("agentID"), req)
	if err != nil {
		writeCommandError(w, err)
		return
	}
	result := domain.InitialSessionResponse{Session: s}
	if req.ThreadID == "" && s.ThreadID == "" {
		profiles, ok := h.state.(agentProfileState)
		if !ok {
			http.Error(w, "Agent profile unavailable", 503)
			return
		}
		_, p, e := profiles.GetAgent(r.Context(), s.AgentID)
		if e != nil {
			writeCommandError(w, e)
			return
		}
		result.Input, e = controlplane.FreezeAgentInput(p)
		if e != nil {
			writeCommandError(w, e)
			return
		}
	}
	writeJSON(w, result)
}
