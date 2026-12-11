// Package external exposes agent-scoped communication. External bindings keep
// their existing host; explicitly managed bindings also admit durable work.
package external

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	openapi "openagentx/internal/api"
	requestauth "openagentx/internal/auth"
	cliauth "openagentx/internal/auth/cli"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
)

const Prefix = "/api/external/v1/"

type BindResponse struct {
	Binding *domain.ExternalSessionBinding `json:"binding"`
	Token   string                         `json:"token"`
}

type Handler struct {
	service *controlplane.ExternalSessionService
	auth    requestauth.RequestAuthorizer
	mux     *http.ServeMux
}

func NewHandler(service *controlplane.ExternalSessionService, auth *cliauth.Service) (*Handler, error) {
	a, err := requestauth.NewCLIAuthorizer(auth)
	if err != nil {
		return nil, err
	}
	h := &Handler{service: service, auth: a, mux: http.NewServeMux()}
	h.mux.HandleFunc("PUT "+Prefix+"roles", h.applyRoles)
	h.mux.HandleFunc("GET "+Prefix+"roles", h.roles)
	h.mux.HandleFunc("POST "+Prefix+"messages/{message}/receipt", h.receipt)
	h.mux.HandleFunc("POST "+Prefix+"bindings", h.bind)
	h.mux.HandleFunc("GET "+Prefix+"bindings/{agent}", h.binding)
	h.mux.HandleFunc("POST "+Prefix+"bindings/{agent}/revoke", h.revoke)
	h.mux.HandleFunc("GET "+Prefix+"status", h.status)
	h.mux.HandleFunc("POST "+Prefix+"messages", h.send)
	h.mux.HandleFunc("GET "+Prefix+"messages/{message}", h.message)
	h.mux.HandleFunc("POST "+Prefix+"messages/{message}/ack", h.ack)
	h.mux.HandleFunc("GET "+Prefix+"inbox", h.inbox)
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// A 64 KiB decoded message may occupy six times as much JSON (\u0000).
	r.Body = http.MaxBytesReader(w, r.Body, openapi.MaxTaskContentBodyBytes)
	h.mux.ServeHTTP(w, r)
}

func decodeExternalJSON(w http.ResponseWriter, r *http.Request, dst any, invalidMessage string) bool {
	if err := openapi.DecodeStrictJSON(r.Body, dst); err != nil {
		if openapi.IsRequestBodyTooLarge(err) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_ = json.NewEncoder(w).Encode(openapi.ErrorResponse{Code: openapi.ErrorInvalidRequest, Message: "request body too large"})
			return false
		}
		fail(w, domain.ErrInvalidInput(invalidMessage))
		return false
	}
	return true
}

func (h *Handler) owner(w http.ResponseWriter, r *http.Request) (string, bool) {
	p, err := h.auth.Authorize(r, requestauth.Requirement{Role: domain.WebRoleOwner, Scope: domain.CLIScopeFleetLifecycle, Write: r.Method != http.MethodGet})
	if err != nil {
		h.auth.WriteFailure(w, err)
		return "", false
	}
	return p.ID, true
}

func (h *Handler) bind(w http.ResponseWriter, r *http.Request) {
	p, ok := h.owner(w, r)
	if !ok {
		return
	}
	var in domain.BindExternalSessionInput
	if !decodeExternalJSON(w, r, &in, "invalid binding request") {
		return
	}
	b, token, err := h.service.Bind(r.Context(), p, in)
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, BindResponse{Binding: b, Token: token})
}

func (h *Handler) binding(w http.ResponseWriter, r *http.Request) {
	p, ok := h.owner(w, r)
	if !ok {
		return
	}
	b, err := h.service.Binding(r.Context(), p, r.PathValue("agent"))
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, b)
}

func (h *Handler) revoke(w http.ResponseWriter, r *http.Request) {
	p, ok := h.owner(w, r)
	if !ok {
		return
	}
	var in struct {
		ExpectedGeneration int64 `json:"expected_generation"`
	}
	if !decodeExternalJSON(w, r, &in, "invalid revocation request") {
		return
	}
	if err := h.service.Revoke(r.Context(), p, r.PathValue("agent"), in.ExpectedGeneration); err != nil {
		fail(w, err)
		return
	}
	respond(w, map[string]bool{"revoked": true})
}

func bearer(r *http.Request) string {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) == 2 && parts[0] == "Bearer" {
		return parts[1]
	}
	return ""
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	b, err := h.service.Status(r.Context(), bearer(r))
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, b)
}

func (h *Handler) send(w http.ResponseWriter, r *http.Request) {
	// Authenticate before parsing user content; never attribute it to an owner.
	if _, err := h.service.Status(r.Context(), bearer(r)); err != nil {
		fail(w, err)
		return
	}
	var in domain.SendExternalMessageInput
	if !decodeExternalJSON(w, r, &in, "invalid message request") {
		return
	}
	if in.IdempotencyKey == "" || r.Header.Get("Idempotency-Key") != in.IdempotencyKey {
		fail(w, domain.ErrInvalidInput("Idempotency-Key must match request"))
		return
	}
	m, err := h.service.Send(r.Context(), bearer(r), in)
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, m)
}

func (h *Handler) message(w http.ResponseWriter, r *http.Request) {
	m, err := h.service.Get(r.Context(), bearer(r), r.PathValue("message"))
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, m)
}

func (h *Handler) ack(w http.ResponseWriter, r *http.Request) {
	m, err := h.service.Ack(r.Context(), bearer(r), r.PathValue("message"))
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, m)
}

func (h *Handler) inbox(w http.ResponseWriter, r *http.Request) {
	after, limit := int64(0), 100
	var err error
	if value := r.URL.Query().Get("after"); value != "" {
		after, err = strconv.ParseInt(value, 10, 64)
		if err != nil || after < 0 {
			fail(w, domain.ErrInvalidInput("invalid after cursor"))
			return
		}
	}
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 100 {
			fail(w, domain.ErrInvalidInput("limit must be 1..100"))
			return
		}
	}
	var messages []domain.ExternalMessage
	if r.URL.Query().Get("recover") == "true" {
		messages, err = h.service.Recover(r.Context(), bearer(r), after, limit)
	} else {
		messages, err = h.service.Inbox(r.Context(), bearer(r), after, limit)
	}
	if err != nil {
		fail(w, err)
		return
	}
	if messages == nil {
		messages = []domain.ExternalMessage{}
	}
	respond(w, map[string]any{"messages": messages})
}

func respond(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, err error) {
	var scope *domain.ExternalScopeError
	if errors.As(err, &scope) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(scope)
		return
	}
	status, code, message := http.StatusInternalServerError, "INTERNAL", "external message operation failed"
	var d *domain.DomainError
	switch {
	case errors.Is(err, domain.ErrUnauthorized):
		status, code, message = 401, "UNAUTHORIZED", "agent credential required or expired"
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrAgentNotFound), errors.Is(err, domain.ErrTaskNotFound):
		status, code, message = 404, "NOT_FOUND", "resource not found"
	case errors.Is(err, domain.ErrIdempotencyConflict), errors.Is(err, domain.ErrStaleVersion), errors.Is(err, domain.ErrInvalidState), errors.Is(err, domain.ErrSessionGenerationConflict), errors.Is(err, domain.ErrAgentNotReady):
		status, code, message = 409, "CONFLICT", err.Error()
	case errors.As(err, &d):
		code, message = d.Code, d.Message
		switch code {
		case "INVALID_INPUT":
			status = 400
		case "FORBIDDEN":
			status = 403
		case "CONFLICT":
			status = 409
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(openapi.ErrorResponse{Code: code, Message: message})
}

func (h *Handler) applyRoles(w http.ResponseWriter, r *http.Request) {
	p, ok := h.owner(w, r)
	if !ok {
		return
	}
	var in domain.ApplyExternalRolesInput
	if !decodeExternalJSON(w, r, &in, "invalid roles request") {
		return
	}
	c, err := h.service.ApplyRoles(r.Context(), p, in)
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, c)
}
func (h *Handler) roles(w http.ResponseWriter, r *http.Request) {
	var c *domain.ExternalRoleCatalog
	var err error
	if r.URL.Query().Get("owner") == "true" {
		p, ok := h.owner(w, r)
		if !ok {
			return
		}
		c, err = h.service.RolesForOwner(r.Context(), p, r.URL.Query().Get("organization"))
	} else {
		c, err = h.service.Roles(r.Context(), bearer(r))
	}
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, c)
}
func (h *Handler) receipt(w http.ResponseWriter, r *http.Request) {
	if _, err := h.service.Status(r.Context(), bearer(r)); err != nil {
		fail(w, err)
		return
	}
	var in domain.ExternalReceiptInput
	if !decodeExternalJSON(w, r, &in, "invalid receipt request") {
		return
	}
	m, err := h.service.Receipt(r.Context(), bearer(r), r.PathValue("message"), in)
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, m)
}
