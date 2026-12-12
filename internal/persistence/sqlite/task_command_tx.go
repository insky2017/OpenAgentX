package sqlite

import (
	"context"
	"database/sql"

	"openagentx/internal/domain"
)

// taskCommandTx shares the ordinary task mutation paths with composite writes.
// Only the caller that opened the transaction may commit it. A replay without a
// write keeps the legacy read-only rollback path, including fault injection.
type taskCommandTx struct {
	repo    *Repository
	tx      *sql.Tx
	changed bool
}

func (r *Repository) beginTaskCommand(ctx context.Context) (*taskCommandTx, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, err
	}
	return &taskCommandTx{repo: r, tx: tx}, nil
}

func (c *taskCommandTx) commit() error {
	if !c.changed {
		return nil
	}
	if err := c.repo.inject(FaultBeforeCommit); err != nil {
		return err
	}
	return commit(c.tx)
}

func (c *taskCommandTx) GetTask(ctx context.Context, taskID string) (*domain.Task, error) {
	return getTask(ctx, c.tx, taskID)
}

func (c *taskCommandTx) CreateTask(ctx context.Context, task *domain.Task, initialMessage *domain.Message, mailboxItem *domain.MailboxItem, event *domain.JournalEvent) (*CreateTaskResult, error) {
	return c.createTask(ctx, task, initialMessage, mailboxItem, event, nil, nil, nil)
}

func (c *taskCommandTx) RequestTaskCancel(ctx context.Context, taskID string, expectedVersion int64, requestedBy string,
	item *domain.MailboxItem, taskEvent, mailboxEvent *domain.JournalEvent) (*domain.Task, *domain.MailboxItem, error) {
	return c.requestTaskCancel(ctx, taskID, expectedVersion, requestedBy, item, taskEvent, mailboxEvent, false)
}
