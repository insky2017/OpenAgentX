package runtime

import (
	"bytes"
	"encoding/json"
	"time"

	"openagentx/internal/domain"
)

const (
	ExecutionStartedEvent = "execution.started"
	CodexQueuedInput      = "codex_queued_input"
	AGYStepUpdate         = "agy_step_update"
	AGYACPUpdate          = "agy_acp_update"
)

// ExecutionStarted is internal to the adapter/Worker write path. The provider
// identity is checked against the durable binding and never journaled.
type ExecutionStarted struct {
	RunID             string `json:"run_id"`
	TaskID            string `json:"task_id"`
	Evidence          string `json:"evidence"`
	ProviderSessionID string `json:"provider_session_id,omitempty"`
}

func (e ExecutionStarted) Event() RuntimeEvent {
	raw, _ := json.Marshal(e)
	return RuntimeEvent{Type: ExecutionStartedEvent, Payload: raw, OccurredAt: time.Now().UTC()}
}

func DecodeExecutionStarted(raw json.RawMessage) (ExecutionStarted, error) {
	var proof ExecutionStarted
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !json.Valid(raw) || decoder.Decode(&proof) != nil ||
		domain.ValidateOpaqueID("run_id", proof.RunID) != nil || domain.ValidateOpaqueID("task_id", proof.TaskID) != nil {
		return ExecutionStarted{}, domain.ErrInvalidInput("invalid execution.started payload")
	}
	switch proof.Evidence {
	case CodexQueuedInput, AGYACPUpdate:
		if err := domain.ValidateOpaqueID("provider_session_id", proof.ProviderSessionID); err != nil {
			return ExecutionStarted{}, err
		}
	case AGYStepUpdate:
		if proof.ProviderSessionID != "" {
			return ExecutionStarted{}, domain.ErrInvalidInput("unexpected AGY proof field")
		}
	default:
		return ExecutionStarted{}, domain.ErrInvalidInput("invalid execution.started evidence")
	}
	return proof, nil
}
