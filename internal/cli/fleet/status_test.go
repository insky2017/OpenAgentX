package fleet

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	openapi "openagentx/internal/api"
	consoleapi "openagentx/internal/api/console"
	"openagentx/internal/credentialstore"
	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
)

func TestStatusGuidancePreservesSelectedProfileAndIdentity(t *testing.T) {
	socket := localprofile.ResolvedPath{Path: "/home/user/.openagentx/run/openagentx.sock", Source: localprofile.SourceUserHome}
	credentials := localprofile.ResolvedPath{Path: "/home/user/.openagentx/credentials.json", Source: localprofile.SourceUserHome}
	const command = "openagentx agent resume 'quote-service' --no-open"
	const customSocket = "/selected/control 'selected'.sock"
	for _, tc := range []struct {
		name        string
		socket      localprofile.ResolvedPath
		credentials localprofile.ResolvedPath
		want        string
	}{
		{"default-local-owner", socket, credentials, command},
		{"explicit-default-socket", localprofile.ResolvedPath{Path: socket.Path, Source: localprofile.SourceExplicit}, credentials, command + " --socket '" + socket.Path + "'"},
		{"custom-socket", localprofile.ResolvedPath{Path: customSocket, Source: localprofile.SourceExplicit}, credentials, command + " --socket '/selected/control '\"'\"'selected'\"'\"'.sock'"},
		{"environment-socket", localprofile.ResolvedPath{Path: customSocket, Source: localprofile.SourceResourceEnv}, credentials, command + " --socket '/selected/control '\"'\"'selected'\"'\"'.sock'"},
		{"environment-home", localprofile.ResolvedPath{Path: customSocket, Source: localprofile.SourceHomeEnv}, credentials, command + " --socket '/selected/control '\"'\"'selected'\"'\"'.sock'"},
		{"explicit-default-credentials", socket, localprofile.ResolvedPath{Path: credentials.Path, Source: localprofile.SourceExplicit}, command + " --credentials '" + credentials.Path + "'"},
		{"environment-credentials", socket, localprofile.ResolvedPath{Path: credentials.Path, Source: localprofile.SourceResourceEnv}, command + " --credentials '" + credentials.Path + "'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := statusCommandWithProfile(command, tc.socket, tc.credentials); got != tc.want {
				t.Fatalf("guidance=%q want=%q", got, tc.want)
			}
		})
	}
}

func TestTopStatusWorkerGuidanceAndExpiryOverUnixSocket(t *testing.T) {
	for _, tc := range []struct {
		name        string
		remaining   time.Duration
		empty       bool
		serviceFail bool
	}{
		{"mixed-near-expiry", 72*time.Hour - time.Second, false, false},
		{"mixed-at-72h", 72 * time.Hour, false, false},
		{"empty-long-validity", 73 * time.Hour, true, false},
		{"service-unknown-control-reachable", time.Second, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := os.MkdirTemp("", "oax-status-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(root)
			socket := filepath.Join(root, "control 'selected'.sock")
			credentials := filepath.Join(root, "credentials 'selected'.json")
			now := time.Now().UTC().Truncate(time.Second)
			credential := credentialstore.Credential{SocketPath: socket, InstallationID: "install-1", Username: "owner", TokenID: "token-1", Token: base64.RawURLEncoding.EncodeToString([]byte("private-fixture-token-material-1234567890")), AbsoluteExpires: now.Add(tc.remaining)}
			store, err := credentialstore.New(credentials, credentialstore.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Save(credential); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(credentials)
			if err != nil {
				t.Fatal(err)
			}
			var agents []domain.ConsoleAgentOption
			if !tc.empty {
				for _, item := range []struct {
					id     string
					status domain.WorkerStatus
					action string
				}{
					{"a-online", domain.WorkerStatusOnline, ""},
					{"b-starting", domain.WorkerStatusBootstrapping, "openagentx agent resume b-starting"},
					{"c-degraded", domain.WorkerStatusDegraded, "openagentx agent resume c-degraded"},
					{"d-draining", domain.WorkerStatusDraining, "openagentx agent resume d-draining"},
					{"e-offline", domain.WorkerStatusOffline, "openagentx agent resume e-offline"},
					{"f-legacy", domain.WorkerStatusOffline, ""},
					{"g-untrusted", domain.WorkerStatusOffline, "openagentx agent resume g-untrusted; private-command"},
				} {
					agents = append(agents, domain.ConsoleAgentOption{AgentID: item.id, DisplayName: item.id, OrganizationID: "org-1", Generation: 1, WorkerStatus: item.status, NextAction: item.action})
				}
			}
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			requests := make(map[string]int)
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests[r.Method+" "+r.URL.Path]++
				mu.Unlock()
				if r.Method != http.MethodGet {
					t.Errorf("unexpected mutation %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if r.URL.Path == openapi.CLIInstallationProbePath {
					json.NewEncoder(w).Encode(openapi.CLIInstallationResponse{InstallationID: credential.InstallationID})
					return
				}
				if r.Header.Get("Authorization") != "Bearer "+credential.Token {
					t.Error("unexpected credential")
				}
				switch r.URL.Path {
				case openapi.CLIAuthSessionPath:
					session := ownerConsole(now).session
					session.AbsoluteExpiresAt = credential.AbsoluteExpires
					json.NewEncoder(w).Encode(session)
				case consoleapi.AgentsPath:
					json.NewEncoder(w).Encode(consoleapi.AgentOptionsPage{Agents: agents})
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})}
			go server.Serve(listener)
			defer server.Close()
			var out, stderr, combined bytes.Buffer
			deps := DefaultDependencies()
			deps.Out, deps.Err = io.MultiWriter(&out, &combined), io.MultiWriter(&stderr, &combined)
			deps.Now = func() time.Time { return now }
			deps.RunSystemctl = func(context.Context, ...string) (string, error) {
				if tc.serviceFail {
					return "private-systemctl-error", errors.New("private-service-error")
				}
				return "active", nil
			}
			if code := ExecuteStatus([]string{"--socket", socket, "--credentials", credentials}, deps); code != 0 {
				t.Fatalf("code=%d output=%s", code, combined.String())
			}
			text := out.String()
			if warning := strings.Contains(text, "将在 72 小时内到期"); warning != (tc.remaining < 72*time.Hour) {
				t.Fatalf("expiry boundary: %s", text)
			}
			if tc.remaining < 72*time.Hour && !strings.Contains(text, loginCommand(socket, credentials)) {
				t.Fatalf("missing explicit login with selected profile: %s", text)
			}
			if tc.empty {
				if !strings.Contains(text, "登记 Agent 0 个  在线 0  启动中 0  降级 0  排空中 0  离线 0") {
					t.Fatalf("empty summary: %s", text)
				}
			} else {
				if !strings.Contains(text, "登记 Agent 7 个  在线 1  启动中 1  降级 1  排空中 1  离线 3") || strings.Contains(text, "a-online") {
					t.Fatalf("mixed summary: %s", text)
				}
				for _, id := range []string{"b-starting", "c-degraded", "d-draining", "f-legacy", "g-untrusted"} {
					want := commandWithProfile("openagentx agent status "+quoteLoginPath(id), socket, credentials)
					if !strings.Contains(text, want) {
						t.Fatalf("missing read-only diagnostic %q: %s", want, text)
					}
				}
				resume := commandWithProfile("openagentx agent resume 'e-offline' --no-open", socket, credentials)
				if !strings.Contains(text, resume) || strings.Count(text, "openagentx agent resume") != 1 {
					t.Fatalf("unsafe or missing resume suggestion: %s", text)
				}
				for _, want := range []string{"b-starting  启动中  请等待启动完成", "c-degraded  降级  查看该 Agent 状态", "d-draining  排空中  待当前工作结束后复查"} {
					if !strings.Contains(text, want) {
						t.Fatalf("missing state-specific guidance %q: %s", want, text)
					}
				}
			}
			if strings.Contains(combined.String(), "private-") || strings.Contains(text, credential.Token) {
				t.Fatalf("private output leaked: %s", combined.String())
			}
			if tc.serviceFail {
				if !strings.Contains(text, "本机用户服务 openagentx.service  未知（无法读取服务状态）") || strings.Count(text, "本机用户服务") != 1 {
					t.Fatalf("service failure should retain one diagnostic line: %s", text)
				}
			}
			if stderr.Len() != 0 {
				t.Fatalf("unexpected stderr: %s", stderr.String())
			}
			after, err := os.ReadFile(credentials)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("status changed credential: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			wantRequests := map[string]int{"GET " + openapi.CLIInstallationProbePath: 2, "GET " + openapi.CLIAuthSessionPath: 1, "GET " + consoleapi.AgentsPath: 1}
			if !reflect.DeepEqual(requests, wantRequests) {
				t.Fatalf("unexpected requests or replay: got=%v want=%v", requests, wantRequests)
			}
		})
	}
}
