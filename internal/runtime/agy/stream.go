package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/safeoutput"
)

const (
	maxStreamLine     = 4 << 20
	maxCapturedOutput = 1 << 20
)

type streamRecord struct {
	Type             string
	Status           string
	Text             string
	Result           string
	Error            string
	ConversationID   string
	SessionID        string
	Usage            json.RawMessage
	SideEffectsKnown *bool
}

func parseStreamJSON(reader io.Reader, sink openruntime.EventSink, proof openruntime.ExecutionStarted) (openruntime.TurnResult, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), maxStreamLine)
	var result openruntime.TurnResult
	output := &boundedCaptureWriter{limit: maxCapturedOutput}
	seen := false
	terminal := false
	var parseErr error
	var sinkErr error
	emitted := 0
	started := false
	// A resumed AGY process may issue a fresh conversation ID. Bind the
	// execution stream to its first observed ID, not the previous Run.
	conversation := ""
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var raw map[string]any
		if err := json.Unmarshal(line, &raw); err != nil {
			if parseErr == nil {
				parseErr = fmt.Errorf("decode AGY stream-json line: %w", err)
			}
			continue
		}
		seen = true
		record := decodeRecord(raw)
		if record.ConversationID != "" {
			if conversation != "" && conversation != record.ConversationID {
				if parseErr == nil {
					parseErr = errors.New("AGY changed conversation identity within the turn")
				}
				continue
			}
			conversation = record.ConversationID
			result.ProviderSessionID = record.ConversationID
		} else if record.SessionID != "" && result.ProviderSessionID == "" {
			result.ProviderSessionID = record.SessionID
		}
		if record.Usage != nil && json.Valid(record.Usage) {
			result.UsageJSON = append([]byte(nil), record.Usage...)
		}
		if record.SideEffectsKnown != nil {
			known := *record.SideEffectsKnown
			result.RuntimeSideEffectsKnown = &known
		}
		recordType := strings.ToLower(strings.TrimSpace(record.Type))
		if terminal && (recordType == "init" || recordType == "step_update" || recordType == "result" || strings.Contains(recordType, "error")) {
			parseErr = errors.Join(parseErr, fmt.Errorf("AGY reported an execution event after its terminal result"))
		}
		// Incremental output belongs to the Event Journal. Only the terminal
		// result body can serve as durable reply-delivery evidence.
		if recordType == "result" {
			text := record.Result
			if text == "" {
				text = record.Text
			}
			if text != "" {
				_, _ = output.Write([]byte(text))
			}
		}
		knownStatusEvent := recordType == "init" || recordType == "step_update" || recordType == "result" ||
			strings.Contains(recordType, "error")
		if record.Status != "" && knownStatusEvent {
			status := publicStatus(record.Status)
			if status == "" {
				if !nonTerminalStatus(record.Status) && parseErr == nil {
					parseErr = fmt.Errorf("AGY stream-json reported unsupported status %q", record.Status)
				}
			} else {
				result.Status = status
			}
		}
		if recordType == "result" {
			if terminal && parseErr == nil {
				parseErr = fmt.Errorf("AGY stream-json reported multiple terminal events")
			}
			terminal = true
			terminalStatus := publicStatus(record.Status)
			if terminalStatus != "" {
				result.Status = terminalStatus
			} else {
				if record.Error != "" {
					result.Status = openruntime.TurnResultFailed
				} else {
					if parseErr == nil {
						parseErr = fmt.Errorf("AGY terminal result omitted status")
					}
				}
			}
		}
		if record.Error != "" {
			result.Error = record.Error
			if result.Status == openruntime.TurnResultSucceeded && parseErr == nil {
				parseErr = fmt.Errorf("AGY terminal result contradicted succeeded status with an error")
			}
		}
		if recordType != "" && strings.Contains(recordType, "error") {
			result.Status = openruntime.TurnResultFailed
			terminal = true
		}
		// A fresh per-Run process owns this pipe. Initialization, generic
		// output and terminal messages alone never prove a step was running.
		liveStep := !terminal && parseErr == nil && recordType == "step_update" && validExecutionStep(raw, record)
		if sink != nil && !started && sinkErr == nil && liveStep {
			started = true
			if err := sink.Emit(nilContext(), proof.Event()); err != nil {
				sinkErr = fmt.Errorf("emit AGY execution start: %w", err)
			}
		}
		if sink != nil && sinkErr == nil && emitted < openruntime.MaxPublicOutputEvents {
			eventType, payload := publicStreamEvent(record, liveStep)
			if err := sink.Emit(nilContext(), openruntime.RuntimeEvent{
				Type: eventType, Payload: payload, OccurredAt: time.Now().UTC(),
			}); err != nil {
				sinkErr = fmt.Errorf("emit AGY Runtime Event: %w", err)
			}
			emitted++
		}
	}
	if err := scanner.Err(); err != nil {
		parseErr = errors.Join(parseErr, fmt.Errorf("read AGY stream-json: %w", err))
	}
	if !seen {
		parseErr = errors.Join(parseErr, fmt.Errorf("AGY stream-json was empty"))
	}
	result.Result = strings.TrimSpace(output.buffer.String())
	result.ResultTruncated = output.truncated
	if output.truncated {
		parseErr = errors.Join(parseErr, fmt.Errorf("AGY output exceeded the configured limit"))
	}
	if !terminal {
		parseErr = errors.Join(parseErr, fmt.Errorf("AGY stream-json ended without a terminal event"))
	}
	if result.Result == "" && result.Error == "" && result.Status == openruntime.TurnResultFailed {
		result.Error = "AGY reported a failed turn"
	}
	result = safeoutput.SanitizeTurnResult(result)
	result.FinalReply = terminal && parseErr == nil && sinkErr == nil &&
		result.Status == openruntime.TurnResultSucceeded && result.Result != "" &&
		!result.ResultTruncated && result.Error == ""
	return result, errors.Join(parseErr, sinkErr)
}

func validExecutionStep(raw map[string]any, record streamRecord) bool {
	step := raw
	if nested, exists := raw[record.Type]; exists {
		var ok bool
		step, ok = nested.(map[string]any)
		if !ok {
			return false
		}
	}
	if value, present := step["status"]; present && value != record.Status {
		return false
	}
	if value, present := step["error"]; present && value != "" && value != nil {
		return false
	}
	status := strings.ToLower(strings.TrimSpace(record.Status))
	if status != "" && status != "running" && status != "processing" {
		return false
	}
	// Native stream-json acknowledges the submitted input as DONE/user_input.
	// Later agent and tool steps carry the same conversation and step index
	// shape. Neither private text_delta nor tool_info is needed for evidence.
	_, hasState := step["state"]
	_, hasType := step["step_type"]
	_, hasIndex := step["step_index"]
	if hasState || hasType || hasIndex {
		index, ok := step["step_index"].(float64)
		if !ok || index < 0 || index >= 1<<53 || index != math.Trunc(index) ||
			domain.ValidateOpaqueID("conversation_id", record.ConversationID) != nil {
			return false
		}
		switch step["step_type"] {
		case "user_input":
			return step["state"] == "DONE"
		case "agent_response", "tool":
			return step["state"] == "ACTIVE" || step["state"] == "DONE"
		default:
			return false
		}
	}
	return status != "" || strings.TrimSpace(record.Text) != "" || strings.TrimSpace(record.Result) != ""
}

func decodeRecord(raw map[string]any) streamRecord {
	recordType := firstString(raw, "event", "type")
	payload := raw
	if nested, ok := raw[recordType].(map[string]any); ok {
		payload = nested
	}
	record := streamRecord{
		Type:           recordType,
		Status:         firstString(payload, "status"),
		Error:          firstString(payload, "error"),
		ConversationID: firstString(payload, "conversation_id", "conversationId"),
		SessionID:      firstString(payload, "session_id", "sessionId"),
	}
	if record.Type == "" {
		record.Type = firstString(payload, "event", "type")
	}
	if record.ConversationID == "" {
		record.ConversationID = firstString(raw, "conversation_id", "conversationId")
	}
	if record.SessionID == "" {
		record.SessionID = firstString(raw, "session_id", "sessionId")
	}
	for _, key := range []string{"response", "output", "text", "message", "content", "result"} {
		if value, ok := payload[key].(string); ok && value != "" {
			if key == "response" || key == "result" {
				record.Result = value
			} else if record.Text == "" {
				record.Text = value
			}
		}
	}
	if usage, ok := payload["usage"]; ok {
		if encoded, err := json.Marshal(usage); err == nil {
			record.Usage = encoded
		}
	}
	if known, ok := payload["side_effects_known"].(bool); ok {
		record.SideEffectsKnown = &known
	}
	return record
}

func firstString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := values[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
}

type publicEventPayload struct {
	Stage      string `json:"stage"`
	Status     string `json:"status,omitempty"`
	Text       string `json:"text,omitempty"`
	Diagnostic string `json:"diagnostic,omitempty"`
	HasOutput  bool   `json:"has_output,omitempty"`
	HasError   bool   `json:"has_error,omitempty"`
}

func publicStreamEvent(record streamRecord, liveStep bool) (string, json.RawMessage) {
	stage := "event"
	publishContent := false
	switch strings.ToLower(strings.TrimSpace(record.Type)) {
	case "init":
		stage = "init"
	case "step_update":
		stage = "step_update"
		publishContent = true
	case "result":
		stage = "result"
		publishContent = true
	default:
		if record.Error != "" || strings.Contains(strings.ToLower(record.Type), "error") {
			stage = "error"
			publishContent = true
		}
	}
	text := record.Result
	if text == "" {
		text = record.Text
	}
	diagnostic := record.Error
	if !publishContent {
		text = ""
		diagnostic = ""
	}
	status := string(publicStatus(record.Status))
	if liveStep {
		status = "running"
	}
	payload, _ := json.Marshal(publicEventPayload{
		Stage: stage, Status: status,
		Text: safeoutput.RedactText(text), Diagnostic: safeoutput.RedactText(diagnostic),
		HasOutput: record.Result != "" || record.Text != "", HasError: record.Error != "",
	})
	return "agy." + stage, payload
}

func publicStatus(value string) openruntime.TurnResultStatus {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "success", "succeeded", "completed", "done":
		return openruntime.TurnResultSucceeded
	case "cancelled", "canceled":
		return openruntime.TurnResultCanceled
	case "error", "failed", "failure":
		return openruntime.TurnResultFailed
	default:
		return ""
	}
}

func nonTerminalStatus(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "starting", "running", "pending", "processing":
		return true
	default:
		return false
	}
}

func normalizeEventType(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "agy.output"
	}
	var builder strings.Builder
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '_' || char == '-' {
			builder.WriteRune(char)
		} else {
			builder.WriteByte('_')
		}
	}
	return "agy." + builder.String()
}

func nilContext() context.Context { return context.Background() }
