package workercli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"openagentx/internal/client/console"
	"openagentx/internal/domain"
	"openagentx/internal/runtime/codex"
	"openagentx/internal/worker"
)

// The spinner combines independent foreground and background work. A model
// preference notification uses the same versioned control API as the Web UI.
func observeNativeViews(ctx context.Context, cfg *worker.ProcessConfig, backends []worker.RuntimeBackend, display func(bool)) func(bool) {
	var mu sync.Mutex
	active := make(map[string]bool)
	setActive := func(key string, running bool) {
		mu.Lock()
		defer mu.Unlock()
		if running {
			active[key] = true
		} else {
			delete(active, key)
		}
		display(len(active) != 0)
	}
	for _, backend := range backends {
		adapter, ok := backend.Adapter.(*codex.Adapter)
		if !ok {
			continue
		}
		key := backend.ID
		var settings chan codex.ThreadObservation
		if cfg.Transport == domain.WorkerTransportUnix {
			settings = make(chan codex.ThreadObservation, 1)
			go persistThreadSettings(ctx, cfg.UnixSocket, cfg.AgentID, key, adapter, settings)
		}
		adapter.SetThreadObserver(func(e codex.ThreadObservation) {
			if e.Method != "thread/settings/updated" {
				setActive(key, e.Busy && !e.Waiting)
				return
			}
			if settings != nil {
				// Only the latest provider snapshot is needed when the control
				// API is slow; no network I/O may delay turn admission.
				select {
				case <-settings:
				default:
				}
				select {
				case settings <- e:
				case <-ctx.Done():
				}
			}
		})
	}
	return func(running bool) { setActive("", running) }
}

func persistThreadSettings(ctx context.Context, socket, agentID, backendID string, adapter *codex.Adapter, updates <-chan codex.ThreadObservation) {
	var client *console.Client
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-updates:
			if !ok {
				return
			}
			if event.ThreadID != adapter.ThreadID() || event.Model == "" {
				continue
			}
			var err error
			if client == nil {
				client, err = console.NewUnixClient(socket)
				if err == nil {
					bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
					_, err = console.LocalSession(bounded, client)
					cancel()
				}
			}
			if err == nil {
				err = syncModelPreference(ctx, client, agentID, backendID, adapter.ThreadID, event)
			}
			if err != nil && ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "同步 %s 的原生模型设置失败，未自动重发。\n", agentID)
				client = nil
			}
		}
	}
}

type modelSettingsClient interface {
	GetAgentModelSettings(context.Context, string, string) (domain.AgentModelSettings, error)
	SetAgentModelSettings(context.Context, string, domain.AgentModelSettingsUpdate) (domain.AgentModelSettings, error)
}

// Client deadlines are independent of the Worker supervisor and of each
// other. A lost PUT response can only trigger GETs, never a second PUT.
func syncModelPreference(ctx context.Context, c modelSettingsClient, agent, backend string, thread func() string, event codex.ThreadObservation) error {
	read := func() (domain.AgentModelSettings, error) {
		bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return c.GetAgentModelSettings(bounded, agent, backend)
	}
	current, err := read()
	if err != nil {
		return err
	}
	effort := current.Effort
	if event.EffortPresent {
		effort = event.Effort
	}
	if current.Model == event.Model && current.Effort == effort || event.ThreadID == "" || thread() != event.ThreadID {
		return nil
	}
	want := domain.AgentModelSettingsUpdate{BackendID: backend, Model: event.Model, Effort: effort, ExpectedVersion: current.Version, ExpectedThreadID: event.ThreadID}
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	_, err = c.SetAgentModelSettings(bounded, agent, want)
	cancel()
	if err == nil || ctx.Err() != nil {
		return err
	}
	var apiErr *console.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode < 500 {
		return err
	}
	for attempt := 0; attempt < 2 && thread() == event.ThreadID; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
		got, e := read()
		if e != nil {
			continue
		}
		if got.AgentID == agent && got.BackendID == backend && got.Version == want.ExpectedVersion+1 && got.Model == want.Model && got.Effort == want.Effort && thread() == event.ThreadID {
			slog.Info("model_settings_reconciled", "agent", agent, "version", got.Version)
			return nil
		}
		if got.Version > current.Version {
			break
		} // another change wins
	}
	return err
}
