package agy

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"openagentx/internal/domain"
)

// InspectConversation never calls session/new, session/prompt, or an approval
// handler. Replay only establishes the identity and presence of prior dialogue.
func (a *ACPAdapter) InspectConversation(ctx context.Context, req domain.AGYSessionAdoption) (proof domain.AGYSessionProof, err error) {
	if err = req.Validate(); err != nil {
		return proof, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.active != nil || a.needsLogin {
		return proof, errors.New("AGY ACP is busy or unavailable")
	}
	cfg := a.base.config
	if req.Apply && cfg.WorkingDir != req.WorkspaceRoot {
		return proof, errors.New("AGY Worker 工作区与确认值不符")
	}
	if changed, e := a.VerifyRuntimeIdentity(ctx, cfg.RuntimeIdentity); e != nil || changed {
		return proof, errors.New("AGY 运行环境已变化，请重新核验")
	}
	env, err := a.base.environment(domain.NetworkPolicy{})
	if err != nil {
		return proof, err
	}
	p, err := openACP(ctx, cfg.Binary, cfg.WorkingDir, env, cfg.CancelGrace)
	if err != nil {
		return proof, err
	}
	defer func() { err = errors.Join(err, p.close()) }()
	if err = p.initialize(ctx); err != nil {
		return proof, err
	}
	sid := req.ConversationID
	dir, err := p.conversationDirectory(ctx, sid)
	if err != nil {
		return proof, err
	}
	proof = domain.AGYSessionProof{ConversationID: sid, SourceWorkspace: dir, WorkspaceRoot: cfg.WorkingDir}
	if !req.Apply {
		return proof, nil
	}
	if dir != req.SourceWorkspace {
		return proof, errors.New("AGY 历史工作区与确认值不符")
	}
	h := acpTurn{sid: sid}
	replay := h.outsidePrompt(true)
	var user, assistant bool
	onHistory := func(ctx context.Context, m acpFrame) error {
		if e := replay(ctx, m); e != nil {
			return e
		}
		if m.Method != "session/update" {
			return nil
		}
		var u acpUpdate
		if json.Unmarshal(m.Params, &u) != nil {
			return errACPProtocol
		}
		var message struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(u.Update.Content, &message) == nil && message.Type == "text" && strings.TrimSpace(message.Text) != "" {
			switch u.Update.Kind {
			case "user_message_chunk":
				user = true
			case "agent_message_chunk":
				assistant = true
			}
		}
		return nil
	}
	var loaded struct {
		ID     string `json:"sessionId"`
		Models struct {
			Available []struct {
				ID string `json:"modelId"`
			} `json:"availableModels"`
		} `json:"models"`
	}
	if err = p.call(ctx, "session/load", map[string]any{"sessionId": sid, "cwd": cfg.WorkingDir, "mcpServers": []any{}}, &loaded, onHistory); err != nil {
		return proof, err
	}
	if loaded.ID != sid {
		return proof, errACPProtocol
	}
	if err = p.call(ctx, "session/close", map[string]string{"sessionId": sid}, &struct{}{}, h.outsidePrompt(false)); err != nil {
		return proof, err
	}
	if !user || !assistant {
		return proof, errors.New("AGY 未返回可核验的历史问答")
	}
	for _, m := range loaded.Models.Available {
		if slices.Contains(cfg.Models, m.ID) {
			proof.HistoryVerified = true
			return proof, nil
		}
	}
	return proof, errACPModel
}

func (p *acpProcess) conversationDirectory(ctx context.Context, sid string) (string, error) {
	cursor := ""
	params := map[string]string{}
	for i := 0; i < 128; i++ {
		var page struct {
			Sessions []struct {
				ID  string `json:"sessionId"`
				CWD string `json:"cwd"`
			} `json:"sessions"`
			Next string `json:"nextCursor"`
		}
		if err := p.call(ctx, "session/list", params, &page, nil); err != nil {
			return "", err
		}
		for _, s := range page.Sessions {
			if s.ID != sid {
				continue
			}
			// AGY 1.5.31 lists the escaped path component of its workspace URI,
			// including percent-encoded Chinese names. Decode exactly once.
			dir, err := url.PathUnescape(s.CWD)
			if err != nil || !utf8.ValidString(dir) || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.ContainsAny(dir, "\x00\r\n") {
				return "", errACPProtocol
			}
			return dir, nil
		}
		if page.Next == "" {
			return "", errors.New("AGY 账号中没有目标会话")
		}
		if page.Next == cursor {
			return "", errACPProtocol
		}
		cursor = page.Next
		params["cursor"] = cursor
	}
	return "", errors.New("AGY 会话列表未读完")
}
