package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"openagentx/internal/domain"
)

func TestWorkerLeaseUsesRequestStartAndRejectsLateOrStaleConfirmation(t *testing.T) {
	const ttl = 30 * time.Second
	serverNow := time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC)
	localStart := time.Now().Add(-2 * time.Second)
	lease, err := newWorkerLease(domain.WorkerInstance{LastHeartbeatAt: serverNow, LeaseUntil: serverNow.Add(ttl)}, localStart)
	if err != nil {
		t.Fatal(err)
	}
	until, _, oldEpoch := lease.snapshot()
	if !until.Equal(localStart.Add(ttl)) {
		t.Fatal("registration response latency changed deadline")
	}
	poll, cancel, seconds := lease.poll(context.Background(), 30*time.Second)
	defer cancel()
	deadline, ok := poll.Deadline()
	if !ok || seconds == 0 || seconds > int(ttl/(2*time.Second)) || !deadline.Before(until) || time.Until(deadline) <= time.Duration(seconds)*time.Second {
		t.Fatal("poll exceeds lease or omits response time")
	}
	lease.pause()
	requestStarted := time.Now().Add(-time.Second)
	if err := lease.confirm(requestStarted, oldEpoch); err != nil {
		t.Fatal(err)
	}
	until, paused, epoch := lease.snapshot()
	if paused == nil || !until.Equal(requestStarted.Add(ttl)) {
		t.Fatal("in-flight heartbeat reopened admission or used receipt time")
	}
	if err := lease.confirm(time.Now(), epoch); err != nil {
		t.Fatal(err)
	}
	if _, p, _ := lease.snapshot(); p != nil {
		t.Fatal("fresh confirmation did not reopen admission")
	}
	lease.pause()
	lease.until = time.Now().Add(-time.Millisecond)
	if err := lease.confirm(time.Now(), epoch); !errors.Is(err, domain.ErrLeaseExpired) {
		t.Fatalf("accepted late receipt: %v", err)
	}
}
