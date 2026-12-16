package codex

import (
	"context"
	"errors"
	"time"
)

func (a *Adapter) waitAdmissionLocked(ctx context.Context) error {
	a.mu.Unlock()
	timer := time.NewTimer(time.Second)
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	timer.Stop()
	a.mu.Lock()
	if a.closed {
		return errors.New("Codex adapter closed during admission")
	}
	return ctx.Err()
}

// The server serializes starting this exact queued submission against any
// active or pending native turn. turn/start has no such precondition.
func (a *Adapter) startQueuedLocked(ctx context.Context, stream *queuedTurnEvents, frozen frozenSettings) (string, error) {
	tid, runID, prompt := stream.threadID, stream.clientID, stream.prompt
	client := a.client
	current := client.settingsFor(tid, nil)
	if err := frozen.compatible(current); err != nil {
		return "", err
	}
	if !frozen.matchesModel(current) {
		settings := map[string]any{"threadId": tid, "model": frozen.model}
		if frozen.effort != "" {
			settings["effort"] = frozen.effort
		}
		client.mu.Lock()
		client.workerSettingThread, client.workerSetting = tid, frozen
		client.mu.Unlock()
		if err := a.callUnlocked(ctx, "thread/settings/update", settings, nil); err != nil {
			return "", err
		}
		// A successful RPC can precede its settings/updated notification. Wait
		// for that authoritative snapshot before publishing runnable input.
		confirm, cancel := context.WithTimeout(ctx, 3*time.Second)
		a.mu.Unlock()
		err := client.awaitModel(confirm, tid, frozen)
		cancel()
		a.mu.Lock()
		if err != nil {
			return "", err
		}
		if a.client != client || a.closed {
			return "", errors.New("Codex disconnected before confirming settings")
		}

	}
	if err := frozen.compatible(client.settingsFor(tid, nil)); err != nil {
		return "", err
	}
	var add struct {
		Submission struct {
			ID       string          `json:"id"`
			ClientID string          `json:"clientUserMessageId"`
			Input    []providerInput `json:"input"`
		} `json:"queuedSubmission"`
	}
	input := []providerInput{{Type: "text", Text: prompt}}
	addCtx, cancelAdd := context.WithTimeout(ctx, 10*time.Second)
	err := a.callUnlocked(addCtx, "thread/queue/add", map[string]any{"threadId": tid, "input": input, "clientUserMessageId": runID}, &add)
	cancelAdd()
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return a.confirmConsumedLocked(ctx, client, stream)
	}
	if err != nil {
		return "", err
	}
	s := add.Submission
	if s.ID == "" || s.ClientID != runID || len(s.Input) != 1 || s.Input[0] != input[0] {
		return "", errors.New("Codex queued submission did not match the frozen input")
	}
	params := map[string]any{"threadId": tid, "queuedSubmissionId": s.ID}
	for {
		current = client.settingsFor(tid, nil)
		if err := frozen.compatible(current); err != nil || !frozen.matchesModel(current) {
			cleanup, done := context.WithTimeout(context.Background(), 2*time.Second)
			_ = client.Call(cleanup, "thread/queue/delete", params, nil)
			done()
			return "", errors.New("Codex thread settings changed before queued dispatch")
		}
		var start struct {
			Turn providerTurn `json:"turn"`
		}
		// An RPC deadline only limits the call, not execution on the host.
		rpcCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := a.callUnlocked(rpcCtx, "thread/queue/start", params, &start)
		cancel()
		if err == nil {
			if start.Turn.ID == "" {
				return "", errors.New("Codex queue/start omitted turn identity")
			}
			a.rememberOwnedLocked(client, tid, start.Turn.ID)
			return start.Turn.ID, nil
		}
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return a.confirmConsumedLocked(ctx, client, stream)
		}
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32600 {
			return "", err
		}
		if rpcErr.Message == "queued submission not found: "+s.ID {
			// An empty idle queue commonly auto-starts on add. A missing item
			// alone also means deletion. Require the first user message of a
			// distinct observed new turn, with this Run's exact ID and content.
			return a.confirmConsumedLocked(ctx, client, stream)
		}
		if rpcErr.Message != "thread already has an active or pending turn" {
			return "", err
		}
		select {
		case id := <-stream.identified:
			a.rememberOwnedLocked(client, tid, id)
			return id, nil
		default:
		}
		// Busy is an explicit no-dispatch decision. Only retry the same queue
		// ID. Lost responses and removed submissions are never resubmitted.
		if err = a.waitAdmissionLocked(ctx); err != nil || a.client != client {
			// Withdraw only our never-started queue item, even on cancellation.
			cleanupCtx, done := context.WithTimeout(context.Background(), 2*time.Second)
			_ = client.Call(cleanupCtx, "thread/queue/delete", params, nil)
			done()
			if err == nil {
				err = errors.New("Codex host changed before queued dispatch")
			}
			return "", err
		}
	}
}

// Keep admission reserved but never hold the adapter lock while waiting for
// Codex to acknowledge the input. A live, pre-input turn (notably autoCompact)
// can legitimately outlast an RPC. Only the exact first input is proof. No
// queue mutation, interrupt or retry is safe while ownership is unknown.
func (a *Adapter) confirmConsumedLocked(ctx context.Context, client *RPCClient, stream *queuedTurnEvents) (string, error) {
	h := a.active
	a.mu.Unlock()
	id, err := h.waitForInput(ctx, stream)
	a.mu.Lock()
	if err != nil {
		return "", err
	}
	if a.closed || a.client != client || a.active != h {
		return "", errors.New("Codex host changed during input confirmation")
	}
	a.rememberOwnedLocked(client, stream.threadID, id)
	return id, nil
}

func (h *turnHandle) waitForInput(ctx context.Context, stream *queuedTurnEvents) (string, error) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	var misses int
	var last string
	report := func(stage string) {
		if last != stage {
			last = stage
			h.admissionReported = true
			h.reportAdmission(stage)
		}
	}
	for {
		select {
		case id := <-stream.identified:
			return id, nil
		case stage := <-stream.progress:
			report(stage)
		case <-ctx.Done():
			return "", ctx.Err()
		case <-h.client.Done():
			return "", h.client.Err()
		case <-tick.C:
			probe, cancel := context.WithTimeout(ctx, 3*time.Second)
			status, err := joinedStatus(probe, h.client, stream.threadID)
			cancel()
			// match runs under the RPC reader mutex. An acknowledgement may
			// have arrived during the probe, including on a now idle thread.
			h.client.mu.Lock()
			pending, confirmed := stream.candidate != "", stream.proven
			h.client.mu.Unlock()
			if confirmed != "" {
				return confirmed, nil
			}
			if err == nil && status == "active" && pending {
				misses = 0
				if last == "" {
					report("confirming_input")
				}
				continue
			}
			misses++
			if misses >= 3 {
				return "", errors.New("Codex did not confirm the initial input and no active candidate could be verified")
			}
			report("checking_result")
		}
	}
}

func (a *Adapter) rememberOwnedLocked(client *RPCClient, tid, turnID string) {
	if a.observation.client == client && a.joinedID == tid {
		a.observation.owned[turnID] = true
		if a.observation.foreground == turnID {
			a.observation.foreground = ""
		}
	}
}
