package worker

import (
	"context"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func TestControlCancellationNeedsStopEvidenceAfterRequest(t *testing.T) {
	at := time.Now()
	for _, tc := range []struct {
		name       string
		status     openruntime.TurnResultStatus
		observed   time.Time
		kind, want string
	}{
		{"applied", openruntime.TurnResultCanceled, at.Add(time.Second), openruntime.TerminationNativeInterrupt, openruntime.TerminationControlCancel},
		{"already stopped", openruntime.TurnResultCanceled, at.Add(-time.Second), openruntime.TerminationNativeInterrupt, openruntime.TerminationNativeInterrupt},
		{"uncertain stop", openruntime.TurnResultUncertain, at.Add(time.Second), openruntime.TerminationNativeInterrupt, openruntime.TerminationNativeInterrupt},
		{"connection lost", openruntime.TurnResultUncertain, at.Add(time.Second), openruntime.TerminationRuntimeDisconnected, openruntime.TerminationRuntimeDisconnected},
		{"deadline", openruntime.TurnResultCanceled, at.Add(time.Second), openruntime.TerminationExecutionDeadline, openruntime.TerminationExecutionDeadline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newFakeWorkerClient()
			m := ActiveRunManager{client: client, session: api.WorkerSession{Worker: domain.WorkerInstance{ID: "worker-1", Generation: 1, FencingToken: 1}}}
			active := &activeTurn{controlCancelAt: at, request: openruntime.TurnRequest{Task: domain.Task{ID: "task-a", Version: 2}, RunAttempt: domain.RunAttempt{ID: "run-a", Version: 1}}}
			if err := m.finish(context.Background(), active, waitResult{runID: "run-a", result: openruntime.TurnResult{Status: tc.status, Termination: openruntime.NewTermination(tc.kind, tc.observed)}}); err != nil {
				t.Fatal(err)
			}
			result := client.finishes[0].request.Result
			if result.Status != tc.status || result.Termination == nil || result.Termination.Kind != tc.want || result.Termination.ActorKnown != (tc.want == openruntime.TerminationControlCancel) || result.SideEffectsKnown {
				t.Fatalf("ambiguous or misattributed stop in %s", tc.name)
			}
		})
	}
}
