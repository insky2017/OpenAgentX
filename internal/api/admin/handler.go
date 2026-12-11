package admin

import (
	"encoding/json"
	"fmt"
	"net/http"

	openapi "openagentx/internal/api"
	requestauth "openagentx/internal/auth"
	cliauth "openagentx/internal/auth/cli"
	webauth "openagentx/internal/auth/web"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
)

type Handler struct {
	service *controlplane.WorkerAdminService
	auth    requestauth.RequestAuthorizer
	mux     *http.ServeMux
}

func NewHandler(service *controlplane.WorkerAdminService, manager *webauth.Manager) (*Handler, error) {
	authorizer, err := requestauth.NewWebAuthorizer(manager)
	if err != nil {
		return nil, err
	}
	return newHandler(service, authorizer)
}

func NewCLIHandler(service *controlplane.WorkerAdminService, cliService *cliauth.Service) (*Handler, error) {
	authorizer, err := requestauth.NewCLIAuthorizer(cliService)
	if err != nil {
		return nil, err
	}
	return newHandler(service, authorizer)
}

func newHandler(service *controlplane.WorkerAdminService, authorizer requestauth.RequestAuthorizer) (*Handler, error) {
	if service == nil || authorizer == nil {
		return nil, fmt.Errorf("Worker admin service and request authorizer are required")
	}
	handler := &Handler{service: service, auth: authorizer, mux: http.NewServeMux()}
	handler.mux.HandleFunc("POST /api/admin/v1/workers/{workerID}/health-check", handler.healthCheck)
	handler.mux.HandleFunc("POST /api/admin/v1/workers/{workerID}/drain", handler.drain)
	handler.mux.HandleFunc("POST /api/admin/v1/workers/{workerID}/stop", handler.stop)
	handler.mux.HandleFunc("POST /api/admin/v1/workers/{workerID}/force-stop", handler.forceStop)
	return handler, nil
}

func (h *Handler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("Pragma", "no-cache")
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.Header().Set("Referrer-Policy", "no-referrer")
	response.Header().Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
	response.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.mux.ServeHTTP(response, request)
}

func (h *Handler) healthCheck(response http.ResponseWriter, request *http.Request) {
	h.createCommand(response, request, domain.WorkerCommandHealthCheck)
}

func (h *Handler) drain(response http.ResponseWriter, request *http.Request) {
	h.createCommand(response, request, domain.WorkerCommandDrain)
}

func (h *Handler) stop(response http.ResponseWriter, request *http.Request) {
	h.createCommand(response, request, domain.WorkerCommandStop)
}

func (h *Handler) createCommand(response http.ResponseWriter, request *http.Request, kind domain.WorkerCommandKind) {
	session, ok := h.authorize(response, request)
	if !ok {
		return
	}
	var command openapi.WorkerAdminRequest
	if err := openapi.DecodeStrictJSONBody(response, request, openapi.MaxSmallControlBodyBytes, &command); err != nil {
		openapi.WriteJSONDecodeError(response, err, "invalid request")
		return
	}
	if !requireIdempotencyHeader(response, request, command.Meta) {
		return
	}
	command.RequestedBy = session.ID
	created, err := h.service.Command(request.Context(), session.ID, request.PathValue("workerID"), kind, command)
	if err != nil {
		http.Error(response, err.Error(), http.StatusConflict)
		return
	}
	response.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(response).Encode(openapi.WorkerCommandResponse{Command: *created})
}

func (h *Handler) forceStop(response http.ResponseWriter, request *http.Request) {
	session, ok := h.authorize(response, request)
	if !ok {
		return
	}
	var command openapi.WorkerForceStopRequest
	if err := openapi.DecodeStrictJSONBody(response, request, openapi.MaxSmallControlBodyBytes, &command); err != nil {
		openapi.WriteJSONDecodeError(response, err, "invalid request")
		return
	}
	if !command.Confirm || request.Header.Get("X-Confirm-Dangerous") != "force-stop" {
		http.Error(response, "force stop requires explicit confirmation", http.StatusBadRequest)
		return
	}
	if !requireIdempotencyHeader(response, request, command.Meta) {
		return
	}
	created, err := h.service.Command(request.Context(), session.ID, request.PathValue("workerID"), domain.WorkerCommandForceStop, openapi.WorkerAdminRequest{
		Meta: command.Meta, RequestedBy: session.ID, ExpectedGeneration: command.ExpectedGeneration,
	})
	if err != nil {
		http.Error(response, err.Error(), http.StatusConflict)
		return
	}
	response.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(response).Encode(openapi.WorkerCommandResponse{Command: *created})
}

func (h *Handler) authorize(response http.ResponseWriter, request *http.Request) (*requestauth.Principal, bool) {
	session, err := h.auth.Authorize(request, requestauth.Requirement{Role: domain.WebRoleOwner, Scope: domain.CLIScopeFleetLifecycle, Write: true})
	if err != nil {
		h.auth.WriteFailure(response, err)
		return nil, false
	}
	return &session, true
}

func requireIdempotencyHeader(response http.ResponseWriter, request *http.Request, meta openapi.CommandMeta) bool {
	value := request.Header.Get("Idempotency-Key")
	if value == "" || value != meta.IdempotencyKey {
		http.Error(response, "Idempotency-Key header must match request meta", http.StatusBadRequest)
		return false
	}
	return true
}
