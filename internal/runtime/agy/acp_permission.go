package agy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

// A decision is consumed only by its exact in-flight server request. The
// control plane's approval ID includes Run and RPC identity, not tool text.
type acpDecision struct {
	decision domain.ApprovalDecision
	done     chan error
}

func (h *acpTurn) DecideApproval(ctx context.Context, d domain.ApprovalDecision) error {
	if d.Decision != domain.ApprovalDecisionApprove && d.Decision != domain.ApprovalDecisionReject {
		return openruntime.ErrApprovalUnsupported
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h.approvalMu.Lock()
	if h.pendingApproval == "" || d.ApprovalRequestID != h.pendingApproval || h.ctx.Err() != nil {
		h.approvalMu.Unlock()
		return errors.New("AGY ACP approval no longer pending")
	}
	a := acpDecision{decision: d, done: make(chan error, 1)}
	h.pendingApproval = ""
	h.approvals <- a
	h.approvalMu.Unlock()
	select {
	case err := <-a.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-h.done:
		select {
		case err := <-a.done:
			return err
		default:
			return errors.New("AGY ACP approval not delivered")
		}
	}
}

func (h *acpTurn) permission(ctx context.Context, m acpFrame) error {
	var params struct {
		SessionID string `json:"sessionId"`
		ToolCall  struct {
			ID string `json:"toolCallId"`
		} `json:"toolCall"`
		Options []struct {
			ID   string `json:"optionId"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	if json.Unmarshal(m.Params, &params) != nil || params.SessionID != h.sid || params.ToolCall.ID == "" {
		return errACPProtocol
	}
	id := string(m.ID)
	if len(id) > 256 || len(id) == 0 || (id[0] != '"' && (id[0] < '0' || id[0] > '9')) {
		return errACPProtocol
	}
	choices := map[string]string{}
	seen := make(map[string]bool)
	for _, o := range params.Options {
		if o.ID == "" || seen[o.ID] {
			return errACPProtocol
		}
		seen[o.ID] = true
		if o.Kind == "allow_once" || o.Kind == "reject_once" {
			if choices[o.Kind] != "" {
				return errACPProtocol
			}
			choices[o.Kind] = o.ID
		}
	}
	respond := func(once string) error {
		outcome := map[string]string{"outcome": "cancelled"}
		if once != "" {
			outcome = map[string]string{"outcome": "selected", "optionId": once}
		}
		writeCtx := ctx
		if once == "" && ctx.Err() != nil {
			var cancel context.CancelFunc
			writeCtx, cancel = context.WithTimeout(context.Background(), time.Second)
			defer cancel()
		}
		return h.process.write(writeCtx, map[string]any{"id": m.ID, "result": map[string]any{"outcome": outcome}})
	}
	// Never synthesize a grant or select a persistent allow option.
	h.answer.Reset()
	if h.stopRequested || choices["allow_once"] == "" {
		return respond("")
	}
	if err := h.step(ctx, "等待审批"); err != nil {
		return err
	}
	sum := sha256.Sum256(append([]byte(h.req.RunAttempt.ID+":"+id+":"), m.Params...))
	approvalID := "agy-approval-" + hex.EncodeToString(sum[:16])
	expiry := time.Now().Add(10 * time.Minute)
	if d, ok := ctx.Deadline(); ok && d.Before(expiry) {
		expiry = d
	}
	h.approvalMu.Lock()
	h.pendingApproval = approvalID
	h.approvalMu.Unlock()
	defer func() {
		h.approvalMu.Lock()
		h.pendingApproval = ""
		h.approvalMu.Unlock()
	}()
	if err := h.emit(ctx, "approval.requested", map[string]any{
		"approval_request_id": approvalID, "scope_digest": hex.EncodeToString(sum[:]), "expires_at": expiry,
	}); err != nil {
		_ = respond("")
		return err
	}
	timer := time.NewTimer(time.Until(expiry))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		_ = respond("")
		return ctx.Err()
	case <-timer.C:
		_ = respond("")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("AGY ACP approval expired")
	case a := <-h.approvals:
		if !time.Now().Before(expiry) || ctx.Err() != nil {
			_ = respond("")
			err := errors.New("AGY ACP approval expired")
			a.done <- err
			return err
		}
		option := choices["reject_once"]
		if a.decision.Decision == domain.ApprovalDecisionApprove {
			option = choices["allow_once"]
		}
		err := respond(option)
		a.done <- err
		return err
	}
}
