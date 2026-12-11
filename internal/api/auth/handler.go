package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	openapi "openagentx/internal/api"
	web "openagentx/internal/auth/web"
)

type Handler struct {
	manager           *web.Manager
	mux               *http.ServeMux
	limiter           *loginRateLimiter
	trustProxyHeaders bool
	now               func() time.Time
}

func NewHandler(manager *web.Manager) *Handler {
	return NewHandlerWithOptions(manager, HandlerOptions{})
}

func NewHandlerWithOptions(manager *web.Manager, options HandlerOptions) *Handler {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	h := &Handler{
		manager:           manager,
		mux:               http.NewServeMux(),
		limiter:           newLoginRateLimiter(options),
		trustProxyHeaders: options.TrustProxyHeaders,
		now:               now,
	}
	h.mux.HandleFunc("POST "+openapi.AuthLoginPath, h.login)
	h.mux.HandleFunc("POST "+openapi.AuthLogoutPath, h.logout)
	h.mux.HandleFunc("GET "+openapi.AuthSessionPath, h.session)
	h.mux.HandleFunc("POST "+openapi.AuthSessionPath, h.renew)
	return h
}
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.mux.ServeHTTP(w, r)
}
func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	var req openapi.LoginRequest
	if err := openapi.DecodeStrictJSONBody(w, r, openapi.MaxLoginBodyBytes, &req); err != nil {
		if openapi.IsRequestBodyTooLarge(err) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	if req.Validate() != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	source := clientSourceKey(r, h.trustProxyHeaders)
	if allowed, retryAfter := h.limiter.Allow(source, strings.TrimSpace(req.Username), h.now().UTC()); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(retryAfter)))
		http.Error(w, "too many login attempts", http.StatusTooManyRequests)
		return
	}
	s, err := h.manager.Login(req.Username, req.Password)
	if err != nil {
		if errors.Is(err, web.ErrLoginBusy) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many login attempts", http.StatusTooManyRequests)
			return
		}
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	web.SetSessionCookie(w, s)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(sessionResponse(s))
}
func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	s, err := h.manager.Authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if web.ValidateCSRF(s, r.Header.Get("X-CSRF-Token")) != nil {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	if err := h.manager.Revoke(r.Context(), s); err != nil {
		http.Error(w, "logout failed", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "openagentx_session", Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}
func (h *Handler) session(w http.ResponseWriter, r *http.Request) {
	s, err := h.manager.Authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := h.manager.RefreshCSRF(r.Context(), s); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(sessionResponse(s))
}

func sessionResponse(s *web.Session) openapi.WebSessionResponse {
	roles := make([]string, 0, len(s.User.Roles))
	for _, role := range s.User.Roles {
		roles = append(roles, string(role))
	}
	return openapi.WebSessionResponse{Principal: openapi.WebPrincipal{UserID: s.User.ID, Username: s.User.Username, Roles: roles}, CSRFToken: s.CSRFToken, IdleExpiresAt: s.IdleExpiresAt, AbsoluteExpiresAt: s.AbsoluteExpiresAt}
}

func (h *Handler) renew(w http.ResponseWriter, r *http.Request) {
	s, err := h.manager.Authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	csrf := r.Header.Get("X-CSRF-Token")
	if web.ValidateCSRF(s, csrf) != nil {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	changed, err := h.manager.Renew(r.Context(), s, csrf)
	if err != nil {
		http.Error(w, "session renewal rejected", http.StatusUnauthorized)
		return
	}
	// A throttled request is read-only, including its response Cookie.
	if changed {
		web.SetSessionCookie(w, s)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(sessionResponse(s))
}
