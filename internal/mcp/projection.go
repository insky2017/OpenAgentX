package mcp

import (
	"strings"
	"time"

	"openagentx/internal/api/console"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/safeoutput"
)

func taskProjection(t sqlite.MCPTaskSnapshot, detail bool) (object, error) {
	// A Task can span multiple attempts. Task.result may still contain the
	// prior reply while the latest attempt runs, fails or returns no body.
	// Only project delivery evidenced by this attempt.
	task := t.Task
	recovered := false
	turn, state := safeoutput.DecodeTurnResult(t.ResultJSON)
	if t.RunID != "" {
		task.Result = nil
		if t.RunStatus.Active() {
			task.Error = nil
			turn = nil
		}
		if turn != nil {
			// A waiting-input turn completes its RunAttempt successfully.
			matches := domain.RunAttemptStatus(turn.Status) == t.RunStatus ||
				turn.Status == openruntime.TurnResultWaitingInput && t.RunStatus == domain.RunAttemptSucceeded
			if !matches || turn.Termination != nil && turn.Termination.Kind == openruntime.TerminationControlCancel && task.CancelRequestedBy == nil {
				turn, state = nil, "invalid"
			}
		}
		if turn != nil && strings.TrimSpace(turn.Result) != "" {
			task.Result = &turn.Result
		} else if t.ReplyRecovered && t.Status == domain.TaskStatusUncertain && t.RunStatus == domain.RunAttemptUncertain &&
			turn != nil && turn.Result == "" && !turn.FinalReply && t.Result != nil && strings.TrimSpace(*t.Result) != "" {
			task.Result = t.Result
			recovered = true
		}
	}
	p, err := console.ProjectConsoleTask(task)
	if err != nil {
		return nil, err
	}
	content := strings.TrimPrefix(p.Content, domain.InquiryInstructions)
	title := []rune(content)
	if len(title) > 200 {
		title = append(title[:200], '…')
	}
	progress := execution(t, time.Now())
	out := object{"task_id": t.ID, "target": t.TargetAgentID, "version": t.Version, "intent": t.Intent, "status": t.Status,
		"summary": string(title), "source": t.Source, "created_at": t.CreatedAt, "updated_at": t.UpdatedAt,
		"completion_basis": p.CompletionBasis, "outcome_state": p.OutcomeState,
		"execution": progress, "run_status": nil}
	if t.RouteID != "" {
		out["route_id"] = t.RouteID
	}
	if t.ParentTaskID != nil {
		out["parent_task_id"] = *t.ParentTaskID
		out["continue_context"] = t.ContinueContext
	}
	if t.RunID != "" {
		out["run_id"], out["run_version"], out["run_status"] = t.RunID, t.RunVersion, t.RunStatus
	}
	hasError := p.Error != nil && strings.TrimSpace(*p.Error) != "" || turn != nil && (turn.Error != "" || turn.ErrorTruncated)
	truncated := p.ResultTruncated || turn != nil && turn.ResultTruncated ||
		p.Result != nil && (truncationMarker(p.Result) || truncationMarker(t.Result))
	if truncated && task.IsTerminal() {
		out["outcome_state"] = "truncated"
	}
	recovered = recovered && !truncated
	delivery := object{
		"has_result":           p.Result != nil && strings.TrimSpace(*p.Result) != "",
		"has_error":            hasError,
		"final_reply_received": recovered || turn != nil && turn.FinalReply && !truncated,
		"result_truncated":     truncated,
	}
	if recovered {
		delivery["reply_recovered"] = true
		progress["summary"] = "已从原会话找回答复，保留原执行状态"
	}
	out["delivery"] = delivery
	if detail {
		out["content"] = content
		out["result"] = p.Result
		out["result_truncated"] = truncated
	}
	kind := ""
	// DecodeTurnResult validates the kind, actor, origin, evidence, time and
	// status together. Never forward free-form diagnostics or session data.
	if turn != nil && turn.Termination != nil {
		term := turn.Termination
		kind = term.Kind
		out["termination"] = object{"kind": kind, "origin": term.Origin, "actor_known": term.ActorKnown,
			"observed_at": term.ObservedAt.UTC(), "evidence": term.Evidence}
	}
	if d := errorDetail(task, kind, hasError, state == "invalid"); d != nil {
		if recovered {
			d["message"] = "原执行回执未获确认，已从原会话找回答复。涉及实际操作时仍需核对效果。"
		}
		out["error_detail"] = d
		if detail {
			out["error"] = d["message"]
		}
	}
	return out, nil
}

func truncationMarker(body *string) bool {
	return body != nil && strings.HasSuffix(strings.TrimSpace(*body), strings.TrimSpace(safeoutput.TruncatedMarker))
}

// Fixed summaries deliberately say nothing about user text, command lines,
// runtime diagnostics or which native conversation emitted an item.
func execution(t sqlite.MCPTaskSnapshot, now time.Time) object {
	phase := string(t.Status)
	if t.Status == domain.TaskStatusRunning {
		phase = string(t.RunStatus)
		if phase == "" {
			phase = "unconfirmed"
		}
	}
	var at any
	confirmed := t.ActivitySequence > 0
	summary := "尚无执行确认"
	if confirmed {
		at = t.LastActivityAt
		switch t.LastActivityType {
		case "run_attempt.running":
			summary = "已确认开始执行"
		case "runtime.turn.output":
			summary = "已收到执行输出"
		case "runtime.agy.step_update":
			summary = "已收到步骤更新"
		}
	}
	stale := confirmed && t.RunStatus == domain.RunAttemptRunning && t.Status == domain.TaskStatusRunning && now.Sub(t.LastActivityAt) >= 2*time.Minute
	return object{"phase": phase, "execution_confirmed": confirmed, "last_activity_at": at, "activity_sequence": t.ActivitySequence,
		"activity_count": t.ActivityCount, "summary": summary, "stale": stale}
}

func errorDetail(t domain.Task, kind string, hasError, invalid bool) object {
	code, msg := "", ""
	switch {
	case invalid:
		code, msg = "INVALID_RUN_RESULT", "执行记录无法验证。"
	case kind == openruntime.TerminationNativeInterrupt:
		code, msg = "NATIVE_INTERRUPT", "原生执行已中断，无法确认中断者。"
	case kind == openruntime.TerminationControlCancel:
		code, msg = "CONTROL_CANCELED", "指挥端取消已生效。"
	case kind == openruntime.TerminationLeaseExpired:
		code, msg = "LEASE_EXPIRED", "执行租约已过期，实际结果待核实。"
	case kind == openruntime.TerminationExecutionDeadline:
		code, msg = "EXECUTION_DEADLINE", "已达到执行时限。"
	case kind == openruntime.TerminationWorkerShutdown:
		code, msg = "WORKER_SHUTDOWN", "执行端收到关闭请求。"
	case kind == openruntime.TerminationRuntimeDisconnected:
		code, msg = "RUNTIME_DISCONNECTED", "执行连接中断，实际结果待核实。"
	case t.Status == domain.TaskStatusUncertain && t.Error != nil && *t.Error == "business_effect_unverified":
		code, msg = "BUSINESS_EFFECT_UNVERIFIED", "业务效果尚未核实。"
	case t.Status == domain.TaskStatusUncertain && t.Error != nil && *t.Error == "query_result_unverified":
		code, msg = "QUERY_RESULT_UNVERIFIED", "未确认收到完整查询回复。"
	case t.Status == domain.TaskStatusCanceled:
		code, msg = "CANCELED", "任务已取消。"
	case t.Status == domain.TaskStatusUncertain:
		code, msg = "UNCERTAIN", "执行结果待核实。"
	case t.Status == domain.TaskStatusFailed || hasError || kind == openruntime.TerminationRuntimeFailure:
		code, msg = "EXECUTION_ERROR", "执行中出现错误。"
	default:
		return nil
	}
	return object{"code": code, "message": msg}
}
