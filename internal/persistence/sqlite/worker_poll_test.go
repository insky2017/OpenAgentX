package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"openagentx/internal/domain"
)

func TestEmptyWorkerPollsDoNotWaitForWriter(t *testing.T) {
	x := newSessionFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tx, err := x.r.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	until := x.guard.CheckedAt.Add(time.Minute)
	if m, e := x.r.TryClaimMailbox(ctx, x.guard, 1, until, nil); e != nil || m != nil {
		t.Fatal("mailbox", e)
	}
	if c, e := x.r.ClaimWorkerCommand(ctx, x.guard, until, nil); e != nil || c != nil {
		t.Fatal("control", e)
	}
	if work, e := x.r.ClaimNetworkWork(ctx, x.guard); !errors.Is(e, domain.ErrNotFound) || work != nil {
		t.Fatal("network", e)
	}
	bad := x.guard
	bad.FencingToken++
	if _, e := x.r.TryClaimMailbox(ctx, bad, 1, until, nil); !errors.Is(e, domain.ErrFencingRejected) {
		t.Fatal("empty poll must authenticate", e)
	}
}

func TestWorkerHeartbeatCannotRenewAfterBlockedLeaseExpires(t *testing.T) {
	x := newSessionFixture(t)
	x.r.now = func() time.Time { return x.worker.LeaseUntil }
	if _, e := x.r.HeartbeatWorker(context.Background(), x.guard, domain.WorkerStatusOnline, nil,
		x.worker.LeaseUntil.Add(time.Hour), x.worker.LeaseUntil.Add(time.Hour), nil,
		journalEvent("heartbeat-stale", "worker.heartbeat", x.f.agentPrincipal, x.f.organizationID)); !errors.Is(e, domain.ErrUnauthorized) && !errors.Is(e, domain.ErrLeaseExpired) {
		t.Fatalf("stale heartbeat renewed lease: %v", e)
	}
}
