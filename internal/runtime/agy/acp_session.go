package agy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
)

type acpOption struct {
	ID      string `json:"id"`
	Value   string `json:"currentValue"`
	Options []struct {
		Value string `json:"value"`
	} `json:"options"`
}
type acpSettings struct {
	Options []acpOption `json:"configOptions"`
}

func (s acpSettings) option(id string) acpOption {
	for _, o := range s.Options {
		if o.ID == id {
			return o
		}
	}
	return acpOption{}
}
func (o acpOption) accepts(value string) bool {
	for _, candidate := range o.Options {
		if value == candidate.Value {
			return true
		}
	}
	return false
}

func validACPID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && s == id.String()
}

var errACPModel = errors.New("AGY ACP 无法确认所选模型或推理档位，未使用默认模型替代")

// Each checkout opens only the conversation selected by the control plane.
// An advertised resume skips the transcript. With load, consume history
// through its response barrier, never through the live turn handler.
func (h *acpTurn) setup(ctx context.Context, dir string) error {
	p := h.process
	method := "session/new"
	params := map[string]any{"cwd": dir, "mcpServers": []any{}}
	if b := h.req.SessionBinding; b != nil {
		h.sid = b.ProviderSessionID
		method = "session/load"
		if p.resume {
			method = "session/resume"
		}
		params["sessionId"] = h.sid
	}
	var r struct {
		acpSettings
		ID     string `json:"sessionId"`
		Models struct {
			Available []struct {
				ID string `json:"modelId"`
			} `json:"availableModels"`
		} `json:"models"`
	}
	if err := p.call(ctx, method, params, &r, h.outsidePrompt(method == "session/load")); err != nil {
		return err
	}
	if !validACPID(r.ID) || h.sid != "" && r.ID != h.sid {
		return errors.New("AGY ACP returned a different or invalid session")
	}
	h.sid = r.ID
	requested := h.req.Execution.Spec.Model
	found := false
	for _, m := range r.Models.Available {
		if m.ID == requested {
			found = true
			break
		}
	}
	if !found {
		return errACPModel
	}
	h.model = requested
	if !r.option("model").accepts(requested) {
		i := strings.LastIndexByte(requested, '-')
		if i <= 0 {
			return errACPModel
		}
		h.model, h.effort = requested[:i], requested[i+1:]
	}
	settings := r.acpSettings
	for _, selection := range []struct{ id, value string }{{"model", h.model}, {"thought_level", h.effort}} {
		if selection.value == "" {
			continue
		}
		o := settings.option(selection.id)
		if !o.accepts(selection.value) {
			return errACPModel
		}
		if o.Value == selection.value {
			continue
		}
		var ack acpSettings
		err := p.call(ctx, "session/set_config_option", map[string]string{"sessionId": h.sid, "configId": selection.id, "value": selection.value}, &ack, h.outsidePrompt(false))
		if err != nil {
			return err
		}
		settings = ack
	}
	return h.checkModel(settings)
}

func (h *acpTurn) checkModel(s acpSettings) error {
	if s.option("model").Value != h.model || h.effort != "" && s.option("thought_level").Value != h.effort {
		return errACPModel
	}
	return nil
}

func (h *acpTurn) outsidePrompt(replay bool) acpHandler {
	return func(_ context.Context, m acpFrame) error {
		if m.ID != nil {
			return errACPProtocol
		}
		if m.Method != "session/update" {
			return nil
		}
		var event acpUpdate
		if json.Unmarshal(m.Params, &event) != nil || !validACPID(event.SessionID) || h.sid != "" && event.SessionID != h.sid {
			return errACPProtocol
		}
		switch event.Update.Kind {
		case "":
			return errACPProtocol
		case "user_message_chunk", "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update":
			if !replay {
				return errACPProtocol
			}
		}
		return nil
	}
}
