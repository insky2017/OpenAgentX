package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"openagentx/internal/domain"
)

// MCPTaskSnapshot deliberately excludes execution specs, sessions, leases,
// credentials and the free-form event payloads. ResultJSON is internal only.
type MCPTaskSnapshot struct {
	domain.Task
	Source, RouteID                 string
	ContinueContext                 bool
	ReplyRecovered                  bool
	RunID                           string
	RunVersion                      int64
	RunStatus                       domain.RunAttemptStatus
	ResultJSON                      string `json:"-"`
	LatestSupplement                string
	ActivityCount, ActivitySequence int64
	LastActivityAt                  time.Time
	LastActivityType                string
}

type MCPTaskQuery struct {
	IDs                                      []string
	Target, Source, Status, Before, BeforeID string
	Limit                                    int
}

// Selected tasks, latest attempts, source and evidence share one SQLite
// snapshot. No per-task history queries, even at the maximum page size.
func (r *Repository) MCPTaskPage(ctx context.Context, grant domain.MCPGrant, q MCPTaskQuery) ([]MCPTaskSnapshot, error) {
	if q.Limit < 1 || q.Limit > 101 || len(q.IDs) > q.Limit {
		return nil, domain.ErrInvalidInput("invalid task page")
	}
	tx, err := r.beginRead(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := checkMCPGrant(ctx, tx, grant, true, r.now()); err != nil {
		return nil, err
	}
	org := grant.OrganizationID
	tasks, err := mcpSelectTasks(ctx, tx, org, q)
	if err != nil || len(tasks) == 0 {
		return nil, err
	}
	// Do not return a message committed after the observed Task version.
	if len(q.IDs) == 1 {
		err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT CASE WHEN kind='supplement' THEN content END
 FROM messages WHERE task_id=? AND target_agent_id=? ORDER BY sequence DESC LIMIT 1),'')`,
			tasks[0].ID, tasks[0].TargetAgentID).Scan(&tasks[0].LatestSupplement)
		if err != nil {
			return nil, err
		}
	}
	byTask := make(map[string]*MCPTaskSnapshot, len(tasks))
	args := []any{org}
	for i := range tasks {
		byTask[tasks[i].ID] = &tasks[i]
		args = append(args, tasks[i].ID)
	}
	if err := mcpLatestAttempts(ctx, tx, byTask, args); err != nil {
		return nil, err
	}
	byRun := make(map[string]*MCPTaskSnapshot, len(tasks))
	args = []any{org}
	for i := range tasks {
		if tasks[i].RunID != "" {
			byRun[tasks[i].RunID] = &tasks[i]
			args = append(args, tasks[i].RunID)
		}
	}
	if len(byRun) > 0 {
		if err := mcpRunActivity(ctx, tx, byRun, args); err != nil {
			return nil, err
		}
	}
	return tasks, tx.Commit()
}

func mcpPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// A terminal MCP reply already had an immutable creation receipt before
// task.created recorded continue_context. No text or thread heuristics.
const mcpContinuation = `p.task_id IS NOT NULL AND p.target_agent_id=t.target_agent_id
 AND p.status IN ('succeeded','failed','canceled','uncertain') AND (
  (m.operation='oax_reply' AND m.parent_task_id=p.task_id) OR EXISTS (
    SELECT 1 FROM event_journal e INDEXED BY idx_event_journal_aggregate
    WHERE e.aggregate_type='task' AND e.aggregate_id=t.task_id AND e.event_type='task.created'
    AND e.organization_id=t.organization_id
    AND CASE WHEN json_valid(e.payload_json) THEN
       json_type(e.payload_json,'$.continue_context')='true'
       AND json_extract(e.payload_json,'$.parent_task_id')=p.task_id END
  ))`

const mcpOriginJoins = `
 LEFT JOIN mcp_commands m ON m.task_id=t.task_id AND m.organization_id=t.organization_id AND m.is_creation=1
 LEFT JOIN tasks p ON p.task_id=t.parent_task_id AND p.organization_id=t.organization_id`

func mcpLatestAttempts(ctx context.Context, tx *sql.Tx, byTask map[string]*MCPTaskSnapshot, args []any) error {
	rows, err := tx.QueryContext(ctx, `SELECT t.task_id,COALESCE(m.client_id,'local'),COALESCE(m.route_id,''),
 p.task_id,COALESCE((`+mcpContinuation+`),0),
 COALESCE(r.run_id,''),COALESCE(r.version,0),COALESCE(r.status,''),COALESCE(r.result_json,''),
 CASE WHEN t.status='uncertain' AND t.result IS NOT NULL AND r.status='uncertain' THEN
 (SELECT payload_json FROM event_journal e INDEXED BY idx_event_journal_aggregate
   WHERE e.aggregate_type='task' AND e.aggregate_id=t.task_id AND e.organization_id=t.organization_id
   AND e.event_type='task.reply_recovered' LIMIT 1) END
 FROM tasks t`+mcpOriginJoins+`
 LEFT JOIN run_attempts r ON r.run_id=(
   SELECT a.run_id FROM run_attempts a INDEXED BY idx_run_attempts_task
   WHERE a.task_id=t.task_id AND a.agent_id=t.target_agent_id
   ORDER BY `+sqliteTimeKeyFunction+`(a.started_at) DESC,a.run_id DESC LIMIT 1)
 WHERE t.organization_id=? AND t.task_id IN (`+mcpPlaceholders(len(byTask))+`)`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var seen int
	for rows.Next() {
		var t MCPTaskSnapshot
		var receipt sql.NullString
		if err := rows.Scan(&t.ID, &t.Source, &t.RouteID, &t.ParentTaskID, &t.ContinueContext, &t.RunID, &t.RunVersion, &t.RunStatus, &t.ResultJSON, &receipt); err != nil {
			return err
		}
		s := byTask[t.ID]
		if s == nil || t.RunID != "" && (!t.RunStatus.Valid() || t.RunVersion < 1) {
			return domain.ErrInvalidState
		}
		// Suppress even a malformed cross-organization parent reference.
		s.ParentTaskID = t.ParentTaskID
		s.Source, s.RouteID, s.ContinueContext = t.Source, t.RouteID, t.ContinueContext
		s.RunID, s.RunVersion, s.RunStatus, s.ResultJSON = t.RunID, t.RunVersion, t.RunStatus, t.ResultJSON
		s.ReplyRecovered = receipt.Valid && matchReplyAudit(receipt.String, t.RunID, s.Result)
		seen++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if seen != len(byTask) {
		return domain.ErrInvalidState
	}
	return nil
}

// A running marker is the first confirmed activity. A readiness probe,
// heartbeat, empty output, input message or lease renewal never advances it.
// A verified AGY step may have no public text. Legacy Worker events have
// no organization, so rely on the already scoped
// task -> run join and reject any conflicting explicit organization.
func mcpRunActivity(ctx context.Context, tx *sql.Tx, byRun map[string]*MCPTaskSnapshot, args []any) error {
	rows, err := tx.QueryContext(ctx, `WITH started AS (
 SELECT aggregate_id,MIN(sequence) AS first_seq
 FROM event_journal INDEXED BY idx_event_journal_aggregate
 WHERE (organization_id IS NULL OR organization_id=?1)
 AND aggregate_type='run_attempt' AND aggregate_id IN (`+mcpPlaceholders(len(byRun))+`)
 AND event_type='run_attempt.running' GROUP BY aggregate_id
), activity AS (
 SELECT s.aggregate_id,COUNT(*) AS total,MAX(e.sequence) AS last_seq
 FROM started s CROSS JOIN event_journal e INDEXED BY idx_event_journal_aggregate
 WHERE e.aggregate_type='run_attempt' AND e.aggregate_id=s.aggregate_id AND e.sequence>=s.first_seq
 AND (e.organization_id IS NULL OR e.organization_id=?1)
 AND (e.sequence=s.first_seq OR (
   e.event_type IN ('runtime.turn.output','runtime.agy.step_update')
   AND CASE WHEN json_valid(e.payload_json) THEN
       'runtime.'||json_extract(e.payload_json,'$.runtime_event_type')=e.event_type
       AND CASE
           WHEN e.event_type='runtime.agy.step_update'
           THEN json_extract(e.payload_json,'$.payload.stage')='step_update'
             AND json_extract(e.payload_json,'$.payload.status')='running'
           WHEN json_type(e.payload_json,'$.payload.text') IS NULL
           THEN json_type(e.payload_json,'$.payload.has_output')='true'
           ELSE json_type(e.payload_json,'$.payload.text')='text' AND
             length(trim(json_extract(e.payload_json,'$.payload.text'),char(9,10,13,32)))>0 END
   END))
 GROUP BY s.aggregate_id
)
 SELECT a.aggregate_id,a.total,a.last_seq,e.created_at,e.event_type
 FROM activity a JOIN event_journal e ON e.sequence=a.last_seq`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, at, typ string
		var count, sequence int64
		if err := rows.Scan(&id, &count, &sequence, &at, &typ); err != nil {
			return err
		}
		s := byRun[id]
		if s == nil {
			return domain.ErrInvalidState
		}
		s.ActivityCount, s.ActivitySequence, s.LastActivityType = count, sequence, typ
		if s.LastActivityAt, err = parseTime(at); err != nil {
			return err
		}
	}
	return rows.Err()
}
