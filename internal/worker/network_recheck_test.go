package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/domain"
)

type recheckBackend struct {
	networkModeAdapter
	endpoint string
}

func (b *recheckBackend) VerifyRuntimeIdentity(context.Context, domain.RuntimeIdentity) (bool, error) {
	return false, nil
}

func (b *recheckBackend) NetworkProbeEnvironment(context.Context, domain.NetworkMode) ([]string, string, error) {
	return nil, b.endpoint, nil
}

type recheckClient struct {
	*fakeWorkerClient
	binding domain.NetworkBinding
	stale   bool
}

func (c *recheckClient) PullNetworkBindings(context.Context, api.NetworkBindingPullRequest) ([]domain.NetworkBinding, error) {
	return []domain.NetworkBinding{c.binding}, nil
}

func (c *recheckClient) Heartbeat(ctx context.Context, req api.HeartbeatRequest) error {
	if err := req.Validate(); err != nil {
		return err
	}
	if c.stale && len(req.NetworkBindings) > 0 {
		return domain.ErrStaleVersion
	}
	return c.fakeWorkerClient.Heartbeat(ctx, req)
}

func TestNetworkRecheckBackoffAndStaleAckRetainAdmissionHold(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if fail.Load() {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(401)
	}))
	defer server.Close()
	descriptor := runnerTestDescriptor([]string{"direct"})
	adapter := &recheckBackend{networkModeAdapter{descriptor: descriptor}, server.URL}
	pool, err := NewBackendPool([]RuntimeBackend{{ID: "local", Adapter: adapter}})
	if err != nil {
		t.Fatal(err)
	}
	policy := domain.NetworkPolicy{Mode: domain.NetworkDirect, PolicyVersion: 3, BindingRevision: 7, ManifestDigest: strings.Repeat("a", 64), RuntimeIdentity: descriptor.RuntimeIdentity}
	client := &recheckClient{fakeWorkerClient: newFakeWorkerClient(), binding: domain.NetworkBinding{
		AgentID: "quote", BackendID: "local", Mode: policy.Mode, PolicyVersion: policy.PolicyVersion, Version: policy.BindingRevision,
		ManifestDigest: policy.ManifestDigest, RuntimeIdentity: policy.RuntimeIdentity, AppliedWorkerID: "previous-worker", AppliedGeneration: 1,
		DesiredStatus: "applied", RecoveryStage: domain.InheritApply, InheritPolicy: &policy,
	}}
	runner := newTestRunner(t, client.fakeWorkerClient, pool, false)
	runner.client = client
	session := &api.WorkerSession{Worker: domain.WorkerInstance{ID: "worker-2", AgentID: "quote", Generation: 2, FencingToken: 1, LastHeartbeatAt: time.Now(), LeaseUntil: time.Now().Add(time.Minute)}}
	runner.lease, err = newWorkerLease(session.Worker, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, health, err := pool.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runner.setHealth(health)
	retries := map[string]networkRetry{}
	pull := func() {
		t.Helper()
		if err := runner.pullBindings(ctx, session, client, retries); err != nil {
			t.Fatal(err)
		}
	}
	for i, delay := range []time.Duration{15, 30, 60, 120, 240, 300, 300} {
		pull()
		pull()
		retry := retries["local"]
		if got := calls.Load(); got != int32(i+1) || retry.delay != delay*time.Second || pool.HasAvailableBackend() {
			t.Fatalf("attempt %d calls=%d delay=%s", i+1, got, retry.delay)
		}
		ack := client.heartbeats[i].NetworkBindings["local"]
		if ack.State != "failed" || ack.Diagnostic != domain.NetworkRecheckEndpointDiagnostic || ack.Policy == nil || ack.Policy.InheritEvidence != "" {
			t.Fatal("unexpected failure acknowledgement")
		}
		// Advance the isolated retry deadline without sleeping five minutes.
		retry.next = time.Now()
		retries["local"] = retry
	}
	fail.Store(false)
	client.stale = true
	pull()
	if _, paused, _ := runner.lease.snapshot(); paused == nil || pool.HasAvailableBackend() {
		t.Fatal("stale acknowledgement opened work admission")
	}
	if err := runner.renew(ctx, session, runner.status(), nil); err != nil {
		t.Fatal(err)
	}
	if pool.HasAvailableBackend() {
		t.Fatal("bare heartbeat bypassed network gate")
	}
	client.stale = false
	pull()
	if !pool.HasAvailableBackend() || len(retries) > 0 {
		t.Fatal("confirmed recheck failed to release work admission")
	}
	select {
	case <-pool.admissionChanged:
	default:
		t.Fatal("confirmed recheck did not wake mailbox")
	}
}
