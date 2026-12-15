package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	openapi "openagentx/internal/api"
	"openagentx/internal/auth/web"
	"openagentx/internal/domain"
)

type OwnerHandoffs interface {
	List(context.Context, openapi.HandoffOwner) ([]openapi.HandoffItem, error)
	Preview(context.Context, openapi.HandoffOwner, string) (openapi.HandoffPreview, error)
	Confirm(context.Context, openapi.HandoffOwner, string, string) (openapi.HandoffResult, error)
}

// MountOwnerHandoffs deliberately has no UDS, CLI bearer or MCP registration.
// The Web owner can authorize a local preparation, never supply a definition.
func (h *Handler) MountOwnerHandoffs(webMux *http.ServeMux, service OwnerHandoffs) {
	const path = openapi.OwnerHandoffsPath
	handle := func(w http.ResponseWriter, r *http.Request) {
		s, err := h.manager.Authenticate(r)
		if err != nil {
			http.Error(w, "请重新登录指挥台", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "" || web.RequireRole(s, web.RoleOwner) != nil || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "仅初始管理员可确认本机交接", http.StatusForbidden)
			return
		}
		owner := openapi.HandoffOwner{PrincipalID: s.User.ID, UserID: s.User.WebUserID, SessionDigest: s.IDDigest, CSRFDigest: s.CSRFDigest}
		id := r.PathValue("agentID")
		if id != "" {
			if id != strings.TrimSpace(id) || domain.ValidateIdentifier("agent_id", id) != nil {
				http.Error(w, "负责人编号无效", http.StatusBadRequest)
				return
			}
			if web.ValidateCSRF(s, r.Header.Get("X-CSRF-Token")) != nil {
				http.Error(w, "确认已失效，请刷新页面", http.StatusForbidden)
				return
			}
		}
		if r.URL.RawQuery != "" || r.Method == http.MethodHead {
			http.Error(w, "此操作不接受额外参数", http.StatusBadRequest)
			return
		}
		age := h.now().Sub(s.CreatedAt)
		// A sliding session renewal is not a new password verification.
		passwordRequired := age < 0 || age >= 5*time.Minute
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		var response any
		switch {
		case id == "":
			var items []openapi.HandoffItem
			items, err = service.List(ctx, owner)
			response = map[string]any{"handoffs": items}
		case r.Method == http.MethodGet:
			var preview openapi.HandoffPreview
			preview, err = service.Preview(ctx, owner, id)
			preview.RequiresPassword = passwordRequired
			response = preview
		default:
			var in struct {
				Revision string `json:"revision"`
				Password string `json:"password"`
			}
			if err := openapi.DecodeStrictJSONBody(w, r, openapi.MaxLoginBodyBytes, &in); err != nil {
				openapi.WriteJSONDecodeError(w, err, "仅接受本次预检编号和管理员密码")
				return
			}
			if in.Revision == "" || len(in.Revision) > 128 {
				http.Error(w, "请先核对交接预检", http.StatusBadRequest)
				return
			}
			if passwordRequired || in.Password != "" {
				if !h.authorizeSensitiveAction(w, r, s, in.Password) {
					return
				}
			}
			response, err = service.Confirm(ctx, owner, id, in.Revision)
		}
		switch {
		case errors.Is(err, domain.ErrUnauthorized):
			http.Error(w, "请用本机初始管理员重新登录后预检", http.StatusForbidden)
		case errors.Is(err, domain.ErrNotFound):
			http.Error(w, "没有这份待交接回执，请刷新列表", http.StatusNotFound)
		case err != nil:
			// Never relay host paths, systemctl or provider diagnostics.
			http.Error(w, "交接未确认或状态已变化。请刷新列表，核对后台状态后重新预检。", http.StatusConflict)
		default:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(response)
		}
	}
	h.mux.HandleFunc("GET "+path, handle)
	h.mux.HandleFunc("GET "+path+"/{agentID}", handle)
	h.mux.HandleFunc("POST "+path+"/{agentID}/confirm", handle)
	webMux.Handle(path, h)
	webMux.Handle(path+"/", h)
}

func (h *Handler) authorizeSensitiveAction(w http.ResponseWriter, r *http.Request, s *web.Session, password string) bool {
	if password == "" {
		http.Error(w, "登录已超过 5 分钟，请重新预检并输入管理员密码", http.StatusForbidden)
		return false
	}
	if allowed, retry := h.limiter.Allow(clientSourceKey(r, h.trustProxyHeaders), s.User.Username, h.now().UTC()); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(retry)))
		http.Error(w, "尝试次数过多，请稍后再试", http.StatusTooManyRequests)
		return false
	}
	if err := h.manager.Reauthenticate(s, password); err != nil {
		if errors.Is(err, web.ErrLoginBusy) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "验证繁忙，请稍后再试", http.StatusTooManyRequests)
		} else {
			http.Error(w, "管理员密码不正确，未执行交接", http.StatusForbidden)
		}
		return false
	}
	return true
}
