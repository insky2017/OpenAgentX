package domain

import (
	"encoding/hex"
	"errors"
	"strings"
)

// A Worker instance owns one serial stream per operation kind. The identity is
// (worker_instance_id, generation, kind, ordinal). An ordinal must never be
// reused, even after a response is lost. A new process needs a new instance.
type WorkerOperation struct {
	Kind    string `json:"kind"`
	Ordinal int64  `json:"ordinal"`
	Digest  string `json:"request_digest"`
}

const (
	OpHeartbeat    = "heartbeat"
	OpMailboxClaim = "mailbox.claim"
	OpControlClaim = "control.claim"
	OpNetworkClaim = "network.claim"
	OpBegin        = "run.begin"
	OpAccept       = "mailbox.accept"
	OpControlAck   = "control.ack"
	OpNetworkAck   = "network.ack"
	OpEvents       = "run.events"
	OpFinish       = "run.finish"

	OpCommitted    = "committed"
	OpNotCommitted = "not_committed"
	OpUnknown      = "unknown"
)

var ErrWorkerOperationRecorded = errors.New("Worker operation already recorded")

func (op WorkerOperation) Validate() error {
	switch op.Kind {
	case OpHeartbeat, OpMailboxClaim, OpControlClaim, OpNetworkClaim, OpBegin,
		OpAccept, OpControlAck, OpNetworkAck, OpEvents, OpFinish:
	default:
		return ErrInvalidInput("invalid Worker operation kind")
	}
	if op.Ordinal <= 0 || len(op.Digest) != 64 || strings.ToLower(op.Digest) != op.Digest {
		return ErrInvalidInput("invalid Worker operation")
	}
	if _, err := hex.DecodeString(op.Digest); err != nil {
		return ErrInvalidInput("invalid Worker operation digest")
	}
	return nil
}

type WorkerOperationReceipt struct {
	WorkerOperation
	State      string `json:"state"`
	ResourceID string `json:"resource_id,omitempty"`
}
