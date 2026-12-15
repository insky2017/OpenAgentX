package mcp

import (
	"context"
	"time"

	"openagentx/internal/domain"
)

// A route can fan out to at most four targets. Keep subscriptions local to
// this call, without listener goroutines, polling loops or retained state.
type taskWait struct {
	deadline          time.Time
	enabled, progress bool
	after             int64
	targets           map[string]bool
	wake              [4]<-chan struct{}
	unsubscribe       []func()
}

func (w *taskWait) reason(terminal, action bool, sequence int64) string {
	switch {
	case terminal:
		return "terminal"
	case action:
		return "action_required"
	case w.progress && sequence > w.after:
		return "progress"
	case !w.enabled || !time.Now().Before(w.deadline):
		return "timeout"
	default:
		return ""
	}
}

func (w *taskWait) annotate(out object, reason string) {
	if w.enabled {
		out["timed_out"] = reason == "timeout"
		out["wait_reason"] = reason
	}
}

func (w *taskWait) close() {
	for _, stop := range w.unsubscribe {
		stop()
	}
}

func (w *taskWait) await(ctx context.Context, s *Server, targets []string) error {
	if w.targets == nil {
		w.targets = make(map[string]bool)
	}
	before := len(w.targets)
	for _, target := range targets {
		if w.targets[target] {
			continue
		}
		if len(w.targets) >= len(w.wake) {
			return domain.ErrInvalidState
		}
		ch, stop := s.commands.SubscribeAgentProgress(target)
		w.wake[len(w.targets)] = ch
		w.targets[target] = true
		w.unsubscribe = append(w.unsubscribe, stop)
	}
	// Close the gap between initial read and subscribe. Notifications can
	// coalesce or be missed. Revocation, remote writes and recovery also
	// require a periodic reread, even with a silent broker.
	if before != len(w.targets) {
		return ctx.Err()
	}
	timer := time.NewTimer(min(time.Until(w.deadline), time.Second))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.wake[0]:
	case <-w.wake[1]:
	case <-w.wake[2]:
	case <-w.wake[3]:
	case <-timer.C:
	}
	return nil
}
