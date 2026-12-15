package console

import (
	"context"
	"errors"
	"net/http"

	openapi "openagentx/internal/api"
	requestauth "openagentx/internal/auth"
	"openagentx/internal/diagnostics"
	"openagentx/internal/domain"
)

const AgentModelSettingsPath = "/api/console/v1/agents/{agentID}/model-settings"

type modelSettingsState interface {
	GetAgentModelSettings(context.Context, string, string) (domain.AgentModelSettings, error)
	SetAgentModelSettings(context.Context, string, domain.AgentModelSettingsUpdate, string) (domain.AgentModelSettings, error)
}

func (h *Handler) modelSettings(w http.ResponseWriter, r *http.Request) {
	diagnostics.MeasureJSON(w, r, r.Method+" "+AgentModelSettingsPath, h.serveModelSettings)
}

func (h *Handler) serveModelSettings(w http.ResponseWriter, r *http.Request) {
	write := r.Method == http.MethodPut
	req := requestauth.Requirement{Role: domain.WebRoleViewer, Scope: domain.CLIScopeConsoleRead}
	if write {
		req = requestauth.Requirement{Role: domain.WebRoleOperator, Scope: domain.CLIScopeConsoleControl, Write: true}
	}
	principal, err := h.auth.Authorize(r, req)
	if err != nil {
		h.auth.WriteFailure(w, err)
		return
	}
	state, ok := h.state.(modelSettingsState)
	if !ok {
		http.Error(w, "Agent model settings are unavailable", http.StatusNotImplemented)
		return
	}
	var result domain.AgentModelSettings
	if write {
		var body domain.AgentModelSettingsUpdate
		if err = openapi.DecodeStrictJSONBody(w, r, openapi.MaxSmallControlBodyBytes, &body); err != nil {
			openapi.WriteJSONDecodeError(w, err, "invalid model settings")
			return
		}
		result, err = state.SetAgentModelSettings(r.Context(), r.PathValue("agentID"), body, principal.ID)
	} else {
		result, err = state.GetAgentModelSettings(r.Context(), r.PathValue("agentID"), r.URL.Query().Get("backend_id"))
	}
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, domain.ErrStaleVersion) {
			status = http.StatusConflict
		}
		if errors.Is(err, domain.ErrAgentNotFound) {
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, result)
}
