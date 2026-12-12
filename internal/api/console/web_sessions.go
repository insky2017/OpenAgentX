package console

import (
	"context"
	"net/http"
	openapi "openagentx/internal/api"
	requestauth "openagentx/internal/auth"
	"openagentx/internal/domain"
)

const RevokeWebSessionsPath = "/api/console/v1/web-sessions/revoke"

type webSessionRevoker interface {
	RevokeWebSessions(context.Context, string, domain.RevokeWebSessionsInput) (*domain.RevokeWebSessionsResult, error)
}

func (h *Handler) revokeWebSessions(w http.ResponseWriter, r *http.Request) {
	principal, err := h.auth.Authorize(r, requestauth.Requirement{Role: domain.WebRoleOwner, Scope: domain.CLIScopeFleetLifecycle, Write: true})
	if err != nil {
		h.auth.WriteFailure(w, err)
		return
	}
	if principal.AuthKind != "local_peer" {
		http.Error(w, "local owner required", http.StatusForbidden)
		return
	}
	var input domain.RevokeWebSessionsInput
	if err := openapi.DecodeStrictJSONBody(w, r, openapi.MaxSmallControlBodyBytes, &input); err != nil {
		openapi.WriteJSONDecodeError(w, err, "invalid revocation request")
		return
	}
	state, ok := h.state.(webSessionRevoker)
	if !ok {
		http.Error(w, "revocation unavailable", http.StatusServiceUnavailable)
		return
	}
	result, err := state.RevokeWebSessions(r.Context(), principal.ID, input)
	if err != nil {
		http.Error(w, "revocation precondition rejected", http.StatusConflict)
		return
	}
	writeJSON(w, result)
}
