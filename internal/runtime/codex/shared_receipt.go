package codex

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"openagentx/internal/domain"
	"openagentx/internal/safeoutput"
)

// ReadSharedReceipt never resumes, creates, interrupts or unloads a thread.
// Both the Worker and the control plane use their own configured daemon socket,
// with SO_PEERCRED and the original host PID. A new host needs a new review.
func ReadSharedReceipt(ctx context.Context, workspace string, pid int, target RecoveryTarget) (*domain.CodexReceiptProof, error) {
	endpoint, err := DaemonEndpoint()
	if err != nil || pid <= 0 || !filepath.IsAbs(workspace) || target.ThreadID == "" || target.RunID == "" {
		return nil, errors.New("缺少可核验的共享会话身份")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := DialRPC(ctx, endpoint)
	if err != nil {
		return nil, errors.New("无法连接原共享 Codex 服务")
	}
	defer c.Close()
	if c.daemonPID != pid || c.Initialize(ctx, "openagentx_receipt") != nil {
		return nil, errors.New("共享 Codex 进程身份已变化")
	}
	var read threadResponse
	if err := c.Call(ctx, "thread/read", map[string]any{"threadId": target.ThreadID, "includeTurns": true}, &read); err != nil {
		return nil, errors.New("无法获取完整的原会话记录")
	}
	proof, err := matchSharedReceipt(read, workspace, target)
	if err != nil {
		return nil, err
	}
	if !threadQueuesEmpty(ctx, c, target.ThreadID) {
		return nil, errors.New("原会话仍有待执行输入、后台终端或无法核验")
	}
	if status, e := joinedStatus(ctx, c, target.ThreadID); e != nil || status != "idle" {
		return nil, errors.New("复核时原会话已不再空闲")
	}
	return proof, nil
}

func threadQueuesEmpty(ctx context.Context, c *RPCClient, tid string) bool {
	for _, method := range []string{"thread/backgroundTerminals/list", "thread/queue/list"} {
		var list struct {
			Data       *[]json.RawMessage `json:"data"`
			NextCursor *string            `json:"nextCursor"`
		}
		if err := c.Call(ctx, method, map[string]any{"threadId": tid, "limit": 1}, &list); err != nil || list.Data == nil || len(*list.Data) != 0 || list.NextCursor != nil {
			return false
		}
	}
	return true
}

func matchSharedReceipt(read threadResponse, workspace string, target RecoveryTarget) (*domain.CodexReceiptProof, error) {
	t := read.Thread
	if t.ID != target.ThreadID || t.Status.Type != "idle" || len(t.Status.Flags) > 0 || !filepath.IsAbs(t.CWD) || filepath.Clean(t.CWD) != filepath.Clean(workspace) {
		return nil, errors.New("原会话、工作区不匹配或尚未空闲")
	}
	var match *domain.CodexReceiptProof
	seen := make(map[string]bool)
	for _, turn := range t.Turns {
		if turn.ID == "" || seen[turn.ID] || turn.ItemsView != "full" ||
			(turn.Status != "completed" && turn.Status != "interrupted" && turn.Status != "failed") {
			return nil, errors.New("会话记录不完整或仍有未结束的轮次")
		}
		seen[turn.ID] = true
		users := 0
		var input, final *providerItem
		for i := range turn.Items {
			item := &turn.Items[i]
			switch item.Type {
			case "userMessage":
				users++
				if item.ClientID == target.RunID {
					if match != nil || users != 1 || item.ID == "" || len(item.Content) != 1 || item.Content[0].Type != "text" || item.Content[0].Text == "" {
						return nil, errors.New("原 Run 输入不唯一或身份不符")
					}
					input = item
				}
			case "agentMessage":
				if input != nil && item.Phase == "final_answer" {
					if final != nil || item.ID == "" {
						return nil, errors.New("无法唯一确定最终答复")
					}
					final = item
				}
			}
		}
		if input == nil {
			continue
		}
		if users != 1 || (target.TurnID != "" && turn.ID != target.TurnID) {
			return nil, errors.New("原轮次存在其他输入或与本地记录冲突")
		}
		match = &domain.CodexReceiptProof{ThreadID: t.ID, RunID: target.RunID, TurnID: turn.ID,
			InputSHA256: inputDigest(input.Content[0].Text), Workspace: t.CWD}
		if turn.Status == "completed" {
			if final == nil || strings.TrimSpace(final.Text) == "" || (len(turn.Error) > 0 && string(turn.Error) != "null") {
				return nil, errors.New("原轮次缺少无错误的最终答复")
			}
			projected := safeoutput.ProjectResultText(final.Text)
			if projected.Truncated || strings.TrimSpace(projected.Text) == "" {
				return nil, errors.New("最终答复不完整")
			}
			match.Reply = projected.Text
			match.ReplySHA256 = inputDigest(match.Reply)
		}
	}
	if match == nil {
		return nil, errors.New("找不到与原 Run 唯一对应的执行轮次")
	}
	return match, nil
}
