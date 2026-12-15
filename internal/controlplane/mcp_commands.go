package controlplane

import (
	"context"
	"strings"
	"unicode/utf8"

	"openagentx/internal/api"
	"openagentx/internal/controlplane/commandtx"
	"openagentx/internal/domain"
)

// AgentProgressTopic carries no data. Consumers must reread durable state and
// revalidate authorization even after a wakeup.
func AgentProgressTopic(agentID string) string { return "agent-progress:" + agentID }

func (s *CommandService) SubscribeAgentProgress(agentID string) (<-chan struct{}, func()) {
	return s.broker.Subscribe(AgentProgressTopic(agentID))
}

type mcpCommandStore interface {
	ExecuteMCPCommand(context.Context, domain.MCPGrant, domain.MCPWrite, func(commandtx.MCPState) (*commandtx.Receipt, error)) (*commandtx.Receipt, bool, error)
}

// MCPWrite submits one authorized command. The callback runs only for a new
// key, inside the transaction that also validates the grant and saves the
// receipt. Keep wakeups private until all parts of the write are durable.
func (s *CommandService) MCPWrite(ctx context.Context, g domain.MCPGrant, w domain.MCPWrite) (map[string]any, error) {
	store, ok := s.state.(mcpCommandStore)
	if !ok {
		return nil, domain.ErrUnsupportedCapability
	}
	if err := validateMCPWrite(w); err != nil {
		return nil, err
	}
	receipt, replay, err := store.ExecuteMCPCommand(ctx, g, w, func(state commandtx.MCPState) (*commandtx.Receipt, error) {
		cmd := CommandService{state: state, broker: NewMemoryWakeupBroker(), now: s.now}
		return cmd.applyMCPWrite(ctx, state, g, w)
	})
	if err != nil {
		return nil, err
	}
	if !replay && w.Operation != "oax_review_task" {
		s.broker.Publish(AgentMailboxTopic(receipt.Target))
		s.broker.Publish(AgentProgressTopic(receipt.Target))
	}
	out := map[string]any{"task_id": receipt.TaskID, "target": receipt.Target, "version": receipt.Version, "status": string(receipt.Status)}
	switch w.Operation {
	case "oax_reply":
		out["new_task"] = receipt.ParentTaskID != ""
		if receipt.ParentTaskID != "" {
			out["parent_task_id"] = receipt.ParentTaskID
			out["continue_context"] = true
		} else {
			out["message_id"] = receipt.MessageID
		}
	case "oax_cancel_task":
		out["canceled"] = receipt.Status == domain.TaskStatusCanceled
	case "oax_review_task":
		out["decision"] = receipt.Decision
		out["run_id"] = receipt.RunID
		out["run_version"] = receipt.RunVersion
	}
	return out, nil
}

func validateMCPWrite(w domain.MCPWrite) error {
	meta := api.CommandMeta{IdempotencyKey: w.IdempotencyKey, ExpectedVersion: w.ExpectedVersion}
	key := w.IdempotencyKey
	if err := meta.Validate(w.Operation != "oax_dispatch"); err != nil || strings.TrimSpace(key) != key || strings.ContainsRune(key, '\x00') || !utf8.ValidString(key) {
		return domain.ErrInvalidInput("invalid idempotency_key or expected_version")
	}
	if !utf8.ValidString(w.Content) || strings.ContainsRune(w.Content, '\x00') || !utf8.ValidString(w.Comment) {
		return domain.ErrInvalidInput("invalid command text")
	}
	if w.Operation != "oax_dispatch" {
		if err := domain.ValidateOpaqueID("task_id", w.TaskID); err != nil {
			return err
		}
		if w.RouteID != "" || w.Intent != "" || w.Target != "" {
			return domain.ErrInvalidInput("task target and intent are immutable")
		}
	}
	if w.Operation != "oax_review_task" && (w.RunID != "" || w.RunVersion != 0 || w.Decision != "" || w.Comment != "") {
		return domain.ErrInvalidInput("unexpected review fields")
	}
	switch w.Operation {
	case "oax_dispatch":
		if w.TaskID != "" || w.ExpectedVersion != 0 || !domain.TaskIntent(w.Intent).Valid() || w.Target == "auto" || strings.TrimSpace(w.Target) != w.Target {
			return domain.ErrInvalidInput("direct dispatch requires a target and explicit query or mutation intent")
		}
		if err := domain.ValidateIdentifier("target", w.Target); err != nil {
			return domain.ErrInvalidInput("invalid target")
		}
	case "oax_reply":
	case "oax_cancel_task", "oax_review_task":
		if w.Content != "" {
			return domain.ErrInvalidInput("unexpected content")
		}
	default:
		return domain.ErrUnsupportedCapability
	}
	return nil
}

func (s *CommandService) applyMCPWrite(ctx context.Context, state commandtx.MCPState, g domain.MCPGrant, w domain.MCPWrite) (*commandtx.Receipt, error) {
	// The durable MCP key is scoped to a grant, operation and optional route.
	// Never reuse caller input in the legacy Web/CLI principal-wide namespace.
	meta := api.CommandMeta{IdempotencyKey: commandID("mcp"), ExpectedVersion: w.ExpectedVersion}
	target, intent := w.Target, domain.TaskIntent(w.Intent)
	var task *domain.Task
	if w.Operation != "oax_dispatch" {
		var err error
		task, err = state.GetTask(ctx, w.TaskID)
		if err != nil {
			return nil, err
		}
		if task.OrganizationID != g.OrganizationID {
			return nil, domain.ErrTaskNotFound
		}
		if task.Version != w.ExpectedVersion {
			return nil, domain.ErrStaleVersion
		}
		target, intent = task.TargetAgentID, task.Intent
	}
	if target == "router" || target == "oaxops" {
		return nil, domain.ErrForbidden("not a business target")
	}
	if w.Operation == "oax_dispatch" || w.Operation == "oax_reply" {
		if err := state.CheckTarget(ctx, g.OrganizationID, target); err != nil {
			return nil, err
		}
	}
	result := &commandtx.Receipt{Target: target, TaskID: w.TaskID}
	switch {
	case w.Operation == "oax_dispatch" || w.Operation == "oax_reply" && task.IsTerminal():
		meta.ExpectedVersion = 0
		created, err := s.CreateTask(ctx, g.PrincipalID, api.CreateTaskRequest{
			Meta: meta, SenderPrincipalID: g.PrincipalID, OrganizationID: g.OrganizationID,
			TargetAgentID: target, DispatchMode: domain.DispatchModeDirect, Intent: intent,
			ParentTaskID: w.TaskID, ContinueContext: w.TaskID != "", Content: w.Content,
		})
		if err != nil {
			return nil, err
		}
		result.TaskID, result.Version, result.Status = created.TaskID, created.TaskVersion, created.TaskStatus
		result.ParentTaskID = w.TaskID
	case w.Operation == "oax_reply":
		if task.Status == domain.TaskStatusCancelRequested {
			return nil, domain.ErrTaskCancelRequested
		}
		msg, err := s.CreateMessage(ctx, g.PrincipalID, task.ID, api.CreateMessageRequest{Meta: meta, SenderPrincipalID: g.PrincipalID, Content: w.Content})
		if err != nil {
			return nil, err
		}
		result.MessageID, result.Version, result.Status = msg.MessageID, msg.TaskVersion, msg.TaskStatus
	case w.Operation == "oax_cancel_task":
		canceled, err := s.CancelTask(ctx, g.PrincipalID, task.ID, api.CancelTaskRequest{Meta: meta, RequestedBy: g.PrincipalID})
		if err != nil {
			return nil, err
		}
		result.Version, result.Status = canceled.Task.Version, canceled.Task.Status
	case w.Operation == "oax_review_task":
		review, err := s.ReviewTaskResult(ctx, g.PrincipalID, task.ID, api.ReviewTaskRequest{Meta: meta, RunID: w.RunID, RunVersion: w.RunVersion, Decision: w.Decision, Note: w.Comment})
		if err != nil {
			return nil, err
		}
		result.Version, result.Status = review.TaskVersion, task.Status
		result.Decision, result.RunID, result.RunVersion = review.Decision, review.RunID, review.RunVersion
	default:
		return nil, domain.ErrUnsupportedCapability
	}
	return result, nil
}
