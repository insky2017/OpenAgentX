package worker

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"syscall"

	"openagentx/internal/api"
)

// Only the dial phase proves the HTTP request never reached the peer. An EOF,
// reset or timeout after delivery is ambiguous for every state-changing POST,
// including control/network/mailbox claims and a heartbeat's journal entry.
func temporaryTransport(err error) bool {
	var timeout net.Error
	return errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, os.ErrNotExist) || errors.As(err, &timeout) && timeout.Timeout()
}

type transportFailure struct {
	cause       error
	recoverable bool
}

func (e *transportFailure) Error() string {
	if e.recoverable {
		return "Worker connection unavailable: " + e.cause.Error()
	}
	return "Worker write outcome uncertain: " + e.cause.Error()
}

func (e *transportFailure) Unwrap() error { return e.cause }

// CanReconnect identifies transport failures where a fresh request after
// lease confirmation cannot repeat an unknown side effect.
func CanReconnect(err error) bool {
	var f *transportFailure
	return errors.As(err, &f) && f.recoverable
}

func classifyTransportFailure(err error, request any, beforeResponse bool) error {
	if !temporaryTransport(err) {
		return err
	}
	var op *net.OpError
	unsent := beforeResponse && errors.As(err, &op) && op.Op == "dial"
	switch request.(type) {
	case api.NetworkBindingPullRequest, api.MailboxPayloadRequest:
		return &transportFailure{cause: err, recoverable: true}
	default:
		return &transportFailure{cause: err, recoverable: unsent}
	}
}
