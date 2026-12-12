package panel

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"net/http"
	openapi "openagentx/internal/api"
	"openagentx/internal/auth/localpeer"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"path/filepath"
	"time"
)

type agentRegistrationState interface {
	ApplyAgentAsOwner(context.Context, string, *domain.Principal, *domain.AgentIdentity, *domain.AgentProfileRecord, []*domain.JournalEvent) (bool, error)
}
type agentOwnerState interface {
	AuthorizeAgentOwner(context.Context, string, string) error
}
type agentProfileState interface {
	GetAgent(context.Context, string) (*domain.AgentIdentity, *domain.AgentProfileRecord, error)
}

func (h *Handler) registerAgent(w http.ResponseWriter, r *http.Request) {
	// Transport authorization precedes parsing, and explicit credentials still run
	// through the normal authenticator: a bad bearer never becomes local owner.
	if !localpeer.Authenticated(r.Context()) {
		http.Error(w, "Agent registration requires local UDS", http.StatusForbidden)
		return
	}
	actor, ok := h.session(w, r, true)
	if !ok {
		return
	}
	if actor.AuthKind != openapi.AuthKindLocalPeer && actor.AuthKind != openapi.AuthKindBearer {
		http.Error(w, "CLI owner identity required", http.StatusForbidden)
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
	var req openapi.RegisterAgentRequest
	if err := openapi.DecodeStrictJSONBody(w, r, openapi.MaxAgentRegisterBodyBytes, &req); err != nil {
		openapi.WriteJSONDecodeError(w, err, "invalid Agent definition")
		return
	}
	d := req.Definition
	if d.Version != 1 {
		writeCommandError(w, domain.ErrInvalidInput("Agent definition version must be 1"))
		return
	}
	if err := controlplane.ValidateAgentWorkspace(d.Profile.WorkspaceRoot, false); err != nil {
		writeCommandError(w, domain.ErrInvalidInput(err.Error()))
		return
	}
	if !filepath.IsAbs(d.Profile.InstructionsPath) {
		writeCommandError(w, domain.ErrInvalidInput("instructions_path must be absolute"))
		return
	}
	if _, err := controlplane.ReadAgentRole(d.Profile.InstructionsPath); err != nil {
		writeCommandError(w, domain.ErrInvalidInput("invalid role input"))
		return
	}
	p := &domain.Principal{ID: d.PrincipalID, Kind: domain.PrincipalAgent, DisplayName: d.DisplayName, Status: domain.IdentityActive}
	a := &domain.AgentIdentity{ID: d.AgentID, PrincipalID: d.PrincipalID, OrganizationID: d.OrganizationID, DisplayName: d.DisplayName, Status: domain.AgentIdentityActive, Version: 1}
	profile := &domain.AgentProfileRecord{AgentID: d.AgentID, Version: 1, InstructionsPath: d.Profile.InstructionsPath, WorkspaceRoot: d.Profile.WorkspaceRoot, Summary: d.Profile.Summary, Capabilities: d.Profile.Capabilities, DefaultExecutionProfileID: d.Profile.DefaultExecutionProfileID}
	state, ok := h.state.(agentRegistrationState)
	if !ok {
		http.Error(w, "Agent registration unavailable", 503)
		return
	}
	event := func(kind, id, eventType string) *domain.JournalEvent {
		return &domain.JournalEvent{ID: uuid.NewString(), OrganizationID: d.OrganizationID, AggregateType: kind, AggregateID: id, EventType: eventType, ActorPrincipalID: actor.ID, Payload: json.RawMessage(`{}`), CreatedAt: time.Now().UTC()}
	}
	created, err := state.ApplyAgentAsOwner(r.Context(), actor.UserID, p, a, profile, []*domain.JournalEvent{event("principal", p.ID, "principal.created"), event("agent", a.ID, "agent.created")})
	if err != nil {
		writeCommandError(w, err)
		return
	}
	writeJSON(w, openapi.RegisterAgentResponse{AgentID: a.ID, Created: created, Replayed: !created})
}
