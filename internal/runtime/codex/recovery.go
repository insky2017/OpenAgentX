package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"openagentx/internal/domain"
	"openagentx/internal/fleet"
)

// RecoveryTarget fixes the ambiguous dispatch; a later turn cannot match it.
type RecoveryTarget struct {
	TaskID   string `json:"task_id"`
	RunID    string `json:"run_id"`
	ThreadID string `json:"thread_id"`
	TurnID   string `json:"turn_id,omitempty"`
}

type RecoveryReceipt struct {
	RecoveryTarget
	InputSHA256 string    `json:"input_sha256,omitempty"`
	ReplySHA256 string    `json:"reply_sha256,omitempty"`
	AgentID     string    `json:"agent_id"`
	BackendID   string    `json:"backend_id"`
	WorkerID    string    `json:"worker_id"`
	Generation  int64     `json:"generation"`
	PrincipalID string    `json:"principal_id"`
	ConfirmedAt time.Time `json:"confirmed_at"`
	Process     string    `json:"process"`
	Thread      string    `json:"thread"`
}

type RecoveryObservation struct {
	RecoveryTarget
	InputSHA256  string           `json:"input_sha256,omitempty"`
	ReplySHA256  string           `json:"reply_sha256,omitempty"`
	Busy         bool             `json:"busy"`
	Unresolved   bool             `json:"unresolved"`
	PID          int              `json:"pid,omitempty"`
	Process      string           `json:"process"`
	Thread       string           `json:"thread"`
	Eligible     bool             `json:"eligible"`
	Reason       string           `json:"reason,omitempty"`
	LastRecovery *RecoveryReceipt `json:"last_recovery,omitempty"`
}

// Preserve observed descendants that moved to a different process group before
// the app-server exited. Keep only live identities, never signal them.
func (a *Adapter) captureRecoveryChildren(tracker *processTracker) {
	if tracker == nil {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	tracker.captureLocked()
	a.state.RecoveryProbeFailed = tracker.err != nil
	for _, ref := range tracker.known {
		if ref != tracker.root && identityAlive(ref) {
			a.state.RecoveryChildren = append(a.state.RecoveryChildren, ref)
		}
	}
}

func (a *Adapter) InspectRecovery(ctx context.Context) RecoveryObservation {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.inspectRecoveryLocked(ctx)
}

func (a *Adapter) inspectRecoveryLocked(ctx context.Context) RecoveryObservation {
	s := a.state
	o := RecoveryObservation{RecoveryTarget: RecoveryTarget{s.TaskID, s.RunID, s.ThreadID, s.TurnID}, Unresolved: a.unresolved,
		PID: s.PID, Process: "unknown", Thread: "unknown", LastRecovery: s.Recovery}
	if a.active != nil || a.starting {
		o.Busy = true
		o.Process, o.Thread, o.Reason = "active", "active", "Worker 正在处理 turn"
		return o
	}
	if !a.unresolved {
		o.Process, o.Thread, o.Reason = "not_checked", "not_checked", "当前没有待恢复的执行"
		if a.process != nil && identityAlive(a.processIdentity) {
			o.Process = "alive"
			if a.client != nil && a.joinedID != "" {
				probe, done := context.WithTimeout(ctx, 3*time.Second)
				status, err := joinedStatus(probe, a.client, a.joinedID)
				done()
				if err != nil || status != "idle" {
					o.Busy = true
					o.Reason = "当前原生 thread 忙碌或无法核验"
				}
				o.Thread = status
			}
		}
		return o
	}
	if a.closed || s.TaskID == "" || s.RunID == "" || domain.ValidateIdentifier("thread", s.ThreadID) != nil || filepath.Base(s.ThreadID) != s.ThreadID {
		o.Reason = "缺少旧 Task、Run 或 thread 的可靠身份"
		return o
	}
	if a.config.Endpoint != "" {
		o.Process = "external"
		if !isDaemonEndpoint(a.config.Endpoint) || s.Endpoint != a.config.Endpoint || s.AgentID == "" || s.AgentID != a.config.AgentID || s.ThreadID != s.JoinedThreadID || s.ThreadID != a.joinedID || s.RecoveryProbeFailed || len(s.RecoveryChildren) != 0 {
			o.Reason = "无法核验外部 app-server 的进程所有权"
			return o
		}
		o.Process = "shared"
		proof, err := ReadSharedReceipt(ctx, a.config.WorkingDir, s.PID, o.RecoveryTarget)
		if err != nil {
			o.Reason = err.Error()
			return o
		}
		if s.InputSHA256 != "" && s.InputSHA256 != proof.InputSHA256 {
			o.Reason = "原输入与本地派单摘要不一致"
			return o
		}
		o.Thread, o.TurnID = "idle", proof.TurnID
		o.InputSHA256, o.ReplySHA256 = proof.InputSHA256, proof.ReplySHA256
		o.Eligible = true
		return o
	}
	if s.PID <= 0 {
		o.Reason = "缺少旧 app-server 的 PID"
		return o
	}
	id, status, err := readIdentity(s.PID)
	gone := errors.Is(err, os.ErrNotExist) || (err == nil && (status == "Z" || status == "X" || s.ProcessStart != 0 && id.StartTime != s.ProcessStart))
	if err != nil && !gone {
		o.Reason = "无法读取旧 app-server 的进程身份"
		return o
	}
	if gone {
		o.Process = "exited"
		if s.TurnID == "" {
			o.Reason = "旧队列提交未获得 turn 回执，无法排除尚待执行的输入"
			return o
		}
		if s.RecoveryProbeFailed || slices.ContainsFunc(s.RecoveryChildren, identityAlive) {
			o.Reason = "旧 app-server 的子进程仍在运行或无法核验"
			return o
		}
		if err := syscall.Kill(-s.PID, 0); !errors.Is(err, syscall.ESRCH) {
			o.Reason = "旧进程组仍然存在或无法核验"
			return o
		}
		free, err := noWriter(a.config.Environment, s.ThreadID)
		if err != nil || !free {
			o.Reason = "thread 的 writer 仍被占用或无法核验"
			return o
		}
		o.Thread = "writer_released"
		o.Eligible = true
		return o
	}
	o.Process = "alive"
	if a.process == nil || id != a.processIdentity || a.client == nil {
		o.Reason = "旧进程仍存活，当前 Worker 未持有该 app-server"
		return o
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var read threadResponse
	if err := a.client.Call(probe, "thread/read", map[string]any{"threadId": s.ThreadID, "includeTurns": true}, &read); err != nil || read.Thread.ID != s.ThreadID {
		o.Reason = "旧 thread 无法在原 app-server 上核验"
		return o
	}
	o.Thread = read.Thread.Status.Type
	if o.Thread != "idle" {
		o.Reason = "旧 thread 尚未确认空闲"
		return o
	}
	seen := false
	for _, turn := range read.Thread.Turns {
		switch turn.Status {
		case "completed", "interrupted", "failed":
		default:
			o.Reason = "旧 thread 内存在活动或未知状态的 turn"
			return o
		}
		seen = seen || s.TurnID != "" && turn.ID == s.TurnID
	}
	if !seen {
		o.Reason = "缺少原 turn 已结束的确认"
		return o
	}
	// An idle thread can still own tool terminals or an input queued for a
	// later turn. An absent data field or a continuation is not an empty list.
	if !threadQueuesEmpty(probe, a.client, s.ThreadID) {
		o.Reason = "原 thread 的后台终端或待执行队列尚未确认清空"
		return o
	}
	o.Eligible = true
	return o
}

// Inspect the provider's existing writer inode without creating a lock, opening
// a new thread, or starting a provider process. Missing procfs evidence blocks.
func noWriter(env []string, thread string) (bool, error) {
	home := os.Getenv("CODEX_HOME")
	for _, value := range env {
		if strings.HasPrefix(value, "CODEX_HOME=") {
			home = strings.TrimPrefix(value, "CODEX_HOME=")
		}
	}
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return false, err
		}
		home = filepath.Join(userHome, ".codex")
	}
	if !filepath.IsAbs(home) {
		return false, errors.New("unknown Codex home")
	}
	locksDir := filepath.Join(home, "thread-writer-locks")
	if info, err := os.Stat(locksDir); err != nil || !info.IsDir() {
		return false, errors.New("writer lock directory unavailable")
	}
	lockInfo, err := os.Lstat(filepath.Join(locksDir, thread+".lock"))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	st, ok := lockInfo.Sys().(*syscall.Stat_t)
	if !ok || !lockInfo.Mode().IsRegular() {
		return false, errors.New("invalid writer inode")
	}
	data, err := os.ReadFile("/proc/locks")
	if err != nil {
		return false, err
	}
	want := fmt.Sprintf("%02x:%02x:%d", unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev)), st.Ino)
	for _, field := range strings.Fields(string(data)) {
		if field == want {
			return false, nil
		}
	}
	return true, nil
}

func (a *Adapter) ConfirmRecovery(ctx context.Context, receipt RecoveryReceipt) (RecoveryObservation, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	current := a.inspectRecoveryLocked(ctx)
	if !current.Unresolved && current.LastRecovery != nil && current.LastRecovery.RecoveryTarget == receipt.RecoveryTarget {
		return current, nil
	}
	if !current.Unresolved || !current.Eligible || current.RecoveryTarget != receipt.RecoveryTarget ||
		current.InputSHA256 != receipt.InputSHA256 || current.ReplySHA256 != receipt.ReplySHA256 {
		return current, errors.New("恢复条件已变化，请重新预览")
	}
	if err := ctx.Err(); err != nil {
		return current, err
	}
	// The active state atomically contains both admission and its receipt. On
	// the next recovery archive the earlier *committed* receipt before replacing
	// it. Normal turns and restarts carry that receipt forward unchanged.
	old := a.state
	if prior := old.Recovery; prior != nil {
		raw, err := json.Marshal(prior)
		if err != nil {
			return current, err
		}
		if domain.ValidateIdentifier("run", prior.RunID) != nil {
			return current, errors.New("invalid previous recovery run")
		}
		_, err = fleet.WriteExactFileAtomic(filepath.Join(a.config.StateDir, "recoveries", prior.RunID+".json"), raw, fleet.AtomicFileOptions{})
		if err != nil {
			return current, err
		}
	}
	receipt.ConfirmedAt = time.Now().UTC()
	receipt.Process, receipt.Thread = current.Process, current.Thread
	// A missing TaskID deliberately bypasses per-task mirrors; all old
	// Task/Run records, including private native handoff evidence, stay intact.
	a.state = SessionState{ThreadID: old.ThreadID, State: "idle", Recovery: &receipt}
	if current.Process == "shared" {
		a.state.PID = old.PID
	}
	a.unresolved = false
	if err := a.writeStateLocked(); err != nil {
		a.unresolved = true
		a.state = old
		return current, err
	}
	return a.inspectRecoveryLocked(ctx), nil
}
