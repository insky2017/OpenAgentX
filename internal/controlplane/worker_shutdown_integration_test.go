package controlplane

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/api/workerapi"
	workerclient "openagentx/internal/client/worker"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/transport/unixhttp"
)

type shutdownObservedBroker struct {
	WakeupBroker
	subscribed chan string
}

func (b shutdownObservedBroker) Subscribe(topic string) (<-chan struct{}, func()) {
	wake, stop := b.WakeupBroker.Subscribe(topic)
	b.subscribed <- topic
	return wake, stop
}

type shutdownCommittedState struct {
	WorkerState
	committed, release chan struct{}
}

func (s shutdownCommittedState) TryClaimMailbox(ctx context.Context, guard domain.WorkerWriteGuard, capacity int, until time.Time, event *domain.JournalEvent) (*domain.MailboxItem, error) {
	item, err := s.WorkerState.TryClaimMailbox(ctx, guard, capacity, until, event)
	if item != nil && err == nil {
		close(s.committed)
		<-s.release
	}
	return item, err
}
func (s shutdownCommittedState) ClaimWorkerCommand(ctx context.Context, guard domain.WorkerWriteGuard, until time.Time, event *domain.JournalEvent) (*domain.WorkerCommand, error) {
	item, err := s.WorkerState.ClaimWorkerCommand(ctx, guard, until, event)
	if item != nil && err == nil {
		close(s.committed)
		<-s.release
	}
	return item, err
}

func shutdownUDSFixture(t *testing.T) (*workerTestEnvironment, *workerclient.UnixHTTPWorkerClient, *api.WorkerSession, context.CancelFunc, <-chan error) {
	return workerUDSFixture(t, nil)
}

func workerUDSFixture(t *testing.T, configure func(*workerTestEnvironment)) (*workerTestEnvironment, *workerclient.UnixHTTPWorkerClient, *api.WorkerSession, context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	e := newWorkerTestEnvironment(t, func(o *WorkerServiceOptions) { o.StopClaims = ctx.Done() })
	if configure != nil {
		configure(e)
	}
	handler, err := workerapi.NewHandler(e.service, workerapi.StaticPrincipal(e.workerID))
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "control.sock")
	server, err := unixhttp.NewServer(socket, handler, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()
	waitForSocket(t, socket)
	client, err := workerclient.NewUnixHTTPWorkerClient(socket)
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.RegisterWorker(context.Background(), api.RegisterRequest{ContractVersion: api.ContractVersion, AgentID: e.agentID, WorkerInstanceID: "shutdown-worker", Transport: domain.WorkerTransportUnix, Capabilities: []string{"coding"}, Backends: []openruntime.BackendRegistration{e.backend}})
	if err != nil {
		t.Fatal(err)
	}
	e.bootstrapInherit(t, session)
	e.heartbeat(t, session)
	return e, client, session, stop, done
}

func TestDaemonShutdownCompletesEmptyLongPollsWithDefinitiveReceipts(t *testing.T) {
	e, client, session, stop, done := shutdownUDSFixture(t)
	subscribed := make(chan string, 2)
	e.service.broker = shutdownObservedBroker{e.broker, subscribed}
	results := make(chan error, 2)
	request := claimRequest(session, 1)
	request.WaitSeconds = 30
	go func() {
		item, err := client.ClaimMailbox(context.Background(), request)
		if item != nil {
			err = errors.New("unexpected mailbox item")
		}
		results <- err
	}()
	go func() {
		item, err := client.ClaimWorkerCommand(context.Background(), controlClaimRequest(session, 30))
		if item != nil {
			err = errors.New("unexpected command")
		}
		results <- err
	}()
	for range 2 {
		select {
		case <-subscribed:
		case <-time.After(3 * time.Second):
			t.Fatal("long poll did not reach idle subscription")
		}
	}
	stop()
	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("shutdown lost definitive empty receipt: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("long poll outlived graceful shutdown")
		}
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not finish shutdown")
	}
	// Shutdown is not an authentication/fencing bypass, and cannot claim new work.
	request.FencingToken++
	if _, err := e.service.ClaimMailbox(context.Background(), e.workerID, session.SessionToken, request); !errors.Is(err, domain.ErrFencingRejected) {
		t.Fatalf("shutdown bypassed fencing: %v", err)
	}
	request.FencingToken--
	task := e.createTask(t, "after-shutdown")
	item, err := e.service.ClaimMailbox(context.Background(), e.workerID, session.SessionToken, request)
	if err != nil || item != nil {
		t.Fatalf("shutdown admitted new claim: item=%v err=%v", item, err)
	}
	stored, err := e.repository.GetMailboxItem(context.Background(), task.MailboxItem.ID)
	if err != nil || stored.State != domain.MailboxStatePending {
		t.Fatalf("shutdown mutated pending item: state=%v err=%v", stored, err)
	}
}

func TestDaemonShutdownPreservesCommittedClaimReceipts(t *testing.T) {
	for _, kind := range []string{"mailbox", "command"} {
		t.Run(kind, func(t *testing.T) {
			e, client, session, stop, done := shutdownUDSFixture(t)
			gate := shutdownCommittedState{WorkerState: e.repository, committed: make(chan struct{}), release: make(chan struct{})}
			e.service.state = gate
			var want string
			if kind == "mailbox" {
				want = e.createTask(t, "committed").MailboxItem.ID
			} else {
				want = createWorkerCommand(t, newWorkerAdminTestService(t, e, e.broker), e, session, "committed").ID
			}
			type result struct {
				id  string
				err error
			}
			results := make(chan result, 1)
			go func() {
				if kind == "mailbox" {
					item, err := client.ClaimMailbox(context.Background(), claimRequest(session, 1))
					id := ""
					if item != nil {
						id = item.ID
					}
					results <- result{id, err}
				} else {
					item, err := client.ClaimWorkerCommand(context.Background(), controlClaimRequest(session, 30))
					id := ""
					if item != nil {
						id = item.ID
					}
					results <- result{id, err}
				}
			}()
			select {
			case <-gate.committed:
			case <-time.After(3 * time.Second):
				t.Fatal("claim did not commit")
			}
			stop()
			close(gate.release)
			select {
			case got := <-results:
				if got.err != nil || got.id != want {
					t.Fatalf("committed claim lost or replaced by empty receipt: id=%s err=%v", got.id, got.err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("committed receipt did not complete")
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("server did not finish shutdown")
			}
		})
	}
}
