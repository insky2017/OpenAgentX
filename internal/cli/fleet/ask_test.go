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

	"openagentx/internal/api"
	"openagentx/internal/domain"
	"openagentx/internal/runtime/codex"
)

func TestSharedDaemonInquiryUsesOnlyCallingThread(t *testing.T) {
	for _, name := range []string{"OPENAGENTX_AGENT_ID", "OPENAGENTX_TASK_CONTEXT", "OPENAGENTX_ACTIVE_TASK_ID"} {
		t.Setenv(name, "")
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	endpoint, err := codex.DaemonEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	o := askOptions{paths: fleetPaths{workerDir: t.TempDir()}}
	agents := []domain.ConsoleAgentOption{{AgentID: "alpha"}, {AgentID: "beta"}}
	save := func(agent, thread string) {
		dir := filepath.Join(o.paths.workerDir, "codex", agent)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(codex.SessionState{AgentID: agent, Endpoint: endpoint, ThreadID: thread, JoinedThreadID: thread, State: "running", TaskID: "task-" + agent, RunID: "run-" + agent})
		if err := os.WriteFile(filepath.Join(dir, "state.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("alpha", "thread-a")
	save("beta", "thread-b")
	t.Setenv("CODEX_THREAD_ID", "thread-b")
	if source, task, run, err := workerInquirySource(o, agents); err != nil || source != "beta" || task != "task-beta" || run != "run-beta" {
		t.Fatalf("wrong worker context %s %s %s %v", source, task, run, err)
	}
	save("alpha", "thread-b")
	if _, _, _, err := workerInquirySource(o, agents); err == nil {
		t.Fatal("accepted ambiguous thread owner")
	}
	t.Setenv("CODEX_THREAD_ID", "personal")
	if source, parent, run, err := workerInquirySource(o, agents); err != nil || source != "" || parent != "" || run != "" {
		t.Fatal("personal thread inherited a Worker")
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

func TestInquiryContextChangesBetweenResidentTurns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("OPENAGENTX_TASK_CONTEXT", path)
	t.Setenv("OPENAGENTX_AGENT_ID", "source")
	t.Setenv("OPENAGENTX_ACTIVE_TASK_ID", "")
	write := func(task, run, state string) {
		b, _ := json.Marshal(map[string]string{"agent_id": "source", "task_id": task, "run_id": run, "state": state})
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"first", "second"} {
		write("task-"+id, "run-"+id, "running")
		from, parent, run, err := inquirySource("")
		if err != nil || from != "source" || parent != "task-"+id || run != "run-"+id {
			t.Fatalf("context %q %q %q %v", from, parent, run, err)
		}
	}
	t.Setenv("OPENAGENTX_ACTIVE_TASK_ID", "task-first")
	if _, _, _, err := inquirySource(""); err == nil {
		t.Fatal("stale inherited parent accepted")
	}
	t.Setenv("OPENAGENTX_ACTIVE_TASK_ID", "")
	if _, _, _, err := inquirySource("other"); err == nil {
		t.Fatal("source identity override accepted")
	}
	write("task-second", "run-second", "idle")
	_, parent, run, err := inquirySource("")
	if err != nil || parent != "" || run != "" {
		t.Fatal("completed task leaked into native inquiry")
	}
	write("task-second", "run-second", "uncertain")
	if _, _, _, err := inquirySource(""); err == nil {
		t.Fatal("unresolved context accepted")
	}
}

type inquiryWaitFixture struct {
	snapshot api.ConsoleTaskSnapshot
	canceled bool
}

func (f *inquiryWaitFixture) Dispatch(context.Context, api.CreateTaskRequest) (api.CreateTaskResponse, error) {
	return api.CreateTaskResponse{}, errors.New("unused")
}
func (f *inquiryWaitFixture) TaskSnapshot(context.Context, string, string) (api.ConsoleTaskSnapshot, error) {
	return f.snapshot, nil
}
func (f *inquiryWaitFixture) Cancel(_ context.Context, _ string, req api.CancelTaskRequest) (api.CancelTaskResponse, error) {
	if !req.OnlyQueued || req.Meta.ExpectedVersion != f.snapshot.Task.Version {
		return api.CancelTaskResponse{}, errors.New("missing queued CAS")
	}
	f.canceled = true
	return api.CancelTaskResponse{}, nil
}

func TestInquiryWaitFailsClosedAndNeverInterruptsRunning(t *testing.T) {
	for _, tc := range []struct {
		status    domain.TaskStatus
		answer    string
		truncated bool
	}{
		{domain.TaskStatusSucceeded, "", false}, {domain.TaskStatusFailed, "misleading answer", false}, {domain.TaskStatusUncertain, "partial", false}, {domain.TaskStatusSucceeded, "truncated", true},
	} {
		f := &inquiryWaitFixture{snapshot: api.ConsoleTaskSnapshot{Task: api.ConsoleTaskReadModel{TaskID: "task-1", AgentID: "target", Version: 1, Status: tc.status, Result: &tc.answer, ResultTruncated: tc.truncated}}}
		if answer, err := waitInquiry(context.Background(), f, "target", "task-1"); err == nil || answer != "" {
			t.Fatalf("accepted invalid terminal: %q %v", answer, err)
		}
	}
	for _, status := range []domain.TaskStatus{domain.TaskStatusQueued, domain.TaskStatusRunning} {
		f := &inquiryWaitFixture{snapshot: api.ConsoleTaskSnapshot{Task: api.ConsoleTaskReadModel{TaskID: "task-1", AgentID: "target", Version: 2, Status: status}}}
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		_, err := waitInquiry(ctx, f, "target", "task-1")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		err = settleInquiryWait(f, "target", "task-1", err)
		if !strings.Contains(err.Error(), "task-1") || f.canceled != (status == domain.TaskStatusQueued) {
			t.Fatalf("timeout effect %s: %v", status, err)
		}
	}
}
