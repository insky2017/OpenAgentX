package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	openapi "openagentx/internal/api"
	consoleapi "openagentx/internal/api/console"
	cliauth "openagentx/internal/auth/cli"
	"openagentx/internal/auth/web"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

type testPanelState struct {
	agents            []domain.AgentIdentity
	workers           []domain.WorkerInstance
	tasks             []domain.Task
	messages          []domain.Message
	mailboxes         []domain.MailboxItem
	runs              []domain.RunAttempt
	journal           []domain.JournalEvent
	approvals         []domain.ApprovalRequest
	afterHistoryQuery func()
}

type backendPanelState struct {
	*testPanelState
	backends   map[string][]openruntime.BackendRegistration
	backendErr error
}

type faultingPanelState struct {
	*backendPanelState
	failMethod       string
	failAtCall       int
	failErr          error
	calls            map[string]int
	listWorkersCalls int
}

func (s *faultingPanelState) fault(method string) error {
	if s.calls == nil {
		s.calls = make(map[string]int)
	}
	s.calls[method]++
	if method == s.failMethod && s.calls[method] == s.failAtCall {
		return s.failErr
	}
	return nil
}

func (s *faultingPanelState) GetTask(ctx context.Context, id string) (*domain.Task, error) {
	if err := s.fault("GetTask"); err != nil {
		return nil, err
	}
	return s.testPanelState.GetTask(ctx, id)
}

func (s *faultingPanelState) GetRunAttempt(ctx context.Context, id string) (*domain.RunAttempt, error) {
	if err := s.fault("GetRunAttempt"); err != nil {
		return nil, err
	}
	return s.testPanelState.GetRunAttempt(ctx, id)
}

func (s *faultingPanelState) GetWorkerInstance(ctx context.Context, id string) (*domain.WorkerInstance, error) {
	if err := s.fault("GetWorkerInstance"); err != nil {
		return nil, err
	}
	return s.testPanelState.GetWorkerInstance(ctx, id)
}

func (s *faultingPanelState) GetMessage(ctx context.Context, id string) (*domain.Message, error) {
	if err := s.fault("GetMessage"); err != nil {
		return nil, err
	}
	return s.testPanelState.GetMessage(ctx, id)
}

func (s *faultingPanelState) GetMailboxItem(ctx context.Context, id string) (*domain.MailboxItem, error) {
	if err := s.fault("GetMailboxItem"); err != nil {
		return nil, err
	}
	return s.testPanelState.GetMailboxItem(ctx, id)
}

func (s *faultingPanelState) GetApprovalRequest(ctx context.Context, id string) (*domain.ApprovalRequest, error) {
	if err := s.fault("GetApprovalRequest"); err != nil {
		return nil, err
	}
	return s.testPanelState.GetApprovalRequest(ctx, id)
}

func (s *faultingPanelState) ListWorkers(context.Context, int) ([]domain.WorkerInstance, error) {
	s.listWorkersCalls++
	return nil, errors.New("unexpected non-exact Worker ownership query")
}

func (s *faultingPanelState) ListWorkerBackends(ctx context.Context, workerID string) ([]openruntime.BackendRegistration, error) {
	if err := s.fault("ListWorkerBackends"); err != nil {
		return nil, err
	}
	return s.backendPanelState.ListWorkerBackends(ctx, workerID)
}

type panelCLIRepository struct {
	installationID string
	user           domain.WebUserRecord
	tokens         map[string]domain.CLITokenRecord
}

func (r *panelCLIRepository) InstallationID(context.Context) (string, error) {
	return r.installationID, nil
}
func (r *panelCLIRepository) GetWebUserByUsername(_ context.Context, username string) (*domain.WebUserRecord, error) {
	if username != r.user.Username {
		return nil, domain.ErrNotFound
	}
	user := r.user
	return &user, nil
}
func (r *panelCLIRepository) GetWebUserByID(_ context.Context, id string) (*domain.WebUserRecord, error) {
	if id != r.user.ID {
		return nil, domain.ErrNotFound
	}
	user := r.user
	return &user, nil
}
func (r *panelCLIRepository) ReplaceCLIToken(_ context.Context, record *domain.CLITokenRecord, _ time.Time) error {
	r.tokens[record.TokenDigest] = *record
	return nil
}
func (r *panelCLIRepository) GetCLITokenByDigest(_ context.Context, digest string) (*domain.CLITokenRecord, error) {
	record, ok := r.tokens[digest]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return &record, nil
}
func (r *panelCLIRepository) TouchCLIToken(_ context.Context, digest string, usedAt time.Time) error {
	record, ok := r.tokens[digest]
	if !ok {
		return domain.ErrNotFound
	}
	record.LastUsedAt = usedAt
	r.tokens[digest] = record
	return nil
}
func (r *panelCLIRepository) RevokeCLIToken(context.Context, string, string, time.Time) error {
	return nil
}
func (r *panelCLIRepository) RevokeCLITokensByWebUser(context.Context, string, time.Time) error {
	return nil
}

func (s *backendPanelState) ListWorkerBackends(_ context.Context, workerID string) ([]openruntime.BackendRegistration, error) {
	if s.backendErr != nil {
		return nil, s.backendErr
	}
	return s.backends[workerID], nil
}

func (s *testPanelState) ListAgents(context.Context, int) ([]domain.AgentIdentity, error) {
	return s.agents, nil
}

func (s *testPanelState) ListWorkers(context.Context, int) ([]domain.WorkerInstance, error) {
	return s.workers, nil
}

func (s *testPanelState) GetWorkerInstance(_ context.Context, workerID string) (*domain.WorkerInstance, error) {
	for index := range s.workers {
		if s.workers[index].ID == workerID {
			worker := s.workers[index]
			return &worker, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *testPanelState) GetMailboxItem(_ context.Context, itemID string) (*domain.MailboxItem, error) {
	for index := range s.mailboxes {
		if s.mailboxes[index].ID == itemID {
			item := s.mailboxes[index]
			return &item, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *testPanelState) ListTasks(context.Context, string, int) ([]domain.Task, error) {
	return s.tasks, nil
}

func (s *testPanelState) QueryTasks(_ context.Context, agentID, delegatedFrom string, status domain.TaskStatus, _ time.Time, _ time.Time, text, cursorUpdatedAt, cursorTaskID string, limit int) ([]domain.Task, error) {
	result := make([]domain.Task, 0, limit)
	for _, task := range s.tasks {
		if agentID != "" && task.TargetAgentID != agentID || status != "" && task.Status != status {
			continue
		}
		if delegatedFrom != "" {
			if task.ParentTaskID == nil || task.TargetAgentID == delegatedFrom {
				continue
			}
			parent, err := s.GetTask(context.Background(), *task.ParentTaskID)
			if err != nil || parent.TargetAgentID != delegatedFrom {
				continue
			}
		}
		if text != "" && !strings.Contains(strings.ToLower(task.ID+" "+task.TargetAgentID+" "+task.Content), strings.ToLower(text)) {
			continue
		}
		if cursorUpdatedAt != "" && !(task.UpdatedAt < cursorUpdatedAt || task.UpdatedAt == cursorUpdatedAt && task.ID < cursorTaskID) {
			continue
		}
		result = append(result, task)
		if len(result) == limit {
			break
		}
	}
	return result, nil
}

func (s *testPanelState) ListJournal(_ context.Context, after int64, limit int) ([]domain.JournalEvent, error) {
	result := make([]domain.JournalEvent, 0, limit)
	for _, event := range s.journal {
		if event.Sequence > after {
			result = append(result, event)
		}
		if len(result) == limit {
			break
		}
	}
	return result, nil
}

func (s *testPanelState) ListTaskJournal(_ context.Context, taskID string, after int64, limit int) ([]domain.JournalEvent, error) {
	result := make([]domain.JournalEvent, 0, limit)
	for _, event := range s.journal {
		if event.Sequence <= after || (event.AggregateType != "task" || event.AggregateID != taskID) {
			continue
		}
		result = append(result, event)
		if len(result) == limit {
			break
		}
	}
	return result, nil
}

func (s *testPanelState) ListTaskJournalBefore(_ context.Context, taskID string, before int64, limit int) ([]domain.JournalEvent, error) {
	result := make([]domain.JournalEvent, 0, limit)
	for index := len(s.journal) - 1; index >= 0; index-- {
		event := s.journal[index]
		if event.Sequence >= before || event.AggregateType != "task" || event.AggregateID != taskID {
			continue
		}
		result = append(result, event)
		if len(result) == limit {
			break
		}
	}
	for left, right := 0, len(result)-1; left < right; left, right = left+1, right-1 {
		result[left], result[right] = result[right], result[left]
	}
	if s.afterHistoryQuery != nil {
		hook := s.afterHistoryQuery
		s.afterHistoryQuery = nil
		hook()
	}
	return result, nil
}

func (s *testPanelState) ListTaskJournalRange(_ context.Context, taskID string, after, through int64, limit int) ([]domain.JournalEvent, error) {
	result := make([]domain.JournalEvent, 0, limit)
	for _, event := range s.journal {
		if event.Sequence <= after || event.Sequence > through || event.AggregateType != "task" || event.AggregateID != taskID {
			continue
		}
		result = append(result, event)
		if len(result) == limit {
			break
		}
	}
	return result, nil
}

func (s *testPanelState) GetTask(_ context.Context, taskID string) (*domain.Task, error) {
	for index := range s.tasks {
		if s.tasks[index].ID == taskID {
			task := s.tasks[index]
			return &task, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *testPanelState) ListMessages(_ context.Context, taskID string) ([]domain.Message, error) {
	var result []domain.Message
	for _, message := range s.messages {
		if message.TaskID == taskID {
			result = append(result, message)
		}
	}
	return result, nil
}

func (s *testPanelState) GetMessage(_ context.Context, messageID string) (*domain.Message, error) {
	for index := range s.messages {
		if s.messages[index].ID == messageID {
			message := s.messages[index]
			return &message, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *testPanelState) ListMailbox(context.Context, string, int64, int) ([]domain.MailboxItem, error) {
	return nil, nil
}

func (s *testPanelState) GetRunAttempt(_ context.Context, runID string) (*domain.RunAttempt, error) {
	for index := range s.runs {
		if s.runs[index].ID == runID {
			run := s.runs[index]
			return &run, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *testPanelState) ListRunAttemptsForTask(_ context.Context, taskID string, limit int) ([]domain.RunAttempt, error) {
	runs := make([]domain.RunAttempt, 0, limit)
	for _, run := range s.runs {
		if run.TaskID != taskID {
			continue
		}
		runs = append(runs, run)
		if len(runs) == limit {
			break
		}
	}
	return runs, nil
}

func (s *testPanelState) ListPendingApprovals(context.Context) ([]domain.ApprovalRequest, error) {
	return s.approvals, nil
}

func (s *testPanelState) GetApprovalRequest(_ context.Context, approvalID string) (*domain.ApprovalRequest, error) {
	for index := range s.approvals {
		if s.approvals[index].ID == approvalID {
			approval := s.approvals[index]
			return &approval, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *testPanelState) LatestJournalSequence(context.Context) (int64, error) {
	if len(s.journal) == 0 {
		return 0, nil
	}
	return s.journal[len(s.journal)-1].Sequence, nil
}

func (s *testPanelState) JournalSequenceBounds(context.Context) (domain.JournalSequenceBounds, error) {
	var bounds domain.JournalSequenceBounds
	for _, event := range s.journal {
		if bounds.Earliest == 0 || event.Sequence < bounds.Earliest {
			bounds.Earliest = event.Sequence
		}
		if event.Sequence > bounds.Latest {
			bounds.Latest = event.Sequence
		}
	}
	return bounds, nil
}

type rejectingCommandState struct{}

func (rejectingCommandState) CreateTask(context.Context, *domain.Task, *domain.Message, *domain.MailboxItem, *domain.JournalEvent) (*domain.CreateTaskResult, error) {
	return nil, errors.New("unexpected CreateTask call")
}

func (rejectingCommandState) GetTask(context.Context, string) (*domain.Task, error) {
	return nil, errors.New("unexpected GetTask call")
}

func (rejectingCommandState) CreateMessage(context.Context, int64, *domain.Message, *domain.MailboxItem, *domain.JournalEvent) (*domain.CreateMessageResult, error) {
	return nil, errors.New("unexpected CreateMessage call")
}

func (rejectingCommandState) RequestTaskCancel(context.Context, string, int64, string, *domain.MailboxItem, *domain.JournalEvent, *domain.JournalEvent) (*domain.Task, *domain.MailboxItem, error) {
	return nil, nil, errors.New("unexpected RequestTaskCancel call")
}

func (rejectingCommandState) GetApprovalRequest(context.Context, string) (*domain.ApprovalRequest, error) {
	return nil, errors.New("unexpected GetApprovalRequest call")
}

func (rejectingCommandState) DecideApprovalAtVersion(context.Context, string, int64, *domain.ApprovalDecision, *domain.MailboxItem, *domain.JournalEvent, *domain.JournalEvent) (*domain.ApprovalDecision, *domain.MailboxItem, error) {
	return nil, nil, errors.New("unexpected DecideApproval call")
}

type authenticatedPanel struct {
	handler *Handler
	session *web.Session
	cookie  *http.Cookie
}

func newAuthenticatedPanel(t *testing.T, role web.Role, state State) authenticatedPanel {
	t.Helper()
	digest, err := web.HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	manager := web.NewManager(web.Config{})
	if err := manager.AddUser(web.User{
		ID: "human-owner", WebUserID: "web-owner", Username: "owner", Roles: []web.Role{role}, PasswordDigest: digest,
	}); err != nil {
		t.Fatal(err)
	}
	session, err := manager.Login("owner", "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	cookieResponse := httptest.NewRecorder()
	web.SetSessionCookie(cookieResponse, session)
	commands, err := controlplane.NewCommandService(rejectingCommandState{}, nil, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(state, commands, manager)
	if err != nil {
		t.Fatal(err)
	}
	return authenticatedPanel{handler: handler, session: session, cookie: cookieResponse.Result().Cookies()[0]}
}

func newCLIAuthenticatedPanel(t *testing.T, role domain.WebRole) (*Handler, string) {
	t.Helper()
	digest, err := web.HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)
	repository := &panelCLIRepository{installationID: "installation-test", tokens: make(map[string]domain.CLITokenRecord),
		user: domain.WebUserRecord{ID: "web-user", PrincipalID: "human-user", Username: "user", PasswordDigest: digest,
			Roles: []domain.WebRole{role}, Status: domain.IdentityActive, PasswordSetAt: now, CreatedAt: now, UpdatedAt: now}}
	service, err := cliauth.NewService(repository, cliauth.Config{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	issued, err := service.Login(context.Background(), "user", "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	commands, err := controlplane.NewCommandService(rejectingCommandState{}, nil, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewCLIHandler(&testPanelState{}, commands, service)
	if err != nil {
		t.Fatal(err)
	}
	handler.now = func() time.Time { return now }
	return handler, issued.Token
}

func TestOverviewRequiresSessionAndExposesLatestSequence(t *testing.T) {
	state := &testPanelState{journal: []domain.JournalEvent{{Sequence: 7}}, workers: []domain.WorkerInstance{{
		ID: "worker-safe", AgentID: "quote", Generation: 2, Status: domain.WorkerStatusOnline,
		FencingToken: 987654321, AuthenticatedPrincipal: "private-worker-principal",
	}}}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)

	unauthenticated := httptest.NewRecorder()
	panel.handler.ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodGet, "/api/observe/v1/overview", nil))
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d", unauthenticated.Code)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/observe/v1/overview", nil)
	request.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		LatestSequence int64 `json:"latest_sequence"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.LatestSequence != 7 {
		t.Fatalf("overview body=%s err=%v", response.Body.String(), err)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("overview cache policy=%q", response.Header().Get("Cache-Control"))
	}
	if strings.Contains(response.Body.String(), "987654321") || strings.Contains(response.Body.String(), "private-worker-principal") || strings.Contains(response.Body.String(), "fencing_token") {
		t.Fatalf("overview leaked Worker security material: %s", response.Body.String())
	}
}

func TestTasksUsesBoundStableCursorAndSafeSummaryProjection(t *testing.T) {
	parentID := "task-parent"
	state := &testPanelState{tasks: []domain.Task{
		{ID: "task-c", ParentTaskID: &parentID, TargetAgentID: "quote", Status: domain.TaskStatusRunning, Content: "third\nprivate body", UpdatedAt: "2026-09-05T12:00:00Z"},
		{ID: "task-b", TargetAgentID: "quote", Status: domain.TaskStatusRunning, Content: "second", UpdatedAt: "2026-09-05T12:00:00Z"},
		{ID: "task-a", TargetAgentID: "quote", Status: domain.TaskStatusRunning, Content: "first", UpdatedAt: "2026-09-05T11:00:00Z"},
	}}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	request := httptest.NewRequest(http.MethodGet, "/api/observe/v1/tasks?agent_id=quote&status=running&query=t&limit=2", nil)
	request.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("task list status=%d body=%s", response.Code, response.Body.String())
	}
	var first openapi.TaskListPage
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if len(first.Tasks) != 2 || first.Tasks[0].ID != "task-c" || first.Tasks[0].Summary != "third" || first.Tasks[0].ParentTaskID == nil || *first.Tasks[0].ParentTaskID != parentID || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first task page=%+v", first)
	}
	if strings.Contains(response.Body.String(), "private body") || strings.Contains(response.Body.String(), "content") {
		t.Fatalf("task list leaked full content: %s", response.Body.String())
	}

	delegatedRequest := httptest.NewRequest(http.MethodGet, request.URL.String()+"&delegated_from_agent_id=pay&cursor="+first.NextCursor, nil)
	denied := httptest.NewRecorder()
	panel.handler.ServeHTTP(denied, delegatedRequest)
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("delegated filter without session status=%d", denied.Code)
	}
	delegatedRequest.AddCookie(panel.cookie)
	mismatched := httptest.NewRecorder()
	panel.handler.ServeHTTP(mismatched, delegatedRequest)
	if mismatched.Code != http.StatusBadRequest {
		t.Fatalf("delegated filter reused cursor status=%d", mismatched.Code)
	}

	badCursorRequest := httptest.NewRequest(http.MethodGet, "/api/observe/v1/tasks?agent_id=other&status=running&query=t&limit=2&cursor="+first.NextCursor, nil)
	badCursorRequest.AddCookie(panel.cookie)
	badCursorResponse := httptest.NewRecorder()
	panel.handler.ServeHTTP(badCursorResponse, badCursorRequest)
	if badCursorResponse.Code != http.StatusBadRequest {
		t.Fatalf("cursor reused across filters status=%d body=%s", badCursorResponse.Code, badCursorResponse.Body.String())
	}
}

func TestExecutionOptionsRemovesWorkerConfigPath(t *testing.T) {
	state := &backendPanelState{
		testPanelState: &testPanelState{workers: []domain.WorkerInstance{{ID: "worker-1", AgentID: "quote"}}},
		backends: map[string][]openruntime.BackendRegistration{
			"worker-1": {{
				BackendID:  "local",
				Descriptor: openruntime.AdapterDescriptor{AdapterID: "agy", NetworkModes: []string{"named_profile"}},
				Health:     openruntime.BackendHealthy,
				Network:    domain.NetworkPolicy{Mode: domain.NetworkNamedProfile, ProfileID: "proxy-main", ProfileVersion: 3, ConfigFile: "/run/private/proxy.conf"},
			}},
		},
	}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveExecutionOptionsPath, nil)
	request.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("execution options status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "/run/private") || strings.Contains(response.Body.String(), "config_file") {
		t.Fatalf("execution options leaked worker config path: %s", response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "proxy-main") || !strings.Contains(response.Body.String(), "named_profile") {
		t.Fatalf("execution options lost safe capability data: %s", response.Body.String())
	}
}

func TestTaskDetailSeparatesHistoryAndLiveCursors(t *testing.T) {
	parentID := "task-parent"
	task := domain.Task{ID: "task-observe", ParentTaskID: &parentID, TargetAgentID: "quote", Status: domain.TaskStatusRunning, Content: "observe", UpdatedAt: "2026-09-05T12:00:00Z"}
	state := &testPanelState{tasks: []domain.Task{task}}
	for sequence := int64(1); sequence <= 5; sequence++ {
		state.journal = append(state.journal, domain.JournalEvent{Sequence: sequence, ID: fmt.Sprintf("event-%d", sequence), AggregateType: "task", AggregateID: task.ID, EventType: "task.updated"})
	}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	request := httptest.NewRequest(http.MethodGet, "/api/observe/v1/tasks/task-observe?limit=2", nil)
	request.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("task detail status=%d body=%s", response.Code, response.Body.String())
	}
	var detail openapi.TaskReadModel
	if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Task.ParentTaskID == nil || *detail.Task.ParentTaskID != parentID {
		t.Fatalf("missing parent task in detail: %+v", detail.Task)
	}
	if len(detail.Events) != 2 || detail.Events[0].Sequence != 4 || detail.Events[1].Sequence != 5 || !detail.HasOlderEvents || detail.HistoryBeforeSequence != 4 || detail.LiveAfterSequence != 5 {
		t.Fatalf("initial detail cursors=%+v", detail)
	}

	olderRequest := httptest.NewRequest(http.MethodGet, "/api/observe/v1/tasks/task-observe?before_sequence=4&limit=2", nil)
	olderRequest.AddCookie(panel.cookie)
	olderResponse := httptest.NewRecorder()
	panel.handler.ServeHTTP(olderResponse, olderRequest)
	if err := json.Unmarshal(olderResponse.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Events) != 2 || detail.Events[0].Sequence != 2 || detail.Events[1].Sequence != 3 || !detail.HasOlderEvents || detail.HistoryBeforeSequence != 2 {
		t.Fatalf("older detail cursors=%+v", detail)
	}
}

func TestTaskDetailWatermarkDoesNotSkipConcurrentTerminalEvent(t *testing.T) {
	task := domain.Task{ID: "task-race", TargetAgentID: "quote", Status: domain.TaskStatusRunning, Content: "race", Version: 1, UpdatedAt: "2026-09-05T12:00:00Z"}
	state := &testPanelState{tasks: []domain.Task{task}, journal: []domain.JournalEvent{{Sequence: 5, ID: "running", AggregateType: "task", AggregateID: task.ID, EventType: "task.running"}}}
	state.afterHistoryQuery = func() {
		state.tasks[0].Status = domain.TaskStatusSucceeded
		state.tasks[0].Version = 2
		state.journal = append(state.journal, domain.JournalEvent{Sequence: 6, ID: "succeeded", AggregateType: "task", AggregateID: task.ID, EventType: "task.succeeded"})
	}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)

	initialRequest := httptest.NewRequest(http.MethodGet, "/api/observe/v1/tasks/task-race?limit=2", nil)
	initialRequest.AddCookie(panel.cookie)
	initialResponse := httptest.NewRecorder()
	panel.handler.ServeHTTP(initialResponse, initialRequest)
	var initial openapi.TaskReadModel
	if err := json.Unmarshal(initialResponse.Body.Bytes(), &initial); err != nil {
		t.Fatal(err)
	}
	if initial.Task.Status != domain.TaskStatusSucceeded || initial.LiveAfterSequence != 5 {
		t.Fatalf("initial concurrent snapshot=%+v", initial)
	}

	liveRequest := httptest.NewRequest(http.MethodGet, "/api/observe/v1/tasks/task-race?after_sequence=5&limit=2", nil)
	liveRequest.AddCookie(panel.cookie)
	liveResponse := httptest.NewRecorder()
	panel.handler.ServeHTTP(liveResponse, liveRequest)
	var live openapi.TaskReadModel
	if err := json.Unmarshal(liveResponse.Body.Bytes(), &live); err != nil {
		t.Fatal(err)
	}
	if len(live.Events) != 1 || live.Events[0].Sequence != 6 || live.LiveAfterSequence != 6 || live.HasMoreLiveEvents {
		t.Fatalf("live catch-up=%+v", live)
	}
}

func TestTaskDetailRejectsLiveCursorAheadOfSnapshot(t *testing.T) {
	state := &testPanelState{tasks: []domain.Task{{ID: "task-reset", TargetAgentID: "quote", Status: domain.TaskStatusRunning}}}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	request := httptest.NewRequest(http.MethodGet, "/api/observe/v1/tasks/task-reset?after_sequence=9", nil)
	request.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("ahead cursor status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestTaskDetailProjectsSafeRunEvidence(t *testing.T) {
	known := false
	resolved, err := json.Marshal(domain.ResolvedExecutionSpec{Spec: domain.ExecutionSpec{Network: domain.NetworkPolicy{
		Mode: domain.NetworkNamedProfile, ProfileID: "proxy-main", ProfileVersion: 4,
		PolicyVersion: 7, BindingRevision: 9,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(openruntime.TurnResult{
		Status: openruntime.TurnResultSucceeded, ProviderSessionID: "provider-session-secret",
		Result: "runtime body", SideEffectsKnown: true, RuntimeSideEffectsKnown: &known,
	})
	if err != nil {
		t.Fatal(err)
	}
	state := &testPanelState{
		tasks:   []domain.Task{{ID: "task-evidence", TargetAgentID: "quote", Status: domain.TaskStatusUncertain}},
		workers: []domain.WorkerInstance{{ID: "worker-historical", Generation: 12}},
		runs: []domain.RunAttempt{
			{ID: "run-valid", TaskID: "task-evidence", AgentID: "quote", Status: domain.RunAttemptSucceeded,
				WorkerInstanceID: "worker-historical", ResolvedExecutionJSON: string(resolved), ResultJSON: string(result)},
			{ID: "run-invalid", TaskID: "task-evidence", AgentID: "quote", Status: domain.RunAttemptSucceeded,
				WorkerInstanceID: "worker-missing", ResolvedExecutionJSON: `{}`, ResultJSON: `{"status":`},
		},
	}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	request := httptest.NewRequest(http.MethodGet, "/api/observe/v1/tasks/task-evidence", nil)
	request.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("task detail status=%d body=%s", response.Code, response.Body.String())
	}
	var detail openapi.TaskReadModel
	if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.RunAttempts) != 2 {
		t.Fatalf("run projections=%+v", detail.RunAttempts)
	}
	valid := detail.RunAttempts[0]
	if valid.WorkerGeneration == nil || *valid.WorkerGeneration != 12 || valid.NetworkMode != domain.NetworkNamedProfile ||
		valid.NetworkProfileID != "proxy-main" || valid.NetworkProfileVersion != 4 || valid.NetworkPolicyVersion != 7 || valid.NetworkBindingRevision != 9 {
		t.Fatalf("run identity/network projection=%+v", valid)
	}
	if valid.TurnResultState != "available" || valid.TurnResult == nil || valid.TurnResult.Body != "runtime body" ||
		valid.TurnResult.RuntimeSideEffectsKnown == nil || *valid.TurnResult.RuntimeSideEffectsKnown ||
		valid.TurnResult.SideEffectsSource != "runtime_reported" || valid.TurnResult.BusinessVerificationSource != "not_recorded" {
		t.Fatalf("turn result projection=%+v", valid)
	}
	invalid := detail.RunAttempts[1]
	if invalid.WorkerGeneration != nil || invalid.TurnResult != nil || invalid.TurnResultState != "invalid" {
		t.Fatalf("invalid run projection=%+v", invalid)
	}
	if strings.Contains(response.Body.String(), "provider-session-secret") || strings.Contains(response.Body.String(), "side_effects_known\":true") {
		t.Fatalf("task detail leaked non-observation result fields: %s", response.Body.String())
	}
}

func TestRuntimeTimelineUsesSafeStructuredProjection(t *testing.T) {
	events, err := projectEvents([]domain.JournalEvent{{
		Sequence: 4, AggregateType: "runtime", AggregateID: "run-1", EventType: "runtime.turn.output",
		Payload: json.RawMessage(`{"runtime_event_type":"turn.output","payload":{"stage":"running","text":"working token=top-secret","stderr":"raw stderr","reasoning":"hidden"},"occurred_at":"2026-09-14T00:00:00Z"}`),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Output == nil || events[0].Output.Text != "working token=[REDACTED]" {
		t.Fatalf("safe output projection=%+v", events)
	}
	encoded, err := json.Marshal(events[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"top-secret", "raw stderr", "hidden", "reasoning"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("timeline leaked %q: %s", forbidden, encoded)
		}
	}
	empty, err := projectEvents([]domain.JournalEvent{{
		Sequence: 5, AggregateType: "runtime", AggregateID: "run-1", EventType: "runtime.event",
		Payload: json.RawMessage(`{"runtime_event_type":"event","occurred_at":"2026-09-14T00:00:00Z"}`),
	}})
	if err != nil || len(empty) != 1 || empty[0].Output != nil {
		t.Fatalf("valid runtime event without safe output projection=%+v error=%v", empty, err)
	}
}

func TestHealthIsPublicMinimalJSONProbe(t *testing.T) {
	panel := newAuthenticatedPanel(t, web.RoleOwner, &testPanelState{})

	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, openapi.ObserveHealthPath, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("health status=%d body=%s", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("health content type=%q", got)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("health cache policy=%q", got)
	}
	if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("health content type options=%q", got)
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("health body=%s err=%v", response.Body.String(), err)
	}
	if len(body) != 1 || body["status"] != "ok" {
		t.Fatalf("health body=%s", response.Body.String())
	}
	for _, sensitive := range []string{"database", "worker", "version", "path", "credential", "internal", "error"} {
		if strings.Contains(strings.ToLower(response.Body.String()), sensitive) {
			t.Fatalf("health body contains sensitive term %q: %s", sensitive, response.Body.String())
		}
	}

	for _, method := range []string{http.MethodPost, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			request := httptest.NewRequest(method, openapi.ObserveHealthPath, strings.NewReader(`{"status":"bad"}`))
			methodResponse := httptest.NewRecorder()
			panel.handler.ServeHTTP(methodResponse, request)
			if methodResponse.Code != http.StatusMethodNotAllowed {
				t.Fatalf("health %s status=%d body=%s", method, methodResponse.Code, methodResponse.Body.String())
			}
		})
	}

	unauthenticatedOverview := httptest.NewRecorder()
	panel.handler.ServeHTTP(unauthenticatedOverview, httptest.NewRequest(http.MethodGet, openapi.ObserveOverviewPath, nil))
	if unauthenticatedOverview.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated overview status=%d body=%s", unauthenticatedOverview.Code, unauthenticatedOverview.Body.String())
	}
}

func TestControlRejectsViewerCSRFAndMismatchedIdempotencyHeader(t *testing.T) {
	body := []byte(`{"meta":{"idempotency_key":"body-key"},"target_agent_id":"quote-service","organization_id":"default","dispatch_mode":"direct","content":"test"}`)

	viewer := newAuthenticatedPanel(t, web.RoleViewer, &testPanelState{})
	viewerRequest := httptest.NewRequest(http.MethodPost, "/api/control/v1/tasks", bytes.NewReader(body))
	viewerRequest.AddCookie(viewer.cookie)
	viewerRequest.Header.Set("X-CSRF-Token", viewer.session.CSRFToken)
	viewerRequest.Header.Set("Idempotency-Key", "body-key")
	viewerResponse := httptest.NewRecorder()
	viewer.handler.ServeHTTP(viewerResponse, viewerRequest)
	if viewerResponse.Code != http.StatusForbidden {
		t.Fatalf("viewer status=%d body=%s", viewerResponse.Code, viewerResponse.Body.String())
	}

	owner := newAuthenticatedPanel(t, web.RoleOwner, &testPanelState{})
	for name, testCase := range map[string]struct {
		csrf, idempotency string
		expected          int
	}{
		"missing csrf":      {idempotency: "body-key", expected: http.StatusForbidden},
		"incorrect csrf":    {csrf: "incorrect", idempotency: "body-key", expected: http.StatusForbidden},
		"missing header":    {csrf: owner.session.CSRFToken, expected: http.StatusBadRequest},
		"mismatched header": {csrf: owner.session.CSRFToken, idempotency: "other-key", expected: http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/control/v1/tasks", bytes.NewReader(body))
			request.AddCookie(owner.cookie)
			request.Header.Set("X-CSRF-Token", testCase.csrf)
			request.Header.Set("Idempotency-Key", testCase.idempotency)
			response := httptest.NewRecorder()
			owner.handler.ServeHTTP(response, request)
			if response.Code != testCase.expected {
				t.Fatalf("status=%d want=%d body=%s", response.Code, testCase.expected, response.Body.String())
			}
		})
	}
}

type cancelingRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

type failingSSEWriter struct {
	header http.Header
	status int
}

func (w *failingSSEWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}
func (w *failingSSEWriter) WriteHeader(status int) { w.status = status }
func (w *failingSSEWriter) Write([]byte) (int, error) {
	return 0, errors.New("injected SSE write failure")
}
func (w *failingSSEWriter) Flush() {}

func (r *cancelingRecorder) Flush() {
	r.cancel()
}

func TestSSEReplaysAfterHighestClientSequence(t *testing.T) {
	state := &testPanelState{journal: []domain.JournalEvent{
		{Sequence: 1, ID: "event-1", EventType: "one"},
		{Sequence: 2, ID: "event-2", EventType: "two"},
		{Sequence: 3, ID: "event-3", EventType: "three"},
		{Sequence: 4, ID: "event-4", EventType: "four"},
	}}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "/api/observe/v1/events/stream?mode=normal&after_sequence=2", nil).WithContext(ctx)
	request.Header.Set("Last-Event-ID", "3")
	request.AddCookie(panel.cookie)
	response := &cancelingRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}

	panel.handler.ServeHTTP(response, request)

	if !strings.Contains(response.Body.String(), "id: 4\n") || strings.Contains(response.Body.String(), "id: 3\n") {
		t.Fatalf("unexpected SSE replay: %q", response.Body.String())
	}
	if response.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatalf("SSE buffering header=%q", response.Header().Get("X-Accel-Buffering"))
	}
}

func TestSSERetentionGapIsStructuredBeforeStreamStarts(t *testing.T) {
	state := &testPanelState{journal: []domain.JournalEvent{
		{Sequence: 10, ID: "event-10", EventType: "task.created"},
		{Sequence: 11, ID: "event-11", EventType: "task.running"},
	}}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal&after_sequence=8", nil)
	request.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict || response.Header().Get("Content-Type") != "application/json" ||
		response.Flushed || strings.Contains(response.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("gap response status=%d content-type=%q flushed=%v body=%q", response.Code, response.Header().Get("Content-Type"), response.Flushed, response.Body.String())
	}
	var apiError openapi.ErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &apiError); err != nil || apiError.Code != openapi.ErrorEventCursorExpired {
		t.Fatalf("gap error=%+v decode=%v body=%q", apiError, err, response.Body.String())
	}
}

func TestSSERetentionBoundariesRemainReadable(t *testing.T) {
	tests := []struct {
		name       string
		journal    []domain.JournalEvent
		after      string
		wantEvent  string
		cancelSoon bool
	}{
		{name: "empty journal", after: "0", cancelSoon: true},
		{name: "after zero", journal: []domain.JournalEvent{{Sequence: 10, ID: "event-10", EventType: "task.created"}}, after: "0", wantEvent: "id: 10\n"},
		{name: "earliest predecessor", journal: []domain.JournalEvent{{Sequence: 10, ID: "event-10", EventType: "task.created"}}, after: "9", wantEvent: "id: 10\n"},
		{name: "earliest sequence", journal: []domain.JournalEvent{{Sequence: 10, ID: "event-10", EventType: "task.created"}}, after: "10", cancelSoon: true},
		{name: "ahead of latest", journal: []domain.JournalEvent{{Sequence: 10, ID: "event-10", EventType: "task.created"}}, after: "11", cancelSoon: true},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			state := &testPanelState{journal: testCase.journal}
			panel := newAuthenticatedPanel(t, web.RoleOwner, state)
			ctx, cancel := context.WithCancel(context.Background())
			if testCase.cancelSoon {
				cancel()
			} else {
				defer cancel()
			}
			request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal&after_sequence="+testCase.after, nil).WithContext(ctx)
			request.AddCookie(panel.cookie)
			response := &cancelingRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
			panel.handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/event-stream" {
				t.Fatalf("boundary status=%d content-type=%q body=%q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
			if testCase.wantEvent != "" && !strings.Contains(response.Body.String(), testCase.wantEvent) {
				t.Fatalf("boundary omitted %q: %q", testCase.wantEvent, response.Body.String())
			}
		})
	}
}

func TestSSEAgentFilterIncludesOnlyMatchingSafeRuntimeEvents(t *testing.T) {
	state := &testPanelState{
		tasks:    []domain.Task{validSSETask("task-quote", "quote"), validSSETask("task-risk", "risk")},
		messages: []domain.Message{validSSEMessage("message-quote", "task-quote", "quote"), validSSEMessage("message-risk", "task-risk", "risk")},
		approvals: []domain.ApprovalRequest{
			validSSEApproval("approval-quote", "task-quote"), validSSEApproval("approval-risk", "task-risk"),
		},
		runs: []domain.RunAttempt{{ID: "run-quote", AgentID: "quote"}, {ID: "run-risk", AgentID: "risk"}},
		journal: []domain.JournalEvent{
			{Sequence: 1, ID: "event-risk", AggregateType: "runtime", AggregateID: "run-risk", EventType: "runtime.turn.output", Payload: json.RawMessage(`{"payload":{"text":"risk"}}`)},
			{Sequence: 2, ID: "event-quote", AggregateType: "runtime", AggregateID: "run-quote", EventType: "runtime.turn.output", Payload: json.RawMessage(`{"payload":{"text":"quote token=private"}}`)},
			{Sequence: 3, ID: "event-message-risk", AggregateType: "message", AggregateID: "message-risk", EventType: "message.created"},
			{Sequence: 4, ID: "event-message-quote", AggregateType: "message", AggregateID: "message-quote", EventType: "message.created"},
			{Sequence: 5, ID: "event-approval-risk", AggregateType: "approval_request", AggregateID: "approval-risk", EventType: "approval.requested"},
			{Sequence: 6, ID: "event-approval-quote", AggregateType: "approval_request", AggregateID: "approval-quote", EventType: "approval.requested"},
		},
	}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "/api/observe/v1/events/stream?mode=normal&agent_id=quote", nil).WithContext(ctx)
	request.AddCookie(panel.cookie)
	response := &cancelingRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	panel.handler.ServeHTTP(response, request)
	body := response.Body.String()
	if strings.Contains(body, "risk") || !strings.Contains(body, `"text":"quote token=[REDACTED]"`) || strings.Contains(body, "private") ||
		!strings.Contains(body, "event-message-quote") || !strings.Contains(body, "event-approval-quote") {
		t.Fatalf("agent-filtered SSE body=%q", body)
	}
}

func TestSSEAgentFilterIncludesSafeWorkerDrainSnapshot(t *testing.T) {
	state := &backendPanelState{testPanelState: &testPanelState{
		workers: []domain.WorkerInstance{{
			ID: "worker-quote", AgentID: "quote", Generation: 8, Status: domain.WorkerStatusDraining,
			FencingToken: 998877, AuthenticatedPrincipal: "private-worker-principal",
		}},
		journal: []domain.JournalEvent{{
			Sequence: 1, ID: "event-worker-draining", AggregateType: "worker_instance", AggregateID: "worker-quote", EventType: "worker.heartbeat",
		}},
	}, backends: map[string][]openruntime.BackendRegistration{"worker-quote": {{
		BackendID: "local", Health: openruntime.BackendUnavailable,
		Descriptor: openruntime.AdapterDescriptor{AdapterID: "private-descriptor", BackendOptionsJSON: json.RawMessage(`{"diagnostic":"private-backend-diagnostic"}`)},
		Network:    domain.NetworkPolicy{Mode: domain.NetworkNamedProfile, ConfigFile: "/private/network-policy"},
	}}}}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal&agent_id=quote", nil).WithContext(ctx)
	request.AddCookie(panel.cookie)
	response := &cancelingRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	panel.handler.ServeHTTP(response, request)
	body := response.Body.String()
	if !strings.Contains(body, `"worker":{"worker_instance_id":"worker-quote","agent_id":"quote","generation":8`) ||
		!strings.Contains(body, `"backend_health":{"local":"unavailable"}`) || !strings.Contains(body, `"status":"draining"`) {
		t.Fatalf("worker drain snapshot missing from SSE: %q", body)
	}
	for _, forbidden := range []string{"998877", "private-worker-principal", "fencing_token", "authenticated_principal",
		"private-descriptor", "private-backend-diagnostic", "/private/network-policy", "descriptor", "network"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("worker SSE leaked %q: %s", forbidden, body)
		}
	}
}

func TestSSEBackendProjectionFailureDoesNotSendOrCrossWorkerEvent(t *testing.T) {
	state := &backendPanelState{testPanelState: &testPanelState{
		workers: []domain.WorkerInstance{{ID: "worker-quote", AgentID: "quote", Generation: 8, Status: domain.WorkerStatusOnline}},
		journal: []domain.JournalEvent{
			{Sequence: 1, ID: "event-worker", AggregateType: "worker_instance", AggregateID: "worker-quote", EventType: "worker.heartbeat"},
			{Sequence: 2, ID: "event-after", AggregateType: "task", AggregateID: "task-after", EventType: "task.created"},
		},
	}, backendErr: errors.New("injected Backend projection failure")}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal", nil)
	request.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, request)
	if body := response.Body.String(); body != "" {
		t.Fatalf("failed Backend projection sent or crossed event: %q", body)
	}
}

func TestSSEOwnershipLookupFailuresPreserveCursorAndRecover(t *testing.T) {
	tests := []struct {
		name       string
		event      domain.JournalEvent
		failMethod string
		failErr    error
	}{
		{name: "task", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "task", AggregateID: "task-fail", EventType: "task.updated"}, failMethod: "GetTask", failErr: domain.ErrNotFound},
		{name: "run", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "run_attempt", AggregateID: "run-fail", EventType: "run_attempt.started"}, failMethod: "GetRunAttempt", failErr: errors.New("injected Run ownership failure")},
		{name: "runtime", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "runtime", AggregateID: "run-fail", EventType: "runtime.turn.output", Payload: json.RawMessage(`{"payload":{"text":"safe"}}`)}, failMethod: "GetRunAttempt", failErr: domain.ErrNotFound},
		{name: "worker", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "worker_instance", AggregateID: "worker-fail", EventType: "worker.heartbeat"}, failMethod: "GetWorkerInstance", failErr: errors.New("injected Worker ownership failure")},
		{name: "mailbox", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "mailbox_item", AggregateID: "mailbox-fail", EventType: "mailbox.claimed"}, failMethod: "GetMailboxItem", failErr: domain.ErrNotFound},
		{name: "mailbox Task", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "mailbox_item", AggregateID: "mailbox-fail", EventType: "mailbox.claimed"}, failMethod: "GetTask", failErr: errors.New("injected Mailbox Task ownership failure")},
		{name: "message", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "message", AggregateID: "message-fail", EventType: "message.created"}, failMethod: "GetMessage", failErr: domain.ErrNotFound},
		{name: "message Task", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "message", AggregateID: "message-fail", EventType: "message.created"}, failMethod: "GetTask", failErr: errors.New("injected Message Task ownership failure")},
		{name: "approval", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "approval_request", AggregateID: "approval-fail", EventType: "approval.requested"}, failMethod: "GetApprovalRequest", failErr: errors.New("injected Approval ownership failure")},
		{name: "approval Task", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "approval_request", AggregateID: "approval-fail", EventType: "approval.requested"}, failMethod: "GetTask", failErr: domain.ErrNotFound},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			state := newFaultingSSEState(testCase.event, testCase.failMethod, 1, testCase.failErr)
			panel := newAuthenticatedPanel(t, web.RoleOwner, state)
			assertSSEStopsBeforeEvent(t, panel, "0")
			assertSSERecoversEvents(t, panel, "0", 1, 2)
			if state.listWorkersCalls != 0 {
				t.Fatalf("ownership used truncated ListWorkers path %d times", state.listWorkersCalls)
			}
		})
	}
}

func TestSSEStateProjectionLookupFailuresPreserveCursorAndRecover(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		event      domain.JournalEvent
		failMethod string
		failAtCall int
	}{
		{name: "Run projection query", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "run_attempt", AggregateID: "run-fail", EventType: "run_attempt.started"}, failMethod: "GetRunAttempt", failAtCall: 2},
		{name: "Run Worker generation query", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "run_attempt", AggregateID: "run-fail", EventType: "run_attempt.started"}, failMethod: "GetWorkerInstance", failAtCall: 1},
		{name: "Worker projection query", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "worker_instance", AggregateID: "worker-fail", EventType: "worker.heartbeat"}, failMethod: "GetWorkerInstance", failAtCall: 2},
		{name: "Worker Backend projection query", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "worker_instance", AggregateID: "worker-fail", EventType: "worker.heartbeat"}, failMethod: "ListWorkerBackends", failAtCall: 1},
		{name: "Task projection query", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "task", AggregateID: "task-fail", EventType: "task.updated"}, failMethod: "GetTask", failAtCall: 2},
		{name: "Mailbox projection query", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "mailbox_item", AggregateID: "mailbox-fail", EventType: "mailbox.claimed"}, failMethod: "GetMailboxItem", failAtCall: 2},
		{name: "Message projection query", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "message", AggregateID: "message-fail", EventType: "message.created"}, failMethod: "GetMessage", failAtCall: 2},
		{name: "Approval projection query", event: domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "approval_request", AggregateID: "approval-fail", EventType: "approval.requested"}, failMethod: "GetApprovalRequest", failAtCall: 2},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			state := newFaultingSSEState(testCase.event, testCase.failMethod, testCase.failAtCall, errors.New("injected projection failure"))
			panel := newAuthenticatedPanel(t, web.RoleOwner, state)
			assertSSEStopsBeforeEvent(t, panel, "0")
			assertSSERecoversEvents(t, panel, "0", 1, 2)
		})
	}
}

func TestSSEProjectsSafeTaskMailboxMessageAndApprovalState(t *testing.T) {
	task := validSSETask("task-safe", "quote")
	task.Content = "question token=private"
	mailbox := domain.MailboxItem{Sequence: 1, ID: "mailbox-safe", TargetAgentID: "quote",
		Kind: domain.MailboxKindTask, Lane: domain.MailboxLaneWork, TaskID: task.ID,
		State: domain.MailboxStateClaimed, WorkerInstanceID: "worker-safe", FencingToken: 998877,
		LeaseUntil: ptrTime(time.Date(2026, 9, 19, 1, 0, 0, 0, time.UTC)), CreatedAt: time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC)}
	message := validSSEMessage("message-safe", task.ID, "quote")
	message.Content = "answer password=private"
	approval := validSSEApproval("approval-safe", task.ID)
	approval.ScopeDigest = "private-scope-digest"
	state := &testPanelState{
		tasks: []domain.Task{task}, mailboxes: []domain.MailboxItem{mailbox}, messages: []domain.Message{message},
		approvals: []domain.ApprovalRequest{approval}, journal: []domain.JournalEvent{
			{Sequence: 1, ID: "event-task-safe", AggregateType: "task", AggregateID: task.ID, EventType: "task.created"},
			{Sequence: 2, ID: "event-mailbox-safe", AggregateType: "mailbox_item", AggregateID: mailbox.ID, EventType: "mailbox.claimed"},
			{Sequence: 3, ID: "event-message-safe", AggregateType: "message", AggregateID: message.ID, EventType: "message.created"},
			{Sequence: 4, ID: "event-approval-safe", AggregateType: "approval_request", AggregateID: approval.ID, EventType: "approval.requested"},
		},
	}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal&agent_id=quote", nil).WithContext(ctx)
	request.AddCookie(panel.cookie)
	response := &cancelingRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	panel.handler.ServeHTTP(response, request)
	body := response.Body.String()
	for _, required := range []string{`"task_id":"task-safe"`, `"mailbox":{"mailbox_item_id":"mailbox-safe"`,
		`"message":{"message_id":"message-safe"`, `"approval":{"approval_request_id":"approval-safe"`, "[REDACTED]"} {
		if !strings.Contains(body, required) {
			t.Fatalf("safe SSE projection omitted %q: %s", required, body)
		}
	}
	for _, forbidden := range []string{"private", "998877", "scope_digest", "sender_principal", "idempotency", "fencing"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("safe SSE projection leaked %q: %s", forbidden, body)
		}
	}
}

func ptrTime(value time.Time) *time.Time { return &value }

func TestRunEventSnapshotRejectsInvalidIdentityGenerationAndStatus(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		mutate func(*testPanelState)
	}{
		{name: "Run identity", mutate: func(state *testPanelState) { state.runs[0].AgentID = "" }},
		{name: "Run Task identity", mutate: func(state *testPanelState) { state.runs[0].TaskID = "" }},
		{name: "Run Worker identity", mutate: func(state *testPanelState) { state.runs[0].WorkerInstanceID = "" }},
		{name: "Run status", mutate: func(state *testPanelState) { state.runs[0].Status = "invalid" }},
		{name: "Worker identity", mutate: func(state *testPanelState) { state.workers[0].AgentID = "other" }},
		{name: "Worker generation", mutate: func(state *testPanelState) { state.workers[0].Generation = 0 }},
		{name: "Worker status", mutate: func(state *testPanelState) { state.workers[0].Status = "invalid" }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			state := newFaultingSSEState(domain.JournalEvent{}, "", 0, nil)
			testCase.mutate(state.testPanelState)
			model, err := (&Handler{state: state}).runEventSnapshot(context.Background(), "run-fail")
			if err == nil || model != nil {
				t.Fatalf("invalid Run projection model=%+v error=%v", model, err)
			}
		})
	}
}

func TestSSEProjectionAndEncodingFailuresPreserveCursor(t *testing.T) {
	t.Run("runtime safe projection", func(t *testing.T) {
		event := domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "runtime", AggregateID: "run-fail",
			EventType: "runtime.turn.output", Payload: json.RawMessage(`{"payload":`)}
		state := newFaultingSSEState(event, "", 0, nil)
		panel := newAuthenticatedPanel(t, web.RoleOwner, state)
		assertSSEStopsBeforeEvent(t, panel, "0")
		state.journal[0].Payload = json.RawMessage(`{"payload":{"text":"recovered"}}`)
		assertSSERecoversEvents(t, panel, "0", 1, 2)
	})

	t.Run("JSON encoding", func(t *testing.T) {
		event := domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "task", AggregateID: "task-fail",
			EventType: "task.updated", CreatedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}
		state := newFaultingSSEState(event, "", 0, nil)
		panel := newAuthenticatedPanel(t, web.RoleOwner, state)
		assertSSEStopsBeforeEvent(t, panel, "0")
		state.journal[0].CreatedAt = time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)
		assertSSERecoversEvents(t, panel, "0", 1, 2)
	})
}

func TestSSEWriteFailureDoesNotCrossTaskEvent(t *testing.T) {
	event := domain.JournalEvent{Sequence: 1, ID: "event-fail", AggregateType: "task", AggregateID: "task-fail",
		EventType: "task.updated", CreatedAt: time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC)}
	state := newFaultingSSEState(event, "", 0, nil)
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal&agent_id=quote&after_sequence=0", nil)
	request.AddCookie(panel.cookie)
	panel.handler.ServeHTTP(&failingSSEWriter{}, request)
	assertSSERecoversEvents(t, panel, "0", 1, 2)
}

func newFaultingSSEState(event domain.JournalEvent, failMethod string, failAtCall int, failErr error) *faultingPanelState {
	base := &testPanelState{
		tasks: []domain.Task{
			validSSETask("task-fail", "quote"),
			validSSETask("task-after", "quote"),
		},
		mailboxes: []domain.MailboxItem{{Sequence: 1, ID: "mailbox-fail", TargetAgentID: "quote",
			Kind: domain.MailboxKindTask, Lane: domain.MailboxLaneWork, TaskID: "task-fail", State: domain.MailboxStatePending,
			CreatedAt: time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC)}},
		messages:  []domain.Message{validSSEMessage("message-fail", "task-fail", "quote")},
		approvals: []domain.ApprovalRequest{validSSEApproval("approval-fail", "task-fail")},
		runs: []domain.RunAttempt{{ID: "run-fail", TaskID: "task-fail", AgentID: "quote", Version: 1,
			Status: domain.RunAttemptRunning, WorkerInstanceID: "worker-fail"}},
		workers: []domain.WorkerInstance{{ID: "worker-fail", AgentID: "quote", Generation: 7, Status: domain.WorkerStatusOnline}},
		journal: []domain.JournalEvent{event, {
			Sequence: 2, ID: "event-after", AggregateType: "task", AggregateID: "task-after", EventType: "task.updated",
		}},
	}
	return &faultingPanelState{backendPanelState: &backendPanelState{testPanelState: base,
		backends: map[string][]openruntime.BackendRegistration{"worker-fail": {}}},
		failMethod: failMethod, failAtCall: failAtCall, failErr: failErr}
}

func validSSETask(id, agentID string) domain.Task {
	now := time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	return domain.Task{ID: id, Version: 1, SenderPrincipalID: "human-owner", TargetAgentID: agentID,
		OrganizationID: "org-main", DispatchMode: domain.DispatchModeDirect, IdempotencyKey: "idem-" + id,
		Content: "safe content", Status: domain.TaskStatusQueued, CreatedAt: now, UpdatedAt: now}
}

func validSSEMessage(id, taskID, agentID string) domain.Message {
	return domain.Message{ID: id, Version: 1, Sequence: 1, TaskID: taskID, SenderPrincipalID: "human-owner",
		TargetAgentID: agentID, Kind: domain.MessageKindInstruction, Content: "safe message",
		CreatedAt: time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)}
}

func validSSEApproval(id, taskID string) domain.ApprovalRequest {
	return domain.ApprovalRequest{ID: id, TaskID: taskID, Mode: domain.ApprovalModePreflight,
		ScopeDigest: "scope-" + id, State: domain.ApprovalRequestPending,
		ExpiresAt: time.Date(2026, 9, 19, 1, 0, 0, 0, time.UTC), CreatedAt: time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC)}
}

func assertSSEStopsBeforeEvent(t *testing.T, panel authenticatedPanel, after string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal&agent_id=quote&after_sequence="+after, nil)
	request.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, request)
	if body := response.Body.String(); body != "" {
		t.Fatalf("failed event or a later event crossed the cursor: %q", body)
	}
}

func assertSSERecoversEvents(t *testing.T, panel authenticatedPanel, after string, sequences ...int64) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal&agent_id=quote&after_sequence="+after, nil).WithContext(ctx)
	request.AddCookie(panel.cookie)
	response := &cancelingRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	panel.handler.ServeHTTP(response, request)
	for _, sequence := range sequences {
		if !strings.Contains(response.Body.String(), fmt.Sprintf("id: %d\n", sequence)) {
			t.Fatalf("retry did not recover sequence %d: %q", sequence, response.Body.String())
		}
	}
}

func TestSSEIncludesSafeRunProjectionForReducer(t *testing.T) {
	now := time.Now().UTC()
	state := &testPanelState{
		workers: []domain.WorkerInstance{{ID: "worker-quote", AgentID: "quote", Generation: 9, Status: domain.WorkerStatusOnline}},
		runs: []domain.RunAttempt{{ID: "run-quote", TaskID: "task-quote", AgentID: "quote",
			Status: domain.RunAttemptRunning, WorkerInstanceID: "worker-quote", FencingToken: 998877,
			RequestedExecutionJSON: `{"secret":"must-not-appear"}`, ResolvedExecutionJSON: `{}`,
			StartedAt: now, CreatedAt: now, UpdatedAt: now}},
		journal: []domain.JournalEvent{{Sequence: 1, ID: "event-run-quote", AggregateType: "run_attempt",
			AggregateID: "run-quote", EventType: "run_attempt.started"}},
	}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal&agent_id=quote", nil).WithContext(ctx)
	request.AddCookie(panel.cookie)
	response := &cancelingRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	panel.handler.ServeHTTP(response, request)
	body := response.Body.String()
	if !strings.Contains(body, `"run":{"run_id":"run-quote","task_id":"task-quote","agent_id":"quote"`) ||
		!strings.Contains(body, `"worker_generation":9`) {
		t.Fatalf("safe Run projection missing: %s", body)
	}
	for _, forbidden := range []string{"998877", "must-not-appear", "requested_execution_json", "resolved_execution_json"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("Run projection leaked %q: %s", forbidden, body)
		}
	}
}

func TestSSEModeAuthorizationAndValidation(t *testing.T) {
	for _, mode := range []string{"", "raw", "DIAGNOSTIC", "normal&mode=diagnostic"} {
		handler, _ := newCLIAuthenticatedPanel(t, domain.WebRoleOwner)
		request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode="+mode, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid mode %q status=%d body=%s", mode, response.Code, response.Body.String())
		}
	}

	for _, role := range []domain.WebRole{domain.WebRoleViewer, domain.WebRoleOperator} {
		handler, token := newCLIAuthenticatedPanel(t, role)
		request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=diagnostic", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("diagnostic role %s status=%d body=%s", role, response.Code, response.Body.String())
		}
		var failure openapi.ErrorResponse
		if json.Unmarshal(response.Body.Bytes(), &failure) != nil || failure.Code != openapi.ErrorCLIForbidden {
			t.Fatalf("diagnostic role %s error=%+v body=%s", role, failure, response.Body.String())
		}
	}
	for _, role := range []web.Role{web.RoleViewer, web.RoleOperator} {
		panel := newAuthenticatedPanel(t, role, &testPanelState{})
		request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=diagnostic", nil)
		request.AddCookie(panel.cookie)
		response := httptest.NewRecorder()
		panel.handler.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("Web diagnostic role %s status=%d body=%s", role, response.Code, response.Body.String())
		}
	}

	for _, testCase := range []struct {
		name string
		role domain.WebRole
		mode string
	}{
		{name: "viewer normal", role: domain.WebRoleViewer, mode: consoleapi.ModeNormal},
		{name: "owner diagnostic", role: domain.WebRoleOwner, mode: consoleapi.ModeDiagnostic},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			handler, token := newCLIAuthenticatedPanel(t, testCase.role)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode="+testCase.mode, nil).WithContext(ctx)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/event-stream" {
				t.Fatalf("allowed stream status=%d content-type=%q body=%s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
		})
	}
}

func TestSSEModeSeparatesNormalAndDiagnosticSafeProjection(t *testing.T) {
	state := &testPanelState{journal: []domain.JournalEvent{{
		Sequence: 1, ID: "event-runtime", AggregateType: "run_attempt", AggregateID: "run-1", EventType: "runtime.turn.output",
		Payload: json.RawMessage(`{"payload":{"text":"safe progress","diagnostic":"stderr token=private-value"}}`),
	}}, runs: []domain.RunAttempt{{ID: "run-1", AgentID: "quote"}}}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	requestBody := func(mode string) string {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?agent_id=quote&mode="+mode, nil).WithContext(ctx)
		request.AddCookie(panel.cookie)
		response := &cancelingRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
		panel.handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("mode %s status=%d body=%s", mode, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	normal := requestBody(consoleapi.ModeNormal)
	if !strings.Contains(normal, `"text":"safe progress"`) || !strings.Contains(normal, `"aggregate_type":"runtime"`) ||
		strings.Contains(normal, `"run":`) || strings.Contains(normal, "diagnostic") ||
		strings.Contains(normal, "private-value") || strings.Contains(normal, "stderr") {
		t.Fatalf("normal stream leaked diagnostic projection: %s", normal)
	}
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?agent_id=quote", nil).WithContext(ctx)
	request.AddCookie(panel.cookie)
	response := &cancelingRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	panel.handler.ServeHTTP(response, request)
	defaultNormal := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(defaultNormal, `"text":"safe progress"`) ||
		strings.Contains(defaultNormal, "diagnostic") || strings.Contains(defaultNormal, "private-value") ||
		strings.Contains(defaultNormal, "stderr") {
		t.Fatalf("default normal stream status=%d leaked diagnostic projection: %s", response.Code, defaultNormal)
	}
	diagnostic := requestBody(consoleapi.ModeDiagnostic)
	if !strings.Contains(diagnostic, `"diagnostic":"stderr token=[REDACTED]"`) || strings.Contains(diagnostic, "private-value") {
		t.Fatalf("diagnostic stream projection is missing or unsafe: %s", diagnostic)
	}
}

func TestNormalProjectionClearsDiagnosticTruncationMetadata(t *testing.T) {
	event := openapi.JournalEventReadModel{Output: &openapi.SafeOutputReadModel{
		Text: "safe", HasOutput: true, Diagnostic: "redacted detail", DiagnosticTruncated: true, HasError: true,
	}}
	stripDiagnostic(&event)
	if event.Output == nil || event.Output.Diagnostic != "" || event.Output.DiagnosticTruncated {
		t.Fatalf("Normal projection retained Diagnostic metadata: %+v", event.Output)
	}
}

func TestSSEClosesAtInjectedCLIAbsoluteExpiry(t *testing.T) {
	handler, token := newCLIAuthenticatedPanel(t, domain.WebRoleOwner)
	expired := make(chan time.Time, 1)
	expired <- handler.now()
	var requestedDelay time.Duration
	stopped := false
	handler.expiryTimer = func(delay time.Duration) (<-chan time.Time, func()) {
		requestedDelay = delay
		return expired, func() { stopped = true }
	}
	request := httptest.NewRequest(http.MethodGet, openapi.ObserveEventsStreamPath+"?mode=normal", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || requestedDelay <= 0 || !stopped || response.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("expiry stream status=%d delay=%s stopped=%v content-type=%q body=%s", response.Code, requestedDelay, stopped,
			response.Header().Get("Content-Type"), response.Body.String())
	}
}

func TestCLIRouteScopeRequirementsFailClosed(t *testing.T) {
	for name, testCase := range map[string]struct {
		method string
		path   string
		write  bool
		role   domain.WebRole
		scope  domain.CLIScope
	}{
		"agent list":               {method: http.MethodGet, path: "/api/observe/v1/agents", role: domain.WebRoleViewer, scope: domain.CLIScopeConsoleRead},
		"normal event stream":      {method: http.MethodGet, path: "/api/observe/v1/events/stream?mode=normal", role: domain.WebRoleViewer, scope: domain.CLIScopeConsoleRead},
		"diagnostic event stream":  {method: http.MethodGet, path: "/api/observe/v1/events/stream?mode=diagnostic", role: domain.WebRoleOwner, scope: domain.CLIScopeConsoleDiagnostic},
		"overview":                 {method: http.MethodGet, path: "/api/observe/v1/overview", role: domain.WebRoleViewer, scope: domain.CLIScopeConsoleRead},
		"tasks":                    {method: http.MethodGet, path: "/api/observe/v1/tasks", role: domain.WebRoleViewer, scope: ""},
		"task":                     {method: http.MethodGet, path: "/api/observe/v1/tasks/task-1", role: domain.WebRoleViewer, scope: ""},
		"mailboxes":                {method: http.MethodGet, path: "/api/observe/v1/mailboxes", role: domain.WebRoleViewer, scope: ""},
		"run":                      {method: http.MethodGet, path: "/api/observe/v1/run-attempts/run-1", role: domain.WebRoleViewer, scope: ""},
		"execution options":        {method: http.MethodGet, path: openapi.ObserveExecutionOptionsPath, role: domain.WebRoleViewer, scope: ""},
		"network profiles":         {method: http.MethodGet, path: openapi.ObserveNetworkProfilesPath, role: domain.WebRoleViewer, scope: domain.CLIScopeConsoleRead},
		"dispatch":                 {method: http.MethodPost, path: "/api/control/v1/tasks", write: true, role: domain.WebRoleCaller, scope: domain.CLIScopeConsoleControl},
		"steer":                    {method: http.MethodPost, path: "/api/control/v1/tasks/task-1/messages", write: true, role: domain.WebRoleCaller, scope: domain.CLIScopeConsoleControl},
		"cancel":                   {method: http.MethodPost, path: "/api/control/v1/tasks/task-1/cancel", write: true, role: domain.WebRoleOperator, scope: domain.CLIScopeConsoleControl},
		"approval":                 {method: http.MethodPost, path: "/api/control/v1/approvals/approval-1/decisions", write: true, role: domain.WebRoleOperator, scope: domain.CLIScopeConsoleControl},
		"network mode test":        {method: http.MethodPost, path: openapi.ControlNetworkModeTestPath, write: true, role: domain.WebRoleOwner, scope: domain.CLIScopeFleetLifecycle},
		"network mode publish":     {method: http.MethodPost, path: openapi.ControlNetworkModePublishPath, write: true, role: domain.WebRoleOwner, scope: domain.CLIScopeFleetLifecycle},
		"unfrozen network control": {method: http.MethodPost, path: "/api/control/v1/network/profiles", write: true, role: domain.WebRoleOwner, scope: ""},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(testCase.method, testCase.path, nil)
			if name == "steer" {
				request.SetPathValue("taskID", "task-1")
			}
			requirement := panelRequirement(request, testCase.write)
			if requirement.Role != testCase.role || requirement.Scope != testCase.scope || requirement.Write != testCase.write {
				t.Fatalf("requirement=%+v", requirement)
			}
		})
	}
}

func TestCLIBearerCannotReadUnfrozenObserveOrNetworkRoutes(t *testing.T) {
	viewerHandler, viewerToken := newCLIAuthenticatedPanel(t, domain.WebRoleViewer)
	ownerHandler, ownerToken := newCLIAuthenticatedPanel(t, domain.WebRoleOwner)
	tests := map[string]struct {
		handler *Handler
		token   string
		method  string
		path    string
	}{
		"tasks":             {viewerHandler, viewerToken, http.MethodGet, "/api/observe/v1/tasks"},
		"task":              {viewerHandler, viewerToken, http.MethodGet, "/api/observe/v1/tasks/task-1"},
		"mailboxes":         {viewerHandler, viewerToken, http.MethodGet, "/api/observe/v1/mailboxes"},
		"run":               {viewerHandler, viewerToken, http.MethodGet, "/api/observe/v1/run-attempts/run-1"},
		"execution options": {viewerHandler, viewerToken, http.MethodGet, openapi.ObserveExecutionOptionsPath},
		"network create":    {ownerHandler, ownerToken, http.MethodPost, openapi.ControlNetworkProfilePath},
		"network edit":      {ownerHandler, ownerToken, http.MethodPost, openapi.ControlNetworkProfileDraftPath},
		"network secret":    {ownerHandler, ownerToken, http.MethodPost, openapi.ControlNetworkProfileSecretPath},
		"network test":      {ownerHandler, ownerToken, http.MethodPost, openapi.ControlNetworkProfileTestPath},
		"network publish":   {ownerHandler, ownerToken, http.MethodPost, openapi.ControlNetworkProfilePublishPath},
		"network bind":      {ownerHandler, ownerToken, http.MethodPost, openapi.ControlNetworkBindingPath},
		"network rollback":  {ownerHandler, ownerToken, http.MethodPost, openapi.ControlNetworkRollbackPath},
		"network import":    {ownerHandler, ownerToken, http.MethodPost, openapi.ControlNetworkImportPath},
	}
	for name, testCase := range tests {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(testCase.method, testCase.path, nil)
			request.Header.Set("Authorization", "Bearer "+testCase.token)
			response := httptest.NewRecorder()
			testCase.handler.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden {
				t.Fatalf("route status=%d body=%s", response.Code, response.Body.String())
			}
			var failure openapi.ErrorResponse
			if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil || failure.Code != openapi.ErrorCLIForbidden {
				t.Fatalf("route error=%+v decode=%v body=%s", failure, err, response.Body.String())
			}
		})
	}

	agentRequest := httptest.NewRequest(http.MethodGet, "/api/observe/v1/agents", nil)
	agentRequest.Header.Set("Authorization", "Bearer "+viewerToken)
	agentResponse := httptest.NewRecorder()
	viewerHandler.ServeHTTP(agentResponse, agentRequest)
	if agentResponse.Code != http.StatusOK {
		t.Fatalf("frozen Agent list status=%d body=%s", agentResponse.Code, agentResponse.Body.String())
	}
	healthResponse := httptest.NewRecorder()
	viewerHandler.ServeHTTP(healthResponse, httptest.NewRequest(http.MethodGet, openapi.ObserveHealthPath, nil))
	if healthResponse.Code != http.StatusOK {
		t.Fatalf("health unexpectedly required CLI auth: %d", healthResponse.Code)
	}
}

func (s *testPanelState) ListLatestWorkers(context.Context, int) ([]domain.WorkerInstance, error) {
	latest := map[string]domain.WorkerInstance{}
	for _, w := range s.workers {
		if old, ok := latest[w.AgentID]; !ok || w.Generation > old.Generation {
			latest[w.AgentID] = w
		}
	}
	result := make([]domain.WorkerInstance, 0, len(latest))
	for _, w := range latest {
		result = append(result, w)
	}
	return result, nil
}

func (s *testPanelState) HasTaskJournalThrough(_ context.Context, taskID string, through int64) (bool, error) {
	for _, event := range s.journal {
		if event.Sequence <= through && event.AggregateType == "task" && event.AggregateID == taskID {
			return true, nil
		}
	}
	return false, nil
}
