// Package commandtx defines the task operations available inside one write
// transaction. Session selection and approval decisions are intentionally absent.
package commandtx

import (
	"context"

	"openagentx/internal/domain"
)

type Tasks interface {
	CreateTask(context.Context, *domain.Task, *domain.Message, *domain.MailboxItem, *domain.JournalEvent) (*domain.CreateTaskResult, error)
	GetTask(context.Context, string) (*domain.Task, error)
	CreateMessage(context.Context, int64, *domain.Message, *domain.MailboxItem, *domain.JournalEvent) (*domain.CreateMessageResult, error)
	RequestTaskCancel(context.Context, string, int64, string, *domain.MailboxItem, *domain.JournalEvent, *domain.JournalEvent) (*domain.Task, *domain.MailboxItem, error)
}

type MCPState interface {
	Tasks
	ReviewTaskResult(context.Context, int64, domain.TaskReview) (*domain.TaskReview, error)
	CheckTarget(context.Context, string, string) error
}

// Receipt is the entire persisted response. Replays do not read the current
// task, its result or runtime state to reconstruct a previous acknowledgement.
type Receipt struct {
	TaskID       string            `json:"task_id"`
	Target       string            `json:"target"`
	Version      int64             `json:"version"`
	Status       domain.TaskStatus `json:"status"`
	ParentTaskID string            `json:"parent_task_id,omitempty"`
	MessageID    string            `json:"message_id,omitempty"`
	Decision     string            `json:"decision,omitempty"`
	RunID        string            `json:"run_id,omitempty"`
	RunVersion   int64             `json:"run_version,omitempty"`
}
