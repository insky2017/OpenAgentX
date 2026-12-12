package routing

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// The provider envelope may contain usage and other metadata. Only one final
// assistant message is meaningful. Never forward its raw text on failure.
func (m *Model) parseCompletion(data []byte, eligible []string) (Decision, error) {
	invalid := errors.New("router: invalid or incomplete completion")
	var choices []json.RawMessage
	var index int
	var finish, role, content string
	var message json.RawMessage
	if !object(data, map[string]any{"choices": &choices, "error": nil}, true) || len(choices) != 1 ||
		!object(choices[0], map[string]any{"index": &index, "finish_reason": &finish, "message": &message, "error": nil}, true) ||
		index != 0 || finish != "stop" ||
		!object(message, map[string]any{
			"role": &role, "content": &content, "error": nil, "refusal": nil, "tool_calls": nil, "function_call": nil,
		}, true) || role != "assistant" {
		return Decision{}, invalid
	}
	var rows []json.RawMessage
	var clarification *string
	if !object([]byte(content), map[string]any{"candidates": &rows, "clarification": &clarification}, false) ||
		rows == nil || clarification == nil || len(rows) > maxCandidates {
		return Decision{}, invalid
	}
	if len(rows) == 0 {
		if !validText(*clarification, 4096) || m.exposesKey(*clarification) {
			return Decision{}, invalid
		}
		return Decision{Candidates: []Candidate{}, Clarification: *clarification}, nil
	}
	if *clarification != "" {
		return Decision{}, invalid
	}
	decision := Decision{Candidates: make([]Candidate, 0, len(rows))}
	targets := make(map[string]bool)
	assignments := make(map[string]bool)
	for _, row := range rows {
		var c Candidate
		if !object(row, map[string]any{"target": &c.Target, "reason": &c.Reason, "assignment": &c.Assignment}, false) ||
			!slices.Contains(eligible, c.Target) || targets[c.Target] || !validText(c.Reason, 2048) || !validText(c.Assignment, 64<<10) {
			return Decision{}, invalid
		}
		normalized := strings.ToLower(strings.Join(strings.Fields(c.Assignment), " "))
		if assignments[normalized] || m.exposesKey(c.Reason) || m.exposesKey(c.Assignment) {
			return Decision{}, invalid
		}
		targets[c.Target], assignments[normalized] = true, true
		decision.Candidates = append(decision.Candidates, c)
	}
	return decision, nil
}

// A misconfigured gateway may echo the authorization header into a valid answer.
func (m *Model) exposesKey(text string) bool {
	return m.apiKey != "" && strings.Contains(text, m.apiKey)
}

// object matches exact field names. encoding/json's ordinary struct decoding
// accepts duplicate and case-folded keys. A nil destination allows null only.
func object(data []byte, fields map[string]any, allowMetadata bool) bool {
	if !utf8.Valid(data) || !json.Valid(data) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if token, _ := d.Token(); token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return false
		}
		dst, known := fields[key]
		if !known {
			if _, alias := fields[strings.ToLower(key)]; !allowMetadata || alias {
				return false
			}
			continue
		}
		if bytes.Equal(value, []byte("null")) {
			if dst != nil {
				return false
			}
		} else if dst == nil || json.Unmarshal(value, dst) != nil {
			return false
		}
	}
	return true
}
