package codex

import (
	"context"
	"errors"
	"openagentx/internal/domain"
	"os"
	"path/filepath"
	"syscall"
)

// InitializeSession starts and persists an empty thread through official APIs.
// It never starts a model turn.
// Publication stays inside the native-view guard and adapter admission lock.
func (a *Adapter) InitializeSession(ctx context.Context, input *domain.AgentExecutionInput, publish func(string) (*domain.AgentSession, error)) (*domain.AgentSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active != nil || a.starting || a.unresolved || a.closed {
		return nil, errors.New("Runtime is not idle for initial session")
	}
	if a.joinedID != "" {
		return nil, errors.New("Runtime already has a thread; authoritative session must be reconciled")
	}
	if a.state.InitialStartPending {
		return nil, errors.New("initial thread/start outcome is uncertain; inspect Runtime before retrying")
	}
	if input == nil || input.WorkspaceRoot != a.config.WorkingDir || input.InstructionsContent == "" {
		return nil, errors.New("initial session requires authoritative matching Agent input")
	}
	lock, err := os.OpenFile(filepath.Join(a.config.StateDir, "terminal.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("invalid native publication lock")
	}
	if err = GuardNativePublication(lock, false); err != nil {
		return nil, err
	}
	a.starting = true
	defer func() { a.starting = false }()
	if err = a.ensureLocked(ctx); err != nil {
		return nil, err
	}
	tid := a.state.InitialThreadID
	if tid == "" {
		a.state.InitialStartPending = true
		a.state.State = "idle"
		if err = a.writeStateLocked(); err != nil {
			return nil, err
		}
		var response threadResponse
		params := map[string]any{"cwd": input.WorkspaceRoot, "model": a.config.Models[0], "developerInstructions": input.InstructionsContent, "ephemeral": false}
		if err = a.callUnlocked(ctx, "thread/start", params, &response); err != nil {
			return nil, err
		}
		if response.Thread.ID == "" {
			return nil, errors.New("thread/start omitted thread identity")
		}
		if status, e := liveStatus(response); e != nil || status != "idle" {
			return nil, errors.New("initial thread is not confirmed idle")
		}
		tid = response.Thread.ID
		a.state.InitialThreadID = tid
		a.state.InitialStartPending = false
		if err = a.writeStateLocked(); err != nil {
			return nil, err
		}
	}
	// Official Codex defers empty thread persistence until an explicit metadata
	// mutation. Naming is a public no-model operation that materializes its rollout.
	// Verify resume before publishing: a thread/read-only snapshot is insufficient.
	name := "OpenAgentX"
	if a.config.AgentID != "" {
		name += " " + a.config.AgentID
	}
	var named struct{}
	if err = a.callUnlocked(ctx, "thread/name/set", map[string]any{"threadId": tid, "name": name}, &named); err != nil {
		return nil, errors.New("initial thread naming/persistence unconfirmed")
	}
	var resumed threadResponse
	if err = a.callUnlocked(ctx, "thread/resume", map[string]any{"threadId": tid, "excludeTurns": true}, &resumed); err != nil {
		return nil, errors.New("initial thread durable resume unconfirmed")
	}
	if resumed.Thread.ID != tid {
		return nil, errors.New("initial thread durable resume changed identity")
	}
	// Retries verify the exact saved candidate; never create a replacement.
	status, err := liveStatus(resumed)
	if err != nil || status != "idle" {
		return nil, errors.New("initial thread candidate cannot be confirmed idle")
	}
	published, err := publish(tid)
	if err != nil {
		return nil, err
	}
	if published == nil || published.ThreadID != tid || published.Version < 1 {
		return nil, errors.New("invalid initial session publication receipt")
	}
	a.joinedID = tid
	a.publishedVersion = published.Version
	a.state.ThreadID = tid
	a.state.State = "idle"
	a.state.InitialThreadID = ""
	if err = a.observeJoinedLocked(ctx, &resumed); err != nil {
		return nil, err
	}
	return published, a.writeStateLocked()
}
