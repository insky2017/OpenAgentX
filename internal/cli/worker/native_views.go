package workercli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	var versioned *bool
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-updates:
			if event.ThreadID != adapter.ThreadID() || event.Model == "" {
				continue
			}
			bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
			var err error
			if client == nil {
				client, err = console.NewUnixClient(socket)
				if err == nil {
					_, err = console.LocalSession(bounded, client)
				}
			}
			if err == nil {
				var current domain.AgentModelSettings
				current, err = client.GetAgentModelSettings(bounded, agentID, backendID)
				if err == nil {
					effort := current.Effort
					if event.EffortPresent {
						effort = event.Effort
					}
					if (current.Model != event.Model || current.Effort != effort) && adapter.ThreadID() == event.ThreadID {
						if versioned == nil {
							_, e := client.ReadAgentSession(bounded, agentID, backendID)
							var apiErr *console.APIError
							hasSession := e == nil
							if e != nil && !(errors.As(e, &apiErr) && apiErr.StatusCode == http.StatusNotFound) {
								err = e
							} else {
								versioned = &hasSession
							}
						}
						if err == nil {
							update := domain.AgentModelSettingsUpdate{BackendID: backendID, Model: event.Model, Effort: effort, ExpectedVersion: current.Version}
							if *versioned {
								update.ExpectedThreadID = event.ThreadID
							}
							_, err = client.SetAgentModelSettings(bounded, agentID, update)
						}
					}
				}
			}
			cancel()
			if err != nil {
				fmt.Fprintf(os.Stderr, "同步 %s 的原生模型设置失败：%v\n", agentID, err)
				client = nil
				versioned = nil
			}
		}
	}
}
