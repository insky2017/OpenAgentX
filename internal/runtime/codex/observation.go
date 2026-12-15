package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"openagentx/internal/domain"
)

// ThreadObservation carries only metadata for the configured managed thread.
// EffortPresent distinguishes an explicit provider null (use the default) from
// a notification that did not contain a reasoning preference.
type ThreadObservation struct {
	ThreadID, TurnID, Method, Model, Effort string
	Busy, Waiting, EffortPresent            bool
}

type threadWatch struct {
	stop             func()
	client           *RPCClient
	status           string
	waiting          bool
	foreground       string
	owned            map[string]bool
	listener         func(ThreadObservation)
	admissionChanged func()
}

func (a *Adapter) SetThreadObserver(listener func(ThreadObservation)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.observation.listener = listener
}

func (a *Adapter) SetAdmissionListener(listener func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.observation.admissionChanged = listener
}

func (a *Adapter) RuntimeAdmission() domain.RuntimeAdmission {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unresolved || a.state.InitialStartPending || a.state.InitialThreadID != "" {
		return domain.RuntimeUnresolved
	}
	if a.active != nil || a.starting || a.observation.status == "active" {
		return domain.RuntimeBusy
	}
	return ""
}

func (a *Adapter) ClaimReady() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.unresolved || a.state.InitialStartPending || a.state.InitialThreadID != "" {
		return false
	}
	if a.joinedID == "" {
		return true
	}
	if a.client == nil || a.client != a.observation.client {
		return false
	}
	select {
	case <-a.client.Done():
		return false
	default:
		return a.observation.status == "idle"
	}
}

// CheckClaimReady rechecks a possibly long-lived work claim against the
// provider before the Worker asks the daemon to begin a durable Run.
func (a *Adapter) CheckClaimReady(ctx context.Context) bool {
	a.mu.Lock()
	threadID, client := a.joinedID, a.client
	bootstrapPending := a.state.InitialStartPending || a.state.InitialThreadID != ""
	a.mu.Unlock()
	if bootstrapPending {
		return false
	}
	if threadID == "" {
		return true
	}
	if !a.ClaimReady() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	status, err := joinedStatus(ctx, client, threadID)
	return err == nil && status == "idle" && a.ClaimReady()
}

func joinedStatus(ctx context.Context, client *RPCClient, threadID string) (string, error) {
	var response threadResponse
	if err := client.Call(ctx, "thread/read", map[string]any{"threadId": threadID, "includeTurns": false}, &response); err != nil {
		return "", err
	}
	if response.Thread.ID != threadID {
		return "", errors.New("Codex status returned a different thread")
	}
	return liveStatus(response)
}

func liveStatus(response threadResponse) (string, error) {
	status := response.Thread.Status.Type
	if status != "idle" && status != "active" {
		return "", fmt.Errorf("Codex thread is not ready (%q)", status)
	}
	return status, nil
}

func (a *Adapter) observeJoinedLocked(ctx context.Context, started *threadResponse) error {
	client, threadID := a.client, a.joinedID
	if a.observation.client == client {
		return nil
	}
	events, unsubscribe := client.subscribe(func(m RPCMessage) bool {
		switch m.Method {
		case "thread/status/changed", "thread/settings/updated", "turn/started", "turn/completed":
			return len(m.ID) == 0
		}
		return false
	})
	client.enableSettingsTracking()
	var joined threadResponse
	if started != nil {
		joined = *started
	} else if err := client.Call(ctx, "thread/resume", map[string]any{"threadId": threadID, "excludeTurns": true}, &joined); err != nil {
		unsubscribe()
		return err
	}
	if joined.Thread.ID != threadID {
		unsubscribe()
		return errors.New("Codex subscription returned a different thread")
	}
	status, err := liveStatus(joined)
	if err != nil {
		unsubscribe()
		return err
	}
	a.observation.client, a.observation.status, a.observation.foreground = client, status, ""
	client.settingsFor(threadID, &joined)
	if a.state.ThreadID == "" {
		a.state.ThreadID = threadID
	}
	a.observation.waiting = waitingOnUser(joined.Thread.Status.Flags)
	a.observation.stop = unsubscribe
	a.observation.owned = make(map[string]bool)
	if changed := a.observation.admissionChanged; changed != nil {
		changed()
	}
	go a.watchJoined(client, threadID, status, a.observation.waiting, events, unsubscribe)
	return nil
}

func (a *Adapter) watchJoined(client *RPCClient, threadID, status string, waiting bool, events <-chan RPCMessage, unsubscribe func()) {
	defer unsubscribe()
	a.emitObservation(client, ThreadObservation{Method: "thread/status/changed", ThreadID: threadID, Busy: status == "active", Waiting: waiting})
	for event := range events {
		var p struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID string `json:"id"`
			} `json:"turn"`
			Status struct {
				Type  string   `json:"type"`
				Flags []string `json:"activeFlags"`
			} `json:"status"`
			Settings struct {
				Model  string          `json:"model"`
				Effort json.RawMessage `json:"effort"`
			} `json:"threadSettings"`
		}
		if json.Unmarshal(event.Params, &p) != nil || p.ThreadID != threadID {
			continue
		}
		out := ThreadObservation{ThreadID: threadID, TurnID: p.Turn.ID, Method: event.Method}
		a.mu.Lock()
		w := &a.observation
		if w.client != client || a.client != client || a.joinedID != threadID {
			a.mu.Unlock()
			return
		}
		prior := w.status
		send := true
		switch event.Method {
		case "thread/status/changed":
			w.status = p.Status.Type
			w.waiting = waitingOnUser(p.Status.Flags)
			if a.active != nil && a.active.turnID != "" && w.foreground == "" {
				send = false
			}
			if w.status != "active" {
				w.foreground = ""
			}
			if w.status != "active" && w.status != "idle" {
				out.Method = "thread/disconnected"
			}
		case "turn/started", "turn/completed":
			if p.Turn.ID == "" || w.owned[p.Turn.ID] {
				send = false
				if event.Method == "turn/completed" {
					delete(w.owned, p.Turn.ID)
				}
			} else if event.Method == "turn/started" {
				w.foreground = p.Turn.ID
				w.status = "active"
			} else if w.foreground == p.Turn.ID {
				w.foreground = ""
			}
		case "thread/settings/updated":
			if event.workerSettings {
				send = false
			}
			out.Model = p.Settings.Model
			out.EffortPresent = len(p.Settings.Effort) > 0
			if out.EffortPresent && json.Unmarshal(p.Settings.Effort, &out.Effort) != nil {
				send = false
			}
			if out.Model == "" {
				send = false
			}
		}
		out.Busy = w.status == "active"
		out.Waiting = w.waiting
		if changed := w.admissionChanged; changed != nil && w.status != prior {
			changed()
		}
		a.mu.Unlock()
		if send {
			a.emitObservation(client, out)
		}
	}
	a.mu.Lock()
	if a.observation.client != client || a.joinedID != threadID {
		a.mu.Unlock()
		return
	}
	a.observation.status = ""
	a.observation.foreground = ""
	if changed := a.observation.admissionChanged; changed != nil {
		changed()
	}
	a.mu.Unlock()
	a.emitObservation(client, ThreadObservation{ThreadID: threadID, Method: "thread/disconnected"})
}

// A slow observer from a disconnected client must finish before the next
// generation publishes its initial status. Never hold the adapter or RPC lock
// while invoking application code.
func (a *Adapter) emitObservation(client *RPCClient, event ThreadObservation) {
	a.observerDelivery.Lock()
	defer a.observerDelivery.Unlock()
	a.mu.Lock()
	active := a.observation.client == client && a.joinedID == event.ThreadID
	listener := a.observation.listener
	a.mu.Unlock()
	if active && listener != nil {
		listener(event)
	}
}

func waitingOnUser(flags []string) bool {
	return slices.Contains(flags, "waitingOnApproval") || slices.Contains(flags, "waitingOnUserInput")
}
