package runtime

import (
	"time"

	"openagentx/internal/domain"
)

// Termination records the observed cause, independently of whether side effects
// or the physical stop were verified. Only authenticated control cancellation
// identifies an actor. The identity itself is kept in the control ledger.
type Termination struct {
	Kind       string    `json:"kind"`
	Origin     string    `json:"origin"`
	ActorKnown bool      `json:"actor_known"`
	ObservedAt time.Time `json:"observed_at"`
	Evidence   string    `json:"evidence"`
}

const (
	TerminationControlCancel       = "control_cancel"
	TerminationNativeInterrupt     = "native_interrupt"
	TerminationExecutionDeadline   = "execution_deadline"
	TerminationWorkerShutdown      = "worker_shutdown"
	TerminationLeaseExpired        = "lease_expired"
	TerminationRuntimeDisconnected = "runtime_disconnected"
	TerminationRuntimeFailure      = "runtime_failure"
	TerminationUnknown             = "unknown"
)

var terminationKinds = map[string]Termination{
	TerminationControlCancel:       {Origin: "control", Evidence: "cancel_applied_and_stopped", ActorKnown: true},
	TerminationNativeInterrupt:     {Origin: "runtime", Evidence: "turn_interrupted"},
	TerminationExecutionDeadline:   {Origin: "worker", Evidence: "deadline_exceeded"},
	TerminationWorkerShutdown:      {Origin: "worker", Evidence: "shutdown_requested"},
	TerminationLeaseExpired:        {Origin: "control", Evidence: "lease_expired"},
	TerminationRuntimeDisconnected: {Origin: "runtime", Evidence: "stream_closed"},
	TerminationRuntimeFailure:      {Origin: "runtime", Evidence: "runtime_error"},
	TerminationUnknown:             {Origin: "unknown", Evidence: "insufficient_evidence"},
}

func NewTermination(kind string, observedAt time.Time) *Termination {
	t := terminationKinds[kind]
	t.Kind, t.ObservedAt = kind, observedAt.UTC()
	return &t
}

func (t Termination) Validate() error {
	want, ok := terminationKinds[t.Kind]
	if !ok || t.ObservedAt.IsZero() || t.ActorKnown != want.ActorKnown ||
		t.Origin != want.Origin || t.Evidence != want.Evidence {
		return domain.ErrInvalidInput("invalid termination evidence")
	}
	return nil
}

func (t Termination) ValidateStatus(status TurnResultStatus) error {
	if err := t.Validate(); err != nil {
		return err
	}
	switch status {
	case TurnResultCanceled:
		if t.Kind == TerminationControlCancel || t.Kind == TerminationNativeInterrupt ||
			t.Kind == TerminationExecutionDeadline || t.Kind == TerminationWorkerShutdown || t.Kind == TerminationUnknown {
			return nil
		}
	case TurnResultUncertain:
		if t.Kind != TerminationControlCancel {
			return nil
		}
	case TurnResultFailed:
		if t.Kind == TerminationRuntimeFailure || t.Kind == TerminationUnknown {
			return nil
		}
	}
	return domain.ErrInvalidInput("termination evidence contradicts turn status")
}
