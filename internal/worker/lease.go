package worker

import (
	"context"
	"sync"
	"time"

	workerclient "openagentx/internal/client/worker"
	"openagentx/internal/domain"
)

// Heartbeat returns 204 without an expiry. Both timestamps in the registration
// are server timestamps. Anchor their difference at the LOCAL request start,
// before server processing, so clock skew and response latency never add time.
type workerLease struct {
	ttl                time.Duration
	mu                 sync.Mutex
	until              time.Time
	paused             chan struct{}
	resolving          int
	verifiedAfterPause bool
	epoch              uint64
	wake               chan struct{}
}

func newWorkerLease(worker domain.WorkerInstance, started time.Time) (*workerLease, error) {
	ttl := worker.LeaseUntil.Sub(worker.LastHeartbeatAt)
	if worker.LastHeartbeatAt.IsZero() || ttl <= 0 || !time.Now().Before(started.Add(ttl)) {
		return nil, domain.ErrLeaseExpired
	}
	return &workerLease{ttl: ttl, until: started.Add(ttl), wake: make(chan struct{}, 1)}, nil
}

func (l *workerLease) snapshot() (time.Time, chan struct{}, uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.until, l.paused, l.epoch
}

func (l *workerLease) pause() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.epoch++
	l.verifiedAfterPause = false
	if l.paused == nil {
		l.paused = make(chan struct{})
		select {
		case l.wake <- struct{}{}:
		default:
		}
	}
}

// Hold the gate until all in-flight receipt lookups are verified. Heartbeats
// still renew the lease, but cannot release another request's admission hold.
func (l *workerLease) reconcile() func(bool) {
	l.mu.Lock()
	l.resolving++
	if l.paused == nil {
		l.paused = make(chan struct{})
		l.verifiedAfterPause = true
	}
	l.mu.Unlock()
	return func(verified bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.resolving--
		if !verified {
			l.verifiedAfterPause = false
			l.epoch++
			select {
			case l.wake <- struct{}{}:
			default:
			}
		}
		l.resumeIfVerified()
	}
}

func (l *workerLease) resumeIfVerified() {
	if l.resolving == 0 && l.paused != nil && l.verifiedAfterPause {
		close(l.paused)
		l.paused = nil
	}
}

func (l *workerLease) confirm(started time.Time, epoch uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if !now.Before(l.until) || !now.Before(started.Add(l.ttl)) {
		return domain.ErrLeaseExpired
	}
	l.until = started.Add(l.ttl)
	// A request already in flight when another loop lost connectivity cannot
	// release admission. The heartbeat loop must validate again after the loss.
	if l.paused != nil && epoch == l.epoch {
		l.verifiedAfterPause = true
		l.resumeIfVerified()
	}
	return nil
}

func (l *workerLease) wait(ctx context.Context) error {
	for {
		until, paused, _ := l.snapshot()
		if err := ctx.Err(); err != nil {
			return err
		}
		if !time.Now().Before(until) {
			return domain.ErrLeaseExpired
		}
		if paused == nil {
			return nil
		}
		timer := time.NewTimer(time.Until(until))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-paused:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (l *workerLease) request(ctx context.Context) (context.Context, context.CancelFunc) {
	// A standalone ActiveRunManager may be used without a resident lease loop.
	if l == nil {
		return context.WithCancel(ctx)
	}
	until, _, _ := l.snapshot()
	return context.WithDeadline(workerclient.WithReconciliation(ctx, l.reconcile), until)
}

func (l *workerLease) poll(ctx context.Context, wait time.Duration) (context.Context, context.CancelFunc, int) {
	until, _, _ := l.snapshot()
	wait = min(wait, max(0, time.Until(until)/2))
	seconds := int(wait / time.Second)
	budget := time.Duration(seconds)*time.Second + min(5*time.Second, l.ttl/3)
	deadline := time.Now().Add(budget)
	if until.Before(deadline) {
		deadline = until
	}
	child, cancel := context.WithDeadline(workerclient.WithReconciliation(ctx, l.reconcile), deadline)
	return child, cancel, seconds
}

func (l *workerLease) waitAfterEmpty(ctx context.Context, seconds int) {
	// Subsecond remaining budgets cannot be expressed by the long-poll API.
	if seconds != 0 {
		return
	}
	timer := time.NewTimer(min(100*time.Millisecond, l.ttl/8))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// Pause every admission loop on a recoverable wire failure. Every other
// failure, including an uncertain write, is returned to the supervisor.
func (l *workerLease) connectionError(err error) error {
	if !workerclient.CanReconnect(err) {
		return err
	}
	l.pause()
	return nil
}
