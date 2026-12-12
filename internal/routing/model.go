package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"openagentx/agents/router"
)

const (
	maxCandidates    = 4
	maxResponseBytes = 256 << 10
)

type Maintainer struct {
	AgentID      string   `json:"agent_id"`
	DisplayName  string   `json:"display_name"`
	Summary      string   `json:"summary"`
	Capabilities []string `json:"capabilities"`
	Ready        bool     `json:"ready"`
	CanStartNow  bool     `json:"can_start_now"`
}

type Decision struct {
	Candidates    []Candidate `json:"candidates"`
	Clarification string      `json:"clarification"`
}

type Candidate struct {
	Target     string `json:"target"`
	Reason     string `json:"reason"`
	Assignment string `json:"assignment"`
}

var agentID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Route returns advisory data. The caller must recheck authorization, current
// readiness, ancestry and the original task boundaries before dispatch.
func (m *Model) Route(ctx context.Context, content, intent string, directory []Maintainer) (Decision, error) {
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	if (intent != "query" && intent != "mutation") || !validText(content, 64<<10) {
		return Decision{}, errors.New("router: invalid request")
	}
	var visible []Maintainer
	var eligible []string
	seen := make(map[string]bool)
	for _, entry := range directory {
		switch strings.ToLower(entry.AgentID) {
		case "router", "auto", "orchestrator", "guardian", "oaxops":
			continue
		}
		if !agentID.MatchString(entry.AgentID) || seen[entry.AgentID] {
			return Decision{}, errors.New("router: invalid directory")
		}
		seen[entry.AgentID] = true
		if entry.Capabilities == nil {
			entry.Capabilities = []string{}
		}
		visible = append(visible, entry)
		if entry.Ready {
			eligible = append(eligible, entry.AgentID)
		}
	}
	if len(eligible) == 0 {
		return Decision{Candidates: []Candidate{}, Clarification: "当前没有就绪的领域负责人，请确认可用目标。"}, nil
	}
	input, err := json.Marshal(map[string]any{"intent": intent, "content": content, "directory": visible})
	if err != nil || len(input) > 1<<20 {
		return Decision{}, errors.New("router: request too large")
	}
	payload, err := json.Marshal(map[string]any{
		"model": m.model, "stream": false,
		"messages": []map[string]string{
			{"role": "system", "content": router.Instructions()},
			{"role": "user", "content": string(input)},
		},
		"response_format": responseFormat(eligible),
	})
	if err != nil {
		return Decision{}, errors.New("router: cannot encode request")
	}
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(payload))
	if err != nil {
		return Decision{}, errors.New("router: invalid endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if m.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.apiKey)
	}
	res, err := m.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Decision{}, ctx.Err()
		}
		return Decision{}, errors.New("router: model unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Decision{}, fmt.Errorf("router: model returned HTTP %d", res.StatusCode)
	}
	mediaType, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return Decision{}, errors.New("router: expected JSON response")
	}
	data, err := boundedRead(res.Body, maxResponseBytes)
	if ctx.Err() != nil {
		return Decision{}, ctx.Err()
	}
	if err != nil {
		return Decision{}, err
	}
	return m.parseCompletion(data, eligible)
}

func responseFormat(eligible []string) map[string]any {
	textType := map[string]string{"type": "string"}
	candidate := map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{
			"target": map[string]any{"type": "string", "enum": eligible},
			"reason": textType, "assignment": textType,
		},
		"required": []string{"target", "reason", "assignment"},
	}
	return map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name": "oax_route_decision", "strict": true,
			"schema": map[string]any{
				"type": "object", "additionalProperties": false,
				"properties": map[string]any{
					"candidates":    map[string]any{"type": "array", "maxItems": maxCandidates, "items": candidate},
					"clarification": textType,
				},
				"required": []string{"candidates", "clarification"},
			},
		},
	}
}

func validText(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) && strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0)
}
