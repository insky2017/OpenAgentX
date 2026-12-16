package agy

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/safeoutput"
)

type acpTurn struct {
	ctx                context.Context
	cancel             context.CancelCauseFunc
	done               chan struct{}
	req                openruntime.TurnRequest
	sink               openruntime.EventSink
	process            *acpProcess
	sid, model, effort string

	approvalMu           sync.Mutex
	pendingApproval      string
	approvals            chan acpDecision
	stopRequested        bool
	sent, bound, started bool
	emitted              int
	messageID            string
	answer               strings.Builder
	answerStarted        bool
	tools                map[string]bool
	result               openruntime.TurnResult
	err                  error
}

var errACPCancel = errors.New("AGY ACP cancellation requested")

func (h *acpTurn) Wait(ctx context.Context) (openruntime.TurnResult, error) {
	select {
	case <-ctx.Done():
		return openruntime.TurnResult{}, ctx.Err()
	case <-h.done:
		return h.result, h.err
	}
}
func (h *acpTurn) Steer(context.Context, domain.Message) error {
	return openruntime.ErrSteerUnsupported
}
func (h *acpTurn) RequestCancel(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-h.done:
		return errors.New("AGY ACP turn already finished")
	default:
		h.cancel(errACPCancel)
		return nil
	}
}

func (h *acpTurn) run(a *ACPAdapter, p *acpProcess, dir string, env []string) {
	defer func() {
		if errors.Is(h.err, errACPAuth) {
			a.authState(true)
		}
		if h.err != nil {
			if h.process != nil {
				_ = h.process.close()
				h.process = nil
			}
			h.failure(h.err)
		}
		h.result = safeoutput.SanitizeTurnResult(h.result)
		a.release(h, h.process)
	}()
	h.process = p
	setup, stop := context.WithTimeout(h.ctx, 45*time.Second)
	defer stop()
	if p == nil {
		cfg := a.base.config
		h.process, h.err = openACP(setup, cfg.Binary, dir, env, cfg.CancelGrace)
		if h.err != nil {
			return
		}
		if h.err = h.process.initialize(setup); h.err != nil {
			return
		}
	}
	if h.err = h.setup(setup, dir); h.err != nil {
		return
	}
	// Bind the exact session before a prompt can cause work. A lost receipt
	// or a rejected binding must never lead to a second submission.
	h.err = h.emit(setup, "session.bound", map[string]string{"provider_session_id": h.sid, "source": string(h.req.Execution.Spec.Session.Mode)})
	if h.err != nil {
		return
	}
	h.bound = true
	stop()
	if h.err = h.prompt(dir); h.err != nil {
		return
	}
	// The close response is a barrier between turns, including when two
	// successive tasks resume the very same provider conversation.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h.err = h.process.call(ctx, "session/close", map[string]string{"sessionId": h.sid}, &struct{}{}, h.outsidePrompt(false))
}

func (h *acpTurn) failure(err error) {
	r := openruntime.TurnResult{Status: openruntime.TurnResultUncertain, Error: "AGY ACP 未取得可核验的终态，未自动重发"}
	if h.bound {
		r.ProviderSessionID = h.sid
	}
	kind := openruntime.TerminationRuntimeFailure
	switch {
	case errors.Is(h.ctx.Err(), context.DeadlineExceeded):
		kind = openruntime.TerminationExecutionDeadline
		r.Error = "AGY ACP 执行超时，未确认最终结果"
	case errors.Is(context.Cause(h.ctx), errACPCancel):
		if !h.sent {
			r.Status = openruntime.TurnResultCanceled
			r.Error = ""
			kind = openruntime.TerminationUnknown
			h.err = nil
		}
	case h.ctx.Err() != nil:
		kind = openruntime.TerminationWorkerShutdown
	case !h.sent:
		r.Status = openruntime.TurnResultFailed
		r.Error = "AGY ACP 会话准备失败，未提交问题"
		if errors.Is(err, errACPModel) || errors.Is(err, errACPAuth) {
			r.Error = err.Error()
		}
		h.err = nil
	case errors.Is(err, errACPClosed):
		kind = openruntime.TerminationRuntimeDisconnected
		r.Error = "AGY ACP 连接中断，未自动重发"
	case errors.Is(err, errACPAuth):
		r.Error = errACPAuth.Error()
	}
	r.Termination = openruntime.NewTermination(kind, time.Now())
	h.result = r
}

type acpCompletion struct {
	Stop  string `json:"stopReason"`
	Usage *struct {
		Input  int64 `json:"inputTokens"`
		Output int64 `json:"outputTokens"`
		Total  int64 `json:"totalTokens"`
	} `json:"usage"`
}

// AGY 1.5.31 can return an executor initialization failure as a single
// assistant warning followed by end_turn, with no JSON-RPC error. Match
// the entire diagnostic, not a quoted error in a normal explanation.
var acpExecutorWarning = regexp.MustCompile(`^⚠️? failed to construct executor: failed to resolve components: unknown component: prompt section "[A-Za-z0-9_.-]+"(\r?\nunknown component: prompt section "[A-Za-z0-9_.-]+")*$`)

func (h *acpTurn) prompt(dir string) error {
	p := h.process
	if err := h.ctx.Err(); err != nil {
		return err
	}
	params := map[string]any{"sessionId": h.sid, "prompt": []map[string]string{{"type": "text", "text": buildPrompt(h.req, dir)}}}
	var end acpCompletion
	h.sent = true
	err := p.call(h.ctx, "session/prompt", params, &end, h.live)
	if err != nil {
		// Cancellation is a notification. Only the response to our original
		// RPC can prove that AGY stopped this turn. Do not retry the prompt.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		h.stopRequested = true
		if sendErr := p.write(ctx, map[string]any{"method": "session/cancel", "params": map[string]string{"sessionId": h.sid}}); sendErr != nil {
			return err
		}
		if h.ctx.Err() == nil || !errors.Is(err, h.ctx.Err()) {
			return err
		}
		if e := p.receive(ctx, "session/prompt", &end, h.live); e != nil || end.Stop != "cancelled" {
			return err
		}
	}
	if len(h.tools) != 0 {
		return errors.New("AGY ACP did not settle all tools")
	}
	r := openruntime.TurnResult{ProviderSessionID: h.sid}
	if end.Usage != nil {
		if end.Usage.Input < 0 || end.Usage.Output < 0 || end.Usage.Total < 0 {
			return errACPProtocol
		}
		r.UsageJSON, _ = json.Marshal(end.Usage)
	}
	switch end.Stop {
	case "end_turn":
		answer := strings.TrimSpace(h.answer.String())
		if acpExecutorWarning.MatchString(answer) {
			r.Status = openruntime.TurnResultFailed
			r.Error = "AGY 无法初始化执行器，当前会话的提示组件不兼容，未自动重试"
			if h.tools != nil {
				r.Status = openruntime.TurnResultUncertain
				r.Error = "AGY 执行器报错，已调用工具，执行效果待核对，未自动重试"
			}
			r.Termination = openruntime.NewTermination(openruntime.TerminationRuntimeFailure, time.Now())
			break
		}
		if answer == "" {
			return errors.New("AGY ACP missing final reply")
		}
		if !h.answerStarted {
			if err := h.step(h.ctx, "正在作答"); err != nil {
				return err
			}
		}
		r.Result = answer
		r.Status = openruntime.TurnResultSucceeded
		r.FinalReply = true
	case "cancelled":
		r.Status = openruntime.TurnResultCanceled
		kind := openruntime.TerminationNativeInterrupt
		switch context.Cause(h.ctx) {
		case context.DeadlineExceeded:
			kind = openruntime.TerminationExecutionDeadline
		case context.Canceled:
			kind = openruntime.TerminationWorkerShutdown
		case errACPCancel:
			kind = openruntime.TerminationUnknown
		}
		r.Termination = openruntime.NewTermination(kind, time.Now())
	case "max_tokens", "max_turn_requests", "refusal":
		r.Status = openruntime.TurnResultFailed
		r.Error = "AGY ACP stopped: " + end.Stop
		r.Termination = openruntime.NewTermination(openruntime.TerminationRuntimeFailure, time.Now())
	default:
		return errACPProtocol
	}
	h.result = r
	return nil
}

func (h *acpTurn) emit(ctx context.Context, kind string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return h.sink.Emit(ctx, openruntime.RuntimeEvent{Type: kind, Payload: raw, OccurredAt: time.Now().UTC()})
}

func (h *acpTurn) step(ctx context.Context, stage string) error {
	if !h.started {
		proof := openruntime.ExecutionStarted{RunID: h.req.RunAttempt.ID, TaskID: h.req.Task.ID, ProviderSessionID: h.sid, Evidence: openruntime.AGYACPUpdate}
		if err := h.sink.Emit(ctx, proof.Event()); err != nil {
			return err
		}
		h.started = true
	}
	if h.emitted >= openruntime.MaxPublicOutputEvents {
		return nil
	}
	h.emitted++
	return h.emit(ctx, "agy.step_update", map[string]string{"stage": "step_update", "status": "running", "text": stage})
}

type acpUpdate struct {
	SessionID string `json:"sessionId"`
	Update    struct {
		acpSettings
		Kind      string          `json:"sessionUpdate"`
		MessageID string          `json:"messageId"`
		ToolID    string          `json:"toolCallId"`
		Status    string          `json:"status"`
		Content   json.RawMessage `json:"content"`
	} `json:"update"`
}

func (h *acpTurn) live(ctx context.Context, m acpFrame) error {
	if m.ID != nil {
		if m.Method == "session/request_permission" {
			return h.permission(ctx, m)
		}
		return h.process.write(ctx, map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "unsupported client operation"}})
	}
	if m.Method != "session/update" {
		return nil
	}
	var event acpUpdate
	if json.Unmarshal(m.Params, &event) != nil || event.SessionID != h.sid {
		return errACPProtocol
	}
	u := event.Update
	switch u.Kind {
	case "config_option_update":
		return h.checkModel(u.acpSettings)
	case "agent_message_chunk", "agent_thought_chunk":
		var content struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(u.Content, &content) != nil || content.Type != "text" {
			return errACPProtocol
		}
		if content.Text == "" || h.stopRequested {
			return nil
		}
		if u.Kind == "agent_thought_chunk" {
			if h.started {
				return nil
			}
			return h.step(ctx, "正在处理")
		}
		if h.messageID != u.MessageID {
			h.messageID = u.MessageID
			h.answer.Reset()
		}
		if len(content.Text) > maxCapturedOutput-h.answer.Len() {
			return errors.New("AGY ACP reply too large")
		}
		if h.answer.Len() == 0 {
			h.answerStarted = false
		}
		h.answer.WriteString(content.Text)
		// A warning can span chunks. Do not attest to model execution until
		// we know it is an answer, even if the first chunk is only whitespace.
		if !h.answerStarted {
			if s := strings.TrimSpace(content.Text); s != "" && !strings.HasPrefix(strings.TrimSpace(h.answer.String()), "⚠") {
				h.answerStarted = true
				return h.step(ctx, "正在作答")
			}
		}
	case "tool_call", "tool_call_update":
		if u.ToolID == "" {
			return errACPProtocol
		}
		if u.Kind == "tool_call_update" && u.Status == "" {
			// Incremental title/content changes do not reopen a completed call.
			return nil
		}
		if h.tools == nil {
			h.tools = make(map[string]bool)
		}
		switch u.Status {
		case "completed", "failed":
			if u.Kind == "tool_call" {
				h.answer.Reset()
				if !h.stopRequested {
					if err := h.step(ctx, "已调用工具"); err != nil {
						return err
					}
				}
			}
			delete(h.tools, u.ToolID)
		case "pending", "in_progress", "":
			if !h.tools[u.ToolID] {
				if len(h.tools) >= openruntime.MaxPublicOutputEvents {
					return errACPProtocol
				}
				h.tools[u.ToolID] = true
				h.answer.Reset()
				if !h.stopRequested {
					return h.step(ctx, "正在调用工具")
				}
			}
		default:
			return errACPProtocol
		}
	case "":
		return errACPProtocol
	}
	return nil
}

var _ openruntime.TurnHandle = (*acpTurn)(nil)
