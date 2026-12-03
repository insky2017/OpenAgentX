package nativeterminal

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	"openagentx/internal/api"
	consoleapi "openagentx/internal/api/console"
	"openagentx/internal/domain"
	"openagentx/internal/worker"
)

// Real Unix HTTP + secure configuration + lock boundaries. The control-plane
// responses are fixtures; this is not real Codex or end-to-end model evidence.
func TestOpenRequiresAuthoritativeSessionBeforeExposingRuntime(t *testing.T) {
	for _, scenario := range []string{"missing-session-route", "empty-session", "wrong-agent", "wrong-backend", "pending-handoff", "stale-runtime", "uncertain-runtime", "missing-control-scope"} {
		t.Run(scenario, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "oax-native-test-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			socket := filepath.Join(dir, "control.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			current := domain.AgentSession{AgentID: "agent", BackendID: "codex", ThreadID: "thread", Version: 1}
			expected := ""
			switch scenario {
			case "missing-session-route":
				expected = "404"
			case "empty-session":
				current.ThreadID = ""
				expected = "首项任务"
			case "wrong-agent":
				current.AgentID = "other"
				expected = "无效的 Agent 会话"
			case "wrong-backend":
				current.BackendID = "other"
				expected = "无效的 Agent 会话"
			case "pending-handoff":
				current.PendingTaskID = "handoff"
				expected = "正在交接"
			case "stale-runtime":
				current.ThreadID = "new-thread"
				expected = "recover"
			case "uncertain-runtime":
				expected = "recover"
			case "missing-control-scope":
				expected = "console.control"
			}
			writes := 0
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes++
					http.Error(w, "unexpected mutation", 500)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				var response any
				switch r.URL.Path {
				case api.CLIInstallationProbePath:
					response = api.CLIInstallationResponse{InstallationID: "installation", AuthKinds: []string{api.AuthKindLocalPeer}}
				case api.CLIAuthSessionPath:
					scopes := []string{"console.read", "console.control"}
					if scenario == "missing-control-scope" {
						scopes = scopes[:1]
					}
					response = api.CLISessionResponse{AuthKind: api.AuthKindLocalPeer, InstallationID: "installation", Principal: api.CLIPrincipal{PrincipalID: "owner", UserID: "owner", Username: "owner", Roles: []string{"owner"}, Scopes: scopes}}
				case consoleapi.AgentsPath:
					response = consoleapi.AgentOptionsPage{Agents: []domain.ConsoleAgentOption{{AgentID: "agent", OrganizationID: "org", DisplayName: "Agent", WorkerStatus: domain.WorkerStatusOnline, Generation: 1}}}
				case "/api/console/v1/agents/agent/session":
					if scenario == "missing-session-route" {
						http.Error(w, "not found", http.StatusNotFound)
						return
					}
					response = current
				default:
					http.Error(w, "unexpected read", 500)
					return
				}
				_ = json.NewEncoder(w).Encode(response)
			})}
			go server.Serve(listener)
			defer server.Close()
			cfg := worker.ProcessConfig{Version: 1, AgentID: "agent", Transport: domain.WorkerTransportUnix, UnixSocket: socket, RuntimeBackendConfig: []worker.RuntimeBackendConfig{{BackendID: "codex", AdapterID: "codex-app-server", Options: map[string]any{"state_dir": dir, "binary": "must-not-execute"}}}}
			raw, err := yaml.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(dir, "worker.yaml")
			if err = os.WriteFile(configPath, raw, 0600); err != nil {
				t.Fatal(err)
			}
			state := engineState{ThreadID: "thread", JoinedThreadID: "thread", Endpoint: "unix://" + filepath.Join(dir, "absent-runtime.sock"), PID: os.Getpid(), State: "idle"}
			if scenario == "uncertain-runtime" {
				state.State = "uncertain"
			}
			raw, _ = json.Marshal(state)
			if err = os.WriteFile(filepath.Join(dir, "state.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			err = Open(context.Background(), Options{LocalPeer: true, AgentID: "agent", WorkerConfig: configPath, Socket: socket, Out: io.Discard, Err: io.Discard})
			if err == nil || !strings.Contains(err.Error(), expected) {
				t.Fatalf("expected %q, got %v", expected, err)
			}
			if writes != 0 {
				t.Fatal("opening native terminal issued a mutation")
			}
			if err = CheckLocalHandoffView(configPath, "agent", "codex", socket); err != nil {
				t.Fatalf("failed preflight leaked terminal publication lock: %v", err)
			}
		})
	}
}
