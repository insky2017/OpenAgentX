package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"openagentx/internal/api"
	"openagentx/internal/domain"
)

type field struct {
	kind        string
	min, max    int64
	choices     []string
	description string
}
type tool struct {
	description string
	fields      map[string]field
	required    []string
	writes      bool
}

func definitions() map[string]tool {
	str := func(desc string) field { return field{kind: "string", description: desc} }
	integer := func(max int64) field { return field{kind: "integer", min: 1, max: max} }
	choice := func(values ...string) field { return field{kind: "string", choices: values} }
	key := str("Unique per operation. Reuse exactly for retries of the same request.")
	version := integer(0)
	task := str("Task ID from a receipt or list.")
	target := str("Registered maintainer ID.")
	content := str("User-authorized text. Never send credentials.")
	limit := integer(100)
	cursor := str("next_cursor from the previous page.")
	return map[string]tool{
		"oax_list_maintainers": {"List the organization's registered maintainers, capabilities and availability.", map[string]field{"cursor": cursor, "limit": limit}, nil, false},
		"oax_get_maintainer":   {"Get a maintainer's responsibilities and current readiness.", map[string]field{"agent_id": target}, []string{"agent_id"}, false},
		"oax_dispatch":         {"Create a real query or mutation task. Busy targets may queue it. Query is not an OS sandbox.", map[string]field{"target": target, "content": content, "intent": choice("query", "mutation"), "idempotency_key": key}, []string{"target", "content", "intent", "idempotency_key"}, true},
		"oax_reply":            {"Send additional input to the original target. After completion this creates a linked task.", map[string]field{"task_id": task, "content": content, "expected_version": version, "idempotency_key": key}, []string{"task_id", "content", "expected_version", "idempotency_key"}, true},
		"oax_list_tasks":       {"Browse tasks across all authorized apps by creation time.", map[string]field{"target": target, "status": str("Task status"), "source": str("mcp, local (non-MCP), or a public OAuth client ID."), "limit": limit, "cursor": cursor}, nil, false},
		"oax_get_task":         {"Read progress, result, completion basis and related tasks. Execution success and human acceptance are separate.", map[string]field{"task_id": task}, []string{"task_id"}, false},
		"oax_wait_task": {"Wait up to 30 seconds (default 10) for terminal status, user action, or optionally new confirmed activity. Timing out never cancels work.", map[string]field{"task_id": task, "timeout_seconds": integer(30),
			"after_activity_sequence": {kind: "integer", min: 0, description: "Last execution.activity_sequence observed. Enables progress waits unless explicitly disabled."},
			"return_on_progress":      {kind: "boolean", description: "Return when activity advances beyond the supplied cursor (default cursor 0)."}}, []string{"task_id"}, false},
		"oax_cancel_task": {"Request cancellation, then check the actual status. This does not undo prior effects.", map[string]field{"task_id": task, "expected_version": version, "idempotency_key": key}, []string{"task_id", "expected_version", "idempotency_key"}, true},
		"oax_review_task": {"Review a completed result, never approve runtime actions.", map[string]field{"task_id": task, "expected_version": version, "idempotency_key": key, "run_id": str("Completed Run ID."), "run_version": version, "decision": choice("accepted", "rejected"), "note": str("Review note.")}, []string{"task_id", "run_id", "run_version", "decision", "expected_version", "idempotency_key"}, true},
	}
}

func (s *Server) descriptions() []object {
	names := make([]string, 0, len(s.tools))
	for name := range s.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	list := make([]object, 0, len(names))
	for _, name := range names {
		t := s.tools[name]
		props := object{}
		for k, f := range t.fields {
			p := object{"type": f.kind}
			if f.description != "" {
				p["description"] = f.description
			}
			if f.kind == "integer" {
				p["minimum"] = f.min
				if f.max > 0 {
					p["maximum"] = f.max
				}
			}
			if f.choices != nil {
				p["enum"] = f.choices
			}
			props[k] = p
		}
		schema := object{"type": "object", "additionalProperties": false, "properties": props}
		if len(t.required) > 0 {
			schema["required"] = t.required
		}
		list = append(list, object{"name": name, "description": t.description, "inputSchema": schema, "annotations": object{"readOnlyHint": !t.writes, "destructiveHint": t.writes, "idempotentHint": true}})
	}
	return list
}

func (t tool) valid(args object) bool {
	for k, v := range args {
		f, ok := t.fields[k]
		if !ok {
			return false
		}
		if f.kind == "boolean" {
			if _, ok := v.(bool); !ok {
				return false
			}
		} else if f.kind == "integer" {
			n, ok := v.(json.Number)
			i, err := n.Int64()
			if !ok || err != nil || i < f.min || f.max > 0 && i > f.max {
				return false
			}
		} else {
			str, ok := v.(string)
			if !ok || strings.ContainsRune(str, '\x00') || len(str) > 65536 {
				return false
			}
			if len(f.choices) > 0 {
				found := false
				for _, c := range f.choices {
					if c == str {
						found = true
						break
					}
				}
				if !found {
					return false
				}
			}
		}
	}
	for _, key := range t.required {
		val, ok := args[key]
		if !ok {
			return false
		}
		if str, isText := val.(string); isText && strings.TrimSpace(str) == "" {
			return false
		}
	}
	return true
}
func str(a object, k string) string { v, _ := a[k].(string); return v }
func number(a object, k string, fallback int64) int64 {
	v, ok := a[k].(json.Number)
	if !ok {
		return fallback
	}
	i, _ := v.Int64()
	return i
}

func (s *Server) call(ctx context.Context, g domain.MCPGrant, name string, a object) (object, error) {
	taskID := str(a, "task_id")
	if taskID != "" && domain.ValidateOpaqueID("task_id", taskID) != nil {
		return nil, domain.ErrInvalidInput("invalid task ID")
	}
	if s.tools[name].writes {
		w := domain.MCPWrite{Operation: name, TaskID: taskID, Target: str(a, "target"), Content: str(a, "content"),
			Intent: str(a, "intent"), IdempotencyKey: str(a, "idempotency_key"), ExpectedVersion: number(a, "expected_version", 0),
			Decision: str(a, "decision"), Comment: str(a, "note"), RunID: str(a, "run_id"), RunVersion: number(a, "run_version", 0)}
		meta := api.CommandMeta{IdempotencyKey: w.IdempotencyKey, ExpectedVersion: w.ExpectedVersion}
		if meta.Validate(name != "oax_dispatch") != nil || strings.TrimSpace(w.IdempotencyKey) != w.IdempotencyKey {
			return nil, domain.ErrInvalidInput("invalid key or version")
		}
		if w.Target == "auto" {
			out, err := s.enqueueRoute(ctx, g, w)
			if err != nil {
				_ = s.repo.MCPAudit(ctx, g, name, "", "rejected")
			}
			return out, err
		}
		out, err := s.commands.MCPWrite(ctx, g, w)
		if err != nil {
			_ = s.repo.MCPAudit(ctx, g, name, taskID, "rejected")
		}
		return out, err
	}
	out, err := s.read(ctx, g, name, a)
	outcome := "ok"
	if err != nil {
		outcome = "failed"
	}
	if auditErr := s.repo.MCPAudit(ctx, g, name, taskID, outcome); auditErr != nil {
		return nil, auditErr
	}
	return out, err
}

// Never expose SQL diagnostics, raw Runtime errors, tokens or request bodies.
func toolError(err error) object {
	code, message := "INTERNAL_ERROR", "操作未确认，请用原幂等键查询或重试。"
	var d *domain.DomainError
	switch {
	case errors.Is(err, domain.ErrStaleVersion):
		code, message = "STALE_VERSION", "版本已改变，请重新读取。"
	case errors.Is(err, domain.ErrIdempotencyConflict):
		code, message = "IDEMPOTENCY_CONFLICT", "该幂等键已用于不同请求。"
	case errors.Is(err, domain.ErrAgentNotReady):
		code, message = "NOT_READY", "目标离线、暂停、排空或执行环境未就绪。"
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrTaskNotFound), errors.Is(err, domain.ErrAgentNotFound):
		code, message = "NOT_FOUND", "在授权组织中未找到目标。"
	case errors.Is(err, domain.ErrInvalidState), errors.Is(err, domain.ErrInvalidTransition), errors.Is(err, domain.ErrTerminalState), errors.Is(err, domain.ErrTaskCancelRequested):
		code, message = "INVALID_STATE", "当前状态不允许此操作。"
	case errors.Is(err, domain.ErrUnsupportedCapability):
		code, message = "UNAVAILABLE", "此能力未配置或当前不可用。"
	case errors.Is(err, domain.ErrUnauthorized):
		code, message = "FORBIDDEN", "授权不足或已失效。"
	case errors.As(err, &d):
		switch d.Code {
		case "INVALID_INPUT":
			code, message = d.Code, "请核对参数、任务状态与目标。"
		case "FORBIDDEN":
			code, message = d.Code, "当前授权不允许该操作。"
		case "CONFLICT":
			code, message = d.Code, "目标或版本冲突，请刷新后核对。"
		}
	}
	return object{"code": code, "message": message}
}
