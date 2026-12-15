package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"strings"

	"openagentx/internal/domain"
)

const (
	WorkerOperationPath    = "/api/v1/workers/{worker-id}/operations/resolve"
	WorkerOperationHeader  = "X-OpenAgentX-Operation-Ordinal"
	ErrorOperationRecorded = "WORKER_OPERATION_RECORDED"
)

// The ordinal header is deliberately not an HTTP Idempotency-Key. A lost
// response authorizes a receipt lookup, never a transport replay.
func OperationKind(body any, path string) string {
	switch body.(type) {
	case HeartbeatRequest, *HeartbeatRequest:
		return domain.OpHeartbeat
	case ClaimRequest, *ClaimRequest:
		return domain.OpMailboxClaim
	case ControlClaimRequest, *ControlClaimRequest:
		return domain.OpControlClaim
	case NetworkWorkPullRequest, *NetworkWorkPullRequest:
		return domain.OpNetworkClaim
	case BeginAttemptRequest, *BeginAttemptRequest:
		return domain.OpBegin
	case AcceptRequest, *AcceptRequest:
		return domain.OpAccept
	case ControlAckRequest, *ControlAckRequest:
		if !strings.HasSuffix(path, "/released-ack") {
			return domain.OpControlAck
		}
	case NetworkWorkAckRequest, *NetworkWorkAckRequest:
		return domain.OpNetworkAck
	case EventBatch, *EventBatch:
		return domain.OpEvents
	case FinishRunRequest, *FinishRunRequest:
		return domain.OpFinish
	}
	return ""
}

func OperationHash(method, requestURI string) hash.Hash {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n", method, requestURI)
	return h
}

type opKey struct{}

func WithWorkerOperation(ctx context.Context, op domain.WorkerOperation) context.Context {
	return context.WithValue(ctx, opKey{}, op)
}
func WorkerOperationFrom(ctx context.Context) *domain.WorkerOperation {
	if op, ok := ctx.Value(opKey{}).(domain.WorkerOperation); ok {
		return &op
	}
	return nil
}

// Seal=false is a read-only lookup. Seal=true arbitrates with the original
// writer in SQLite before it can report a definitive negative.
type ResolveOperationRequest struct {
	NetworkBindingPullRequest
	Operation           domain.WorkerOperation `json:"operation"`
	Seal                bool                   `json:"seal"`
	IncludeAgentSession bool                   `json:"include_agent_session,omitempty"`
}
type ResolveOperationResponse struct {
	Receipt domain.WorkerOperationReceipt `json:"receipt"`
	Mailbox *domain.MailboxItem           `json:"mailbox,omitempty"`
	Command *domain.WorkerCommand         `json:"command,omitempty"`
	Network *NetworkWorkEnvelope          `json:"network,omitempty"`
	Begin   *BeginAttemptResponse         `json:"begin,omitempty"`
	Session *domain.AgentSession          `json:"session,omitempty"`
}

// BeginEvidence pins all input that could change independently of the frozen
// RunAttempt. No message bodies or session identifiers are duplicated in SQL.
type BeginEvidence struct {
	TaskID      string `json:"task_id"`
	MailboxID   string `json:"mailbox_id"`
	TaskVersion int64  `json:"task_version"`
	InputDigest string `json:"input_digest"`
}

func BeginInputDigest(messages []domain.Message, binding *domain.SessionBinding) (string, error) {
	b, err := json.Marshal(struct {
		Messages []domain.Message
		Binding  *domain.SessionBinding
	}{messages, binding})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}
