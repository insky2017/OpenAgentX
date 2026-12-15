package sqlite

import (
	"context"
	"fmt"
	"strings"
	"time"

	"openagentx/internal/domain"
)

const taskUpdatedTimeValue = sqliteTimeKeyFunction + "(updated_at)"

// QueryTasks provides the stable keyset order used by the command center.
// The task ID tie-breaker keeps pagination deterministic when timestamps match.
func (r *Repository) QueryTasks(
	ctx context.Context,
	targetAgentID, delegatedFrom string,
	status domain.TaskStatus,
	updatedAfter, updatedBefore time.Time,
	text, cursorUpdatedAt, cursorTaskID string,
	limit int,
) ([]domain.Task, error) {
	if limit <= 0 || limit > 101 {
		return nil, domain.ErrInvalidInput("task query limit must be between 1 and 101")
	}
	if status != "" && !status.Valid() {
		return nil, domain.ErrInvalidInput("invalid task status")
	}
	if (cursorUpdatedAt == "") != (cursorTaskID == "") {
		return nil, domain.ErrInvalidInput("task cursor timestamp and id are both required")
	}
	where := make([]string, 0, 6)
	args := make([]any, 0, 8)
	if targetAgentID != "" {
		where = append(where, "target_agent_id = ?")
		args = append(args, targetAgentID)
	}
	if delegatedFrom != "" {
		where = append(where, "target_agent_id <> ? AND parent_task_id IN (SELECT task_id FROM tasks WHERE target_agent_id = ?)")
		args = append(args, delegatedFrom, delegatedFrom)
	}
	if status != "" {
		where = append(where, "status = ?")
		args = append(args, status)
	}
	if !updatedAfter.IsZero() {
		where = append(where, taskUpdatedTimeValue+" >= "+sqliteTimeKeyFunction+"(?)")
		args = append(args, formatTime(updatedAfter.UTC()))
	}
	if !updatedBefore.IsZero() {
		where = append(where, taskUpdatedTimeValue+" < "+sqliteTimeKeyFunction+"(?)")
		args = append(args, formatTime(updatedBefore.UTC()))
	}
	if text = strings.TrimSpace(text); text != "" {
		where = append(where, "instr(lower(task_id || ' ' || target_agent_id || ' ' || content), lower(?)) > 0")
		args = append(args, text)
	}
	if cursorUpdatedAt != "" {
		where = append(where, "("+taskUpdatedTimeValue+" < "+sqliteTimeKeyFunction+"(?) OR ("+taskUpdatedTimeValue+" = "+sqliteTimeKeyFunction+"(?) AND task_id < ?))")
		args = append(args, cursorUpdatedAt, cursorUpdatedAt, cursorTaskID)
	}
	query := `SELECT ` + taskColumns + ` FROM tasks`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY ` + taskUpdatedTimeValue + ` DESC, task_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := r.readDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query tasks: %w", err)
	}
	defer rows.Close()
	tasks := make([]domain.Task, 0, limit)
	for rows.Next() {
		task, scanErr := scanTask(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan task query: %w", scanErr)
		}
		tasks = append(tasks, *task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate task query: %w", err)
	}
	return tasks, nil
}

// Both branches seek a single aggregate using existing schema-v7 indexes. The
// CROSS JOIN fixes the run branch's loop order: enumerate this task's runs,
// then seek their events, never scan all runtime/run_attempt events.
const taskJournalColumns = `e.sequence, e.event_id, e.organization_id,
 e.aggregate_type, e.aggregate_id, e.event_type, e.actor_principal_id,
 e.payload_json, e.created_at`

func taskJournalPageSQL(bound, order string) string {
	return `SELECT ` + taskJournalColumns + ` FROM event_journal e INDEXED BY idx_event_journal_aggregate
 WHERE e.aggregate_type='task' AND e.aggregate_id=? AND ` + bound + `
 UNION ALL
 SELECT ` + taskJournalColumns + ` FROM run_attempts r INDEXED BY idx_run_attempts_task
 CROSS JOIN event_journal e INDEXED BY idx_event_journal_aggregate
 WHERE r.task_id=? AND e.aggregate_type IN ('run_attempt','runtime') AND e.aggregate_id=r.run_id AND ` + bound + `
 ORDER BY sequence ` + order + ` LIMIT ?`
}

var taskJournalBeforeSQL = taskJournalPageSQL("e.sequence < ?", "DESC")
var taskJournalRangeSQL = taskJournalPageSQL("e.sequence > ? AND e.sequence <= ?", "ASC")

const taskJournalExistsSQL = `SELECT EXISTS (
 SELECT 1 FROM event_journal e INDEXED BY idx_event_journal_aggregate
 WHERE e.aggregate_type='task' AND e.aggregate_id=? AND e.sequence<=?
 UNION ALL
 SELECT 1 FROM run_attempts r INDEXED BY idx_run_attempts_task
 CROSS JOIN event_journal e INDEXED BY idx_event_journal_aggregate
 WHERE r.task_id=? AND e.aggregate_type IN ('run_attempt','runtime') AND e.aggregate_id=r.run_id AND e.sequence<=?
)`

// HasTaskJournalThrough checks history without loading or decoding event bodies.
func (r *Repository) HasTaskJournalThrough(ctx context.Context, taskID string, throughSequence int64) (bool, error) {
	if taskID == "" || throughSequence < 0 {
		return false, domain.ErrInvalidInput("invalid task journal snapshot")
	}
	var exists bool
	if err := r.readDB().QueryRowContext(ctx, taskJournalExistsSQL, taskID, throughSequence, taskID, throughSequence).Scan(&exists); err != nil {
		return false, fmt.Errorf("check task journal history: %w", err)
	}
	return exists, nil
}

// ListTaskJournalBefore returns the newest events below beforeSequence in
// chronological order. beforeSequence must be positive and is exclusive.
func (r *Repository) ListTaskJournalBefore(ctx context.Context, taskID string, beforeSequence int64, limit int) ([]domain.JournalEvent, error) {
	if taskID == "" {
		return nil, domain.ErrInvalidInput("task id is required")
	}
	if beforeSequence <= 0 {
		return nil, domain.ErrInvalidInput("before_sequence must be positive")
	}
	if limit <= 0 || limit > 501 {
		return nil, domain.ErrInvalidInput("task journal limit must be between 1 and 501")
	}
	rows, err := r.readDB().QueryContext(ctx, taskJournalBeforeSQL, taskID, beforeSequence, taskID, beforeSequence, limit)
	if err != nil {
		return nil, fmt.Errorf("list task journal history: %w", err)
	}
	defer rows.Close()
	events, err := scanJournalRows(rows)
	if err != nil {
		return nil, err
	}
	for left, right := 0, len(events)-1; left < right; left, right = left+1, right-1 {
		events[left], events[right] = events[right], events[left]
	}
	return events, nil
}

// ListTaskJournalRange returns a forward page bounded by an already observed
// Journal watermark. This prevents a concurrent event from being returned
// beyond the cursor the response claims to have covered.
func (r *Repository) ListTaskJournalRange(ctx context.Context, taskID string, afterSequence, throughSequence int64, limit int) ([]domain.JournalEvent, error) {
	if taskID == "" {
		return nil, domain.ErrInvalidInput("task id is required")
	}
	if afterSequence < 0 || throughSequence < afterSequence {
		return nil, domain.ErrInvalidInput("invalid task journal range")
	}
	if limit <= 0 || limit > 500 {
		return nil, domain.ErrInvalidInput("task journal range limit must be between 1 and 500")
	}
	rows, err := r.readDB().QueryContext(ctx, taskJournalRangeSQL, taskID, afterSequence, throughSequence, taskID, afterSequence, throughSequence, limit)
	if err != nil {
		return nil, fmt.Errorf("list task journal range: %w", err)
	}
	defer rows.Close()
	return scanJournalRows(rows)
}
