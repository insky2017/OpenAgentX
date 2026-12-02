package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
	"openagentx/internal/runtime/codexask"
)

type askTestClient struct {
	*testConsole
	model domain.AgentModelSettings
}

func (c *askTestClient) GetAgentModelSettings(context.Context, string, string) (domain.AgentModelSettings, error) {
	return c.model, nil
}

// Integration boundary: real registered SQLite identity and files, authenticated
// client/Runtime substitutes. This is not evidence of real model execution.
func askFixture(t *testing.T) (fleetFixture, Dependencies, askOptions, *askTestClient, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	f := newFleetFixture(t)
	now := time.Now()
	client := ownerConsole(now)
	deps, store, out, stderr := fixtureDeps(f, now, client)
	deps = withDefaults(deps)
	args := append(f.args("join"), "--id", "research", "--name", "Research", "--workspace", f.home, "--role-text", "Research only.", "--runtime", "codex")
	if code := ExecuteAgent(args, deps); code != 0 {
		t.Fatalf("join: %d %s", code, stderr)
	}
	password := filepath.Join(f.home, "password")
	if err := os.WriteFile(password, []byte("only-fixture-password-123"), 0600); err != nil {
		t.Fatal(err)
	}
	agent := agentOptions{id: "research", passwordFile: password, username: "owner", organization: "default", paths: fleetPaths{manifest: f.manifest, database: f.database, socket: f.socket, workerDir: f.workerDir, credentials: f.credentials}}
	if err := registerPreparedAgent(context.Background(), &agent, deps); err != nil {
		t.Fatal(err)
	}
	repo, err := sqlite.OpenMaintenance(context.Background(), f.database, true, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	installation, err := repo.InstallationID(context.Background())
	repo.Close()
	if err != nil {
		t.Fatal(err)
	}
	client.probe.InstallationID = installation
	client.session.InstallationID = installation
	store.credential.InstallationID = installation
	client.options = []domain.ConsoleAgentOption{{AgentID: "research", OrganizationID: "default", DisplayName: "Research", WorkerStatus: domain.WorkerStatusOffline}}
	askClient := &askTestClient{testConsole: client, model: domain.AgentModelSettings{AgentID: "research", BackendID: "codex", Model: "gpt-6-astra", Effort: "high", Version: 2}}
	deps.NewConsole = func(string) (consoleClient, error) { return askClient, nil }
	paths := agent.paths
	paths.localPeer = true
	out.Reset()
	stderr.Reset()
	return f, deps, askOptions{paths: paths, target: "research", question: "private test question", timeout: time.Minute}, askClient, out, stderr
}

func TestAskRegisteredOfflineIdentityAndPrivateAudit(t *testing.T) {
	f, deps, o, client, out, _ := askFixture(t)
	// Legacy entries have no identity_file, and an empty environment is valid.
	raw, err := os.ReadFile(f.manifest)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.Contains(line, "identity_file:") {
			lines = append(lines, line)
		}
	}
	if err = os.WriteFile(f.manifest, []byte(strings.Join(lines, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(f.workerDir, "research.env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	o.from = "research"
	o.json = true
	invoked := 0
	run := func(ctx context.Context, opt codexask.Options, q string) (string, error) {
		invoked++
		if opt.Workspace != f.home || opt.Role != "Research only.\n" || opt.Model != "gpt-6-astra" || opt.ReasoningEffort != "high" || q != o.question {
			t.Fatalf("wrong frozen inputs: %+v", opt)
		}
		return "private test answer", nil
	}
	if err = runAsk(o, deps, run); err != nil {
		t.Fatal(err)
	}
	if invoked != 1 || len(client.operations) != 0 || len(client.commands) != 0 {
		t.Fatal("ask touched Worker lifecycle")
	}
	var result map[string]string
	if err = json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["target"] != "research" || result["answer"] != "private test answer" || result["request_id"] == "" {
		t.Fatalf("result: %s", out)
	}
	path := filepath.Join(f.database+".ask-audit", result["request_id"]+".jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private test") || strings.Contains(string(data), "opaque-test-token") {
		t.Fatal("audit leaked contents")
	}
	records := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(records) != 3 {
		t.Fatalf("audit count %d", len(records))
	}
	var final askAuditRecord
	if err = json.Unmarshal([]byte(records[len(records)-1]), &final); err != nil {
		t.Fatal(err)
	}
	if final.State != "succeeded" || final.PrincipalID != "human-owner" || final.Source != "research" || final.SourceKind != "declared" || final.RoleSHA256 == "" || final.WorkerSHA256 == "" {
		t.Fatalf("audit: %+v", final)
	}
	info, _ := os.Stat(path)
	dir, _ := os.Stat(filepath.Dir(path))
	if info.Mode().Perm() != 0600 || dir.Mode().Perm() != 0700 {
		t.Fatal("audit is not private")
	}
}

func TestAskFailsClosedBeforeRuntime(t *testing.T) {
	for _, kind := range []string{"unauthorized", "installation", "unknown-source", "model-identity", "workdir", "empty-role", "unsafe-audit", "runtime", "empty-final", "timeout"} {
		t.Run(kind, func(t *testing.T) {
			f, deps, o, client, out, _ := askFixture(t)
			invoked := 0
			switch kind {
			case "unauthorized":
				client.session.Principal.Roles = []string{"viewer"}
				o.paths.database = "/does-not-exist"
				o.question = "@/does-not-exist"
			case "installation":
				client.session.InstallationID = "different"
				client.probe.InstallationID = "different"
			case "unknown-source":
				o.from = "unknown"
			case "model-identity":
				client.model.AgentID = "another"
			case "workdir":
				p := filepath.Join(f.workerDir, "research.yaml")
				b, _ := os.ReadFile(p)
				os.WriteFile(p, bytes.ReplaceAll(b, []byte("working_dir: "+f.home), []byte("working_dir: /tmp")), 0600)
			case "empty-role":
				os.WriteFile(filepath.Join(f.workerDir, "identities", "research.md"), nil, 0600)
			case "unsafe-audit":
				if err := os.Symlink(t.TempDir(), f.database+".ask-audit"); err != nil {
					t.Fatal(err)
				}
			}
			err := runAsk(o, deps, func(ctx context.Context, _ codexask.Options, _ string) (string, error) {
				invoked++
				switch kind {
				case "runtime":
					return "", errors.New("failed")
				case "empty-final":
					return " ", nil
				case "timeout":
					return "", context.DeadlineExceeded
				}
				return "must not succeed", nil
			})
			if err == nil || out.Len() != 0 {
				t.Fatalf("err=%v stdout=%q", err, out)
			}
			if kind != "runtime" && kind != "empty-final" && kind != "timeout" && invoked != 0 {
				t.Fatal("executed on rejected inputs")
			}
			if kind == "unauthorized" && !strings.Contains(err.Error(), "local owner identity") {
				t.Fatalf("read local state before auth: %v", err)
			}
		})
	}
}

func TestAskInputAndOptionContract(t *testing.T) {
	t.Setenv("OPENAGENTX_CREDENTIALS_PATH", "")
	os.Unsetenv("OPENAGENTX_CREDENTIALS_PATH")
	for _, args := range [][]string{{"target", "question", "--json", "--from", "source"}, {"--timeout", "2m", "target", "--json", "question"}, {"target", "-", "--json"}} {
		if _, err := parseAsk(args, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"target"}, {"target", "question", "extra"}, {"target", "question", "--typo"}, {"target", "question", "--timeout", "0"}, {"target", "question", "--credentials", "/tmp/token"}} {
		if _, err := parseAsk(args, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
	for _, input := range []string{"", " \n", strings.Repeat("x", askQuestionLimit+1), "nul\x00"} {
		if _, err := readAskQuestion(context.Background(), input, nil); err == nil {
			t.Fatal("accepted invalid question")
		}
	}
	if q, err := readAskQuestion(context.Background(), "-", strings.NewReader("line one\nline two")); err != nil || q != "line one\nline two" {
		t.Fatalf("stdin: %q %v", q, err)
	}
	path := filepath.Join(t.TempDir(), "question")
	os.WriteFile(path, []byte("file question"), 0600)
	if q, err := readAskQuestion(context.Background(), "@"+path, nil); err != nil || q != "file question" {
		t.Fatalf("file: %q %v", q, err)
	}
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readAskQuestion(context.Background(), "@"+fifo, nil); err == nil {
		t.Fatal("accepted FIFO input")
	}
	t.Setenv("OPENAGENTX_CREDENTIALS_PATH", "/tmp/explicit-credential")
	if _, err := parseAsk([]string{"target", "question"}, &bytes.Buffer{}); err == nil {
		t.Fatal("environment credentials fell back to owner")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readAskQuestion(ctx, "-", strings.NewReader("ok")); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
