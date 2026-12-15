package worker

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/domain"
)

// A lane is held until this operation has a final disposition. Never let a
// later request overwrite the one outstanding receipt before reconciliation.
type operationLane struct {
	gate    chan struct{}
	ordinal int64
}

type admissionKey struct{}

// WithReconciliation lets the runner suspend new admissions while the
// transport verifies an ambiguous result. Lease renewal continues separately.
func WithReconciliation(ctx context.Context, enter func() func(bool)) context.Context {
	return context.WithValue(ctx, admissionKey{}, enter)
}

func (c *UnixHTTPWorkerClient) do(ctx context.Context, method, path string, query url.Values, body, response any, authenticated bool) error {
	uri := path
	if len(query) > 0 {
		uri += "?" + query.Encode()
	}
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode Worker API request: %w", err)
	}
	kind := api.OperationKind(body, path)
	if kind == "" {
		return c.doHTTP(ctx, method, uri, data, body, response, authenticated, 0)
	}
	value, _ := c.operations.LoadOrStore(kind, &operationLane{gate: make(chan struct{}, 1)})
	lane := value.(*operationLane)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case lane.gate <- struct{}{}:
	}
	defer func() { <-lane.gate }()
	lane.ordinal++
	var wait time.Duration
	switch req := body.(type) {
	case api.ClaimRequest:
		wait = time.Duration(req.WaitSeconds) * time.Second
	case api.ControlClaimRequest:
		wait = time.Duration(req.WaitSeconds) * time.Second
	}
	// Budget both RPCs inside the caller's lease. Leave the server its
	// advertised polling time plus a separate processing allowance.
	initial, cancel := requestBudget(ctx, wait)
	err = c.doHTTP(initial, method, uri, data, body, response, authenticated, lane.ordinal)
	cancel()
	if err == nil || ctx.Err() != nil || CanReconnect(err) {
		return err
	}
	var httpErr *APIError
	if errors.As(err, &httpErr) && httpErr.StatusCode < 500 && httpErr.Code != api.ErrorOperationRecorded && httpErr.StatusCode != http.StatusRequestTimeout {
		return err
	}
	op := domain.WorkerOperation{Kind: kind, Ordinal: lane.ordinal}
	hash := api.OperationHash(method, uri)
	hash.Write(data)
	op.Digest = hex.EncodeToString(hash.Sum(nil))
	req := api.ResolveOperationRequest{Operation: op, Seal: true, IncludeAgentSession: query.Get("include_agent_session") == "true"}
	if json.Unmarshal(data, &req.NetworkBindingPullRequest) != nil || req.NetworkBindingPullRequest.Validate() != nil {
		return err
	}
	finish := func(bool) {}
	if enter, ok := ctx.Value(admissionKey{}).(func() func(bool)); ok {
		finish = enter()
	}
	result, resolveErr := c.resolve(ctx, req)
	if resolveErr == nil {
		resolveErr = restoreReceipt(req, result, path, response)
	}
	finish(resolveErr == nil)
	if resolveErr != nil {
		// A dial failure *during resolution* says nothing about the first
		// request. Only return CanReconnect after a proven negative.
		if result.Receipt.State == domain.OpNotCommitted && CanReconnect(resolveErr) {
			// Do not wrap the original EOF as well. Its pre-resolution
			// uncertain classification would hide the authoritative seal.
			return fmt.Errorf("Worker %s #%d (%v): %w", kind, lane.ordinal, err, resolveErr)
		}
		return fmt.Errorf("Worker %s #%d (%w): %w", kind, lane.ordinal, err, resolveErr)
	}
	return nil
}

func requestBudget(ctx context.Context, wait time.Duration) (context.Context, context.CancelFunc) {
	if end, ok := ctx.Deadline(); ok {
		margin := max(0, time.Until(end)-wait)
		return context.WithDeadline(ctx, end.Add(-min(3*time.Second, margin*3/5)))
	}
	return context.WithCancel(ctx)
}

// Only receipt reconciliation can be repeated. A lost negative seal is
// recovered by the same ordinal; no call here reissues a business operation.
func (c *UnixHTTPWorkerClient) resolve(ctx context.Context, req api.ResolveOperationRequest) (api.ResolveOperationResponse, error) {
	path := replacePath(api.WorkerOperationPath, "{worker-id}", req.WorkerInstanceID)
	data, err := json.Marshal(req)
	if err != nil {
		return api.ResolveOperationResponse{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for attempt := 0; attempt < 3; attempt++ {
		var out api.ResolveOperationResponse
		attemptCtx, stop := context.WithTimeout(ctx, time.Second)
		err = c.doHTTP(attemptCtx, http.MethodPost, path, data, req, &out, true, 0)
		stop()
		if err == nil {
			return out, nil
		}
		var e *APIError
		if errors.As(err, &e) && e.StatusCode < 500 {
			return out, err
		}
		if attempt == 2 {
			break
		}
		select {
		case <-time.After((1 << attempt) * 50 * time.Millisecond):
		case <-ctx.Done():
			return out, ctx.Err()
		}
	}
	return api.ResolveOperationResponse{}, fmt.Errorf("operation remains unverified: %v", err)
}

func restoreReceipt(req api.ResolveOperationRequest, out api.ResolveOperationResponse, path string, response any) error {
	got := out.Receipt
	if got.WorkerOperation != req.Operation {
		return domain.ErrStaleVersion
	}
	if got.State == domain.OpNotCommitted && got.ResourceID == "" {
		switch got.Kind {
		case domain.OpMailboxClaim, domain.OpNetworkClaim, domain.OpControlClaim, domain.OpHeartbeat:
			return &transportFailure{recoverable: true, cause: errors.New("original operation sealed without a commit")}
		}
		return errors.New("original operation sealed without a commit")
	}
	id := got.ResourceID
	if got.State != domain.OpCommitted || id == "" {
		return domain.ErrInvalidState
	}
	switch dst := response.(type) {
	case *api.ClaimResponse:
		if got.Kind != domain.OpMailboxClaim || out.Mailbox == nil || out.Mailbox.ID != id || out.Mailbox.WorkerInstanceID != req.WorkerInstanceID || out.Mailbox.FencingToken != req.FencingToken {
			return domain.ErrStaleVersion
		}
		dst.Item = out.Mailbox
	case *api.ControlClaimResponse:
		if got.Kind != domain.OpControlClaim || out.Command == nil || out.Command.ID != id || out.Command.WorkerInstanceID != req.WorkerInstanceID || out.Command.Generation != req.Generation {
			return domain.ErrStaleVersion
		}
		dst.Command = out.Command
	case *api.NetworkWorkPullResponse:
		if got.Kind != domain.OpNetworkClaim || out.Network == nil || out.Network.Work.ID != id || out.Network.Work.WorkerInstanceID != req.WorkerInstanceID || out.Network.Work.Generation != req.Generation {
			return domain.ErrStaleVersion
		}
		dst.Work = out.Network
	case *api.BeginAttemptResponse:
		if got.Kind != domain.OpBegin || out.Begin == nil || out.Begin.Turn.RunAttempt.ID != id || out.Begin.Turn.RunAttempt.WorkerInstanceID != req.WorkerInstanceID || out.Begin.Turn.RunAttempt.FencingToken != req.FencingToken || out.Begin.Turn.Task.ID != out.Begin.MailboxItem.TaskID || path != replacePath(api.MailboxBeginAttemptPath, "{item-id}", out.Begin.MailboxItem.ID) {
			return domain.ErrStaleVersion
		}
		*dst = *out.Begin
	case **domain.AgentSession:
		if got.Kind != domain.OpFinish || out.Session == nil || path != replacePath(api.RunFinishPath, "{run-id}", id) {
			return domain.ErrStaleVersion
		}
		*dst = out.Session
	case nil:
		if !strings.HasSuffix(path[:strings.LastIndexByte(path, '/')], "/"+url.PathEscape(id)) {
			return domain.ErrStaleVersion
		}
	default:
		return domain.ErrInvalidState
	}
	return nil
}
