package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	openapi "openagentx/internal/api"
	"openagentx/internal/auth/web"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
)

type acceptingCommandState struct {
	createdTasks int
}

type networkLimitPanelState struct {
	*testPanelState
}

func (*networkLimitPanelState) CreateProxyProfile(context.Context, *domain.ProxyProfile) error {
	return nil
}
func (*networkLimitPanelState) GetProxyProfile(context.Context, string, int64) (*domain.ProxyProfile, error) {
	return nil, domain.ErrNotFound
}
func (*networkLimitPanelState) ListProxyProfiles(context.Context, int) ([]domain.ProxyProfile, error) {
	return nil, nil
}
func (*networkLimitPanelState) PublishProxyProfile(context.Context, string, int64, string, time.Time) (*domain.ProxyProfile, error) {
	return nil, domain.ErrNotFound
}
func (*networkLimitPanelState) BindNetworkProfile(context.Context, *domain.NetworkBinding, int64) error {
	return nil
}
func (*networkLimitPanelState) ListNetworkBindings(context.Context, string) ([]domain.NetworkBinding, error) {
	return nil, nil
}

func (s *acceptingCommandState) CreateTask(_ context.Context, task *domain.Task, _ *domain.Message, item *domain.MailboxItem, event *domain.JournalEvent) (*domain.CreateTaskResult, error) {
	s.createdTasks++
	var ev domain.JournalEvent
	if event != nil {
		ev = *event
		ev.Sequence = int64(s.createdTasks)
	}
	var mb domain.MailboxItem
	if item != nil {
		mb = *item
	}
	return &domain.CreateTaskResult{Task: *task, MailboxItem: mb, Event: ev}, nil
}

func (*acceptingCommandState) GetTask(context.Context, string) (*domain.Task, error) {
	return nil, domain.ErrNotFound
}

func (*acceptingCommandState) CreateMessage(context.Context, int64, *domain.Message, *domain.MailboxItem, *domain.JournalEvent) (*domain.CreateMessageResult, error) {
	return nil, domain.ErrNotFound
}

func (*acceptingCommandState) RequestTaskCancel(context.Context, string, int64, string, *domain.MailboxItem, *domain.JournalEvent, *domain.JournalEvent) (*domain.Task, *domain.MailboxItem, error) {
	return nil, nil, domain.ErrNotFound
}

func (*acceptingCommandState) GetApprovalRequest(context.Context, string) (*domain.ApprovalRequest, error) {
	return nil, domain.ErrNotFound
}

func (*acceptingCommandState) DecideApprovalAtVersion(context.Context, string, int64, *domain.ApprovalDecision, *domain.MailboxItem, *domain.JournalEvent, *domain.JournalEvent) (*domain.ApprovalDecision, *domain.MailboxItem, error) {
	return nil, nil, domain.ErrNotFound
}

func TestPanelWriteEndpointsEnforceBodyLimitsAndAcceptMaxAskPayload(t *testing.T) {
	digest, err := web.HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	manager := web.NewManager(web.Config{})
	if err := manager.AddUser(web.User{
		ID: "human-owner", WebUserID: "web-owner", Username: "owner", Roles: []web.Role{web.RoleOwner}, PasswordDigest: digest,
	}); err != nil {
		t.Fatal(err)
	}
	session, err := manager.Login("owner", "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	cookieRec := httptest.NewRecorder()
	web.SetSessionCookie(cookieRec, session)
	cookie := cookieRec.Result().Cookies()[0]

	cmdState := &acceptingCommandState{}
	commands, err := controlplane.NewCommandService(cmdState, nil, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(&networkLimitPanelState{testPanelState: &testPanelState{}}, commands, manager)
	if err != nil {
		t.Fatal(err)
	}

	post := func(path string, body []byte, idempotencyKey string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", session.CSRFToken)
		if idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Legal maximum 64 KiB ask/task content (with JSON escaping expanding wire size > 128 KiB) must succeed.
	escapedContent := strings.Repeat("\"", 64<<10)
	legalTask := openapi.CreateTaskRequest{
		Meta:              openapi.CommandMeta{IdempotencyKey: "legal-max-ask"},
		SenderPrincipalID: "human-owner",
		TargetAgentID:     "orchestrator",
		OrganizationID:    "default",
		DispatchMode:      domain.DispatchModeDirect,
		Intent:            domain.TaskIntentQuery,
		Content:           escapedContent,
	}
	legalBody, err := json.Marshal(legalTask)
	if err != nil {
		t.Fatal(err)
	}
	if len(legalBody) <= 64<<10 {
		t.Fatalf("expected escaped 64 KiB JSON body > 64 KiB, got %d", len(legalBody))
	}
	legalRec := post("/api/control/v1/tasks", legalBody, "legal-max-ask")
	if legalRec.Code != http.StatusOK || cmdState.createdTasks != 1 {
		t.Fatalf("legal max 64 KiB task rejected: status=%d created=%d body=%s", legalRec.Code, cmdState.createdTasks, legalRec.Body.String())
	}

	// 2. Oversized payloads across route tiers must return 413 Request Entity Too Large.
	overTask := []byte(`{"content":"` + strings.Repeat("a", int(openapi.MaxTaskContentBodyBytes)+64) + `"}`)
	overControl := []byte(`{"meta":{"idempotency_key":"` + strings.Repeat("k", int(openapi.MaxControlBodyBytes)+64) + `"}}`)
	for _, tc := range []struct {
		name string
		path string
		body []byte
	}{
		{"createTask", "/api/control/v1/tasks", overTask},
		{"createMessage", "/api/control/v1/tasks/task-1/messages", overTask},
		{"cancelTask", "/api/control/v1/tasks/task-1/cancel", overControl},
		{"reviewTask", "/api/control/v1/tasks/task-1/review", overControl},
		{"decideApproval", "/api/control/v1/approvals/approval-1/decisions", overControl},
		{"createNetworkProfile", openapi.ControlNetworkProfilePath, overControl},
		{"publishNetworkProfile", "/api/control/v1/network-profiles/p1/publish", overControl},
		{"bindNetworkProfile", openapi.ControlNetworkBindingPath, overControl},
	} {
		rec := post(tc.path, tc.body, "")
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s oversized body status=%d, want 413 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
}
