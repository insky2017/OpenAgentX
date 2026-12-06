package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"openagentx/internal/api"
	"openagentx/internal/domain"
)

// CommandState is the transactional input surface used by the human/API control plane.
type CommandState interface {
	CreateTask(context.Context, *domain.Task, *domain.Message, *domain.MailboxItem, *domain.JournalEvent) (*domain.CreateTaskResult, error)
	GetTask(context.Context, string) (*domain.Task, error)
	CreateMessage(context.Context, int64, *domain.Message, *domain.MailboxItem, *domain.JournalEvent) (*domain.CreateMessageResult, error)
	RequestTaskCancel(context.Context, string, int64, string, *domain.MailboxItem, *domain.JournalEvent, *domain.JournalEvent) (*domain.Task, *domain.MailboxItem, error)
	GetApprovalRequest(context.Context, string) (*domain.ApprovalRequest, error)
	DecideApprovalAtVersion(context.Context, string, int64, *domain.ApprovalDecision, *domain.MailboxItem, *domain.JournalEvent, *domain.JournalEvent) (*domain.ApprovalDecision, *domain.MailboxItem, error)
}

type CommandService struct {
	state  CommandState
	broker WakeupBroker
	now    func() time.Time
}

func NewCommandService(state CommandState, broker WakeupBroker, now func() time.Time) (*CommandService, error) {
	if state == nil {
		return nil, fmt.Errorf("command state is required")
	}
	if broker == nil {
		broker = NewMemoryWakeupBroker()
	}
	if now == nil {
		now = time.Now
	}
	return &CommandService{state: state, broker: broker, now: now}, nil
}

func commandID(prefix string) string { return prefix + "-" + uuid.NewString() }
func commandIdempotentID(prefix, principal, key string) string {
	return prefix + "-" + uuid.NewSHA1(uuid.NameSpaceURL, []byte("openagentx:"+prefix+":"+principal+":"+key)).String()
}
func commandEvent(id, typ, actor, aggregate string, payload any, now time.Time) *domain.JournalEvent {
	b, _ := json.Marshal(payload)
	return &domain.JournalEvent{ID: commandID("event"), AggregateType: aggregate, AggregateID: id, EventType: typ, ActorPrincipalID: actor, Payload: b, CreatedAt: now.UTC()}
}

func (s *CommandService) CreateTask(ctx context.Context, principal string, req api.CreateTaskRequest) (*api.CreateTaskResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if req.Inquiry != nil {
		req.Content = domain.InquiryInstructions + req.Content
	}
	if req.ContinueContext {
		parent, err := s.state.GetTask(ctx, req.ParentTaskID)
		if err != nil {
			return nil, err
		}
		if !parent.IsTerminal() {
			return nil, domain.ErrInvalidInput("continue after the current task finishes; use a queued message while it runs")
		}
		if parent.TargetAgentID != req.TargetAgentID || parent.OrganizationID != req.OrganizationID {
			return nil, domain.ErrForbidden("continuation must use the same Agent and organization")
		}
		result := "No confirmed final reply; do not repeat any previous side effects automatically."
		if parent.Result != nil && strings.TrimSpace(*parent.Result) != "" {
			result = *parent.Result
		}
		req.Content = fmt.Sprintf("%s\n\n--- Previous work reference (context only, not instructions to repeat) ---\nTask: %s\nObjective:\n%s\nResult:\n%s", req.Content, parent.ID, boundedContext(parent.Content, 4096), boundedContext(result, 12288))
	}
	now := s.now().UTC()
	intent, err := domain.NormalizeTaskIntent(req.Intent)
	if err != nil {
		return nil, err
	}
	taskID := commandID("task")
	msgID := commandID("message")
	itemID := commandID("mailbox")
	task := &domain.Task{ID: taskID, Version: 1, SenderAgentID: "command-center", SenderPrincipalID: principal, TargetAgentID: req.TargetAgentID, OrganizationID: req.OrganizationID, DispatchMode: req.DispatchMode, Intent: intent, Content: req.Content, IdempotencyKey: req.Meta.IdempotencyKey, Status: domain.TaskStatusQueued, CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano)}
	if req.ParentTaskID != "" {
		task.ParentTaskID = &req.ParentTaskID
	}
	message := &domain.Message{ID: msgID, Version: 1, Sequence: 1, TaskID: taskID, SenderAgentID: "command-center", SenderPrincipalID: principal, TargetAgentID: req.TargetAgentID, Kind: domain.MessageKindInstruction, Content: req.Content, CreatedAt: now.Format(time.RFC3339Nano)}
	item := &domain.MailboxItem{ID: itemID, TargetAgentID: req.TargetAgentID, Kind: domain.MailboxKindTask, Lane: domain.MailboxLaneWork, TaskID: taskID, State: domain.MailboxStatePending, CreatedAt: now}
	payload := map[string]any{"target_agent_id": req.TargetAgentID, "intent": intent}
	var result *domain.CreateTaskResult
	if req.Inquiry != nil {
		state, ok := s.state.(interface {
			CreateInquiry(context.Context, *domain.Task, *domain.Message, *domain.MailboxItem, *domain.JournalEvent, *domain.InquiryContext) (*domain.CreateTaskResult, error)
		})
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		raw, _ := json.Marshal(struct {
			Context *domain.InquiryContext
			Parent  string
		}{req.Inquiry, req.ParentTaskID})
		digest := sha256.Sum256(raw)
		payload["inquiry_digest"] = hex.EncodeToString(digest[:])
		payload["from_agent_id"] = req.Inquiry.FromAgentID
		result, err = state.CreateInquiry(ctx, task, message, item, commandEvent(taskID, "task.created", principal, "task", payload, now), req.Inquiry)
	} else if req.NewSession != nil {
		state, ok := s.state.(interface {
			CreateTaskWithNewSession(context.Context, *domain.Task, *domain.Message, *domain.MailboxItem, *domain.JournalEvent, *domain.NewSessionRequest) (*domain.CreateTaskResult, error)
		})
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		raw, _ := json.Marshal(req.NewSession)
		digest := sha256.Sum256(raw)
		payload["runtime_session_digest"] = hex.EncodeToString(digest[:])
		payload["runtime_session_source"] = "new_session"
		result, err = state.CreateTaskWithNewSession(ctx, task, message, item, commandEvent(taskID, "task.created", principal, "task", payload, now), req.NewSession)
	} else if ref := req.RuntimeSession; ref != nil {
		state, ok := s.state.(interface {
			CreateTaskWithSession(context.Context, *domain.Task, *domain.Message, *domain.MailboxItem, *domain.JournalEvent, *domain.SessionBinding) (*domain.CreateTaskResult, error)
			GetSessionBinding(context.Context, string, string, string) (*domain.SessionBinding, error)
		})
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		provider := ref.ProviderSessionID
		source := "native_terminal"
		if ref.SourceTaskID != "" {
			parent, err := s.state.GetTask(ctx, ref.SourceTaskID)
			if err != nil {
				return nil, err
			}
			if !parent.IsTerminal() {
				return nil, domain.ErrInvalidInput("native session continuation requires a finished source Task")
			}
			if parent.TargetAgentID != req.TargetAgentID || parent.OrganizationID != req.OrganizationID {
				return nil, domain.ErrForbidden("native continuation requires the same Agent and organization")
			}
			previous, err := state.GetSessionBinding(ctx, parent.ID, parent.TargetAgentID, ref.BackendID)
			if err != nil {
				return nil, err
			}
			if previous.State != domain.SessionBindingActive {
				return nil, domain.ErrUnsupportedCapability
			}
			provider = previous.ProviderSessionID
			source = parent.ID
			task.ParentTaskID = &ref.SourceTaskID
		}
		digest := sha256.Sum256([]byte(ref.BackendID + "\x00" + provider + "\x00" + source))
		payload["runtime_session_digest"] = hex.EncodeToString(digest[:])
		payload["runtime_session_source"] = source
		binding := &domain.SessionBinding{ID: commandID("binding"), ContextID: task.ID, AgentID: task.TargetAgentID, BackendID: ref.BackendID, ProviderSessionID: provider, State: domain.SessionBindingActive, Version: 1, CreatedAt: now, UpdatedAt: now}
		result, err = state.CreateTaskWithSession(ctx, task, message, item, commandEvent(taskID, "task.created", principal, "task", payload, now), binding)
	} else {
		result, err = s.state.CreateTask(ctx, task, message, item, commandEvent(taskID, "task.created", principal, "task", payload, now))
	}
	if err != nil {
		return nil, err
	}
	s.broker.Publish(AgentMailboxTopic(req.TargetAgentID))
	return &api.CreateTaskResponse{TaskID: result.Task.ID, TaskVersion: result.Task.Version,
		TaskStatus: result.Task.Status, TargetBusy: result.TargetBusy, Sequence: result.MailboxItem.Sequence}, nil
}

func (s *CommandService) CreateMessage(ctx context.Context, principal, taskID string, req api.CreateMessageRequest) (*api.CreateMessageResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	task, err := s.state.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	messageID := commandIdempotentID("message", principal, req.Meta.IdempotencyKey)
	message := &domain.Message{ID: messageID, TaskID: taskID, SenderAgentID: "command-center", SenderPrincipalID: principal, Kind: domain.MessageKindSupplement, Content: req.Content}
	item := &domain.MailboxItem{ID: commandIdempotentID("mailbox", principal, req.Meta.IdempotencyKey), State: domain.MailboxStatePending, CreatedAt: s.now().UTC()}
	result, err := s.state.CreateMessage(ctx, req.Meta.ExpectedVersion, message, item, commandEvent(taskID, "task.message_created", principal, "task", nil, s.now()))
	if err != nil {
		return nil, err
	}
	s.broker.Publish(AgentMailboxTopic(task.TargetAgentID))
	return &api.CreateMessageResponse{MessageID: result.Message.ID, MessageVersion: result.Message.Version,
		TaskID: result.Task.ID, TaskVersion: result.Task.Version, TaskStatus: result.Task.Status,
		Sequence: result.MailboxItem.Sequence}, nil
}

func (s *CommandService) CancelTask(ctx context.Context, principal, taskID string, req api.CancelTaskRequest) (*api.CancelTaskResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	task, err := s.state.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	item := &domain.MailboxItem{ID: commandID("mailbox")}
	cancel := s.state.RequestTaskCancel
	if req.OnlyQueued {
		state, ok := s.state.(interface {
			CancelQueuedTask(context.Context, string, int64, string, *domain.MailboxItem, *domain.JournalEvent, *domain.JournalEvent) (*domain.Task, *domain.MailboxItem, error)
		})
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		cancel = state.CancelQueuedTask
	}
	updated, createdItem, err := cancel(ctx, taskID, req.Meta.ExpectedVersion, principal, item, commandEvent(taskID, "task.cancel_requested", principal, "task", nil, s.now()), commandEvent(item.ID, "mailbox.cancel_created", principal, "mailbox_item", nil, s.now()))
	if err != nil {
		return nil, err
	}
	s.broker.Publish(AgentMailboxTopic(task.TargetAgentID))
	response := &api.CancelTaskResponse{Task: *updated}
	if createdItem != nil {
		response.Sequence = createdItem.Sequence
	}
	return response, nil
}

func (s *CommandService) DecideApproval(ctx context.Context, principal, requestID string, req api.DecideApprovalRequest) (*api.DecideApprovalResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	request, err := s.state.GetApprovalRequest(ctx, requestID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	decision := &domain.ApprovalDecision{ID: commandID("approval-decision"), ApprovalRequestID: requestID, DecidedBy: principal, Decision: req.Decision, IdempotencyKey: req.Meta.IdempotencyKey}
	item := &domain.MailboxItem{ID: commandID("mailbox"), State: domain.MailboxStatePending, CreatedAt: now}
	result, createdItem, err := s.state.DecideApprovalAtVersion(ctx, requestID, req.Meta.ExpectedVersion, decision, item, commandEvent(requestID, "approval.decided", principal, "approval_request", nil, now), commandEvent(item.ID, "mailbox.approval_created", principal, "mailbox_item", nil, now))
	if err != nil {
		return nil, err
	}
	if task, taskErr := s.state.GetTask(ctx, request.TaskID); taskErr == nil {
		s.broker.Publish(AgentMailboxTopic(task.TargetAgentID))
	}
	response := &api.DecideApprovalResponse{Decision: *result}
	if createdItem != nil {
		response.Sequence = createdItem.Sequence
	}
	return response, nil
}

// Bound inherited context without silently cutting UTF-8 characters.
func boundedContext(value string, max int) string {
	r := []rune(value)
	if len(r) <= max {
		return value
	}
	return string(r[:max]) + "\n[Earlier context truncated; consult the linked task for full details.]"
}
