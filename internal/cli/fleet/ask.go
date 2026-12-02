package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
	consoleclient "openagentx/internal/client/console"
	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
	"openagentx/internal/persistence/sqlite"
	"openagentx/internal/runtime/codexask"
)

const askQuestionLimit = 64 << 10

type askOptions struct {
	paths                  fleetPaths
	target, question, from string
	timeout                time.Duration
	json                   bool
}
type askModelClient interface {
	GetAgentModelSettings(context.Context, string, string) (domain.AgentModelSettings, error)
}

// ExecuteAsk runs an independent read-only inquiry. It never attaches a Worker,
// resumes its thread or creates a Task/Run.
func ExecuteAsk(args []string, deps Dependencies) int {
	deps = withDefaults(deps)
	o, err := parseAsk(args, deps.Err)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(deps.Err, "ask:", err)
		return 2
	}
	switch os.Getenv("OPENAGENTX_ASK_TRANSPORT") {
	case "":
		err = runAsk(o, deps, codexask.Run)
	case "orchestrator-service":
		err = runAskViaService(o, deps)
	default:
		err = errors.New("未知的只读询问传输")
	}
	if err != nil {
		fmt.Fprintln(deps.Err, "ask:", err)
		return 1
	}
	return 0
}

func parseAsk(args []string, out io.Writer) (askOptions, error) {
	var o askOptions
	f := flag.NewFlagSet("ask", flag.ContinueOnError)
	f.SetOutput(out)
	var manifest, database, socket, workers, credentials localprofile.PathFlag
	f.Var(&manifest, "file", "Fleet manifest")
	f.Var(&database, "db", "SQLite database")
	f.Var(&socket, "socket", "Daemon Unix socket")
	f.Var(&workers, "worker-dir", "Worker config directory")
	f.Var(&credentials, "credentials", "Explicit credentials are not supported by local-only ask")
	f.StringVar(&o.from, "from", "", "已登记的同组织来源标注；不授予身份")
	f.DurationVar(&o.timeout, "timeout", 3*time.Minute, "本次询问的等待时长，包含输入与模型执行")
	f.BoolVar(&o.json, "json", false, "输出 request_id、target 和 answer")
	f.Usage = func() {
		fmt.Fprintln(out, "用法: openagentx ask AGENT QUESTION [--from AGENT] [--timeout 3m] [--json]\nQUESTION 支持文本、-（stdin）、@文件；参数可放在目标和问题前后。\n只读独立询问；仅支持本机 local_peer owner。成功 stdout 为答复，失败 stdout 为空。")
	}
	// The standard FlagSet stops at the first positional argument. Collect known
	// flags separately so the documented trailing options are honored as well.
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if name == "help" || name == "h" {
			f.Usage()
			return o, flag.ErrHelp
		}
		v := f.Lookup(name)
		if v == nil {
			return o, errors.New("unknown ask option")
		}
		flags = append(flags, arg)
		if name != "json" && !hasValue {
			i++
			if i == len(args) {
				return o, fmt.Errorf("--%s requires a value", name)
			}
			flags = append(flags, args[i])
		}
	}
	if err := f.Parse(flags); err != nil {
		return o, err
	}
	if len(positional) != 2 {
		return o, errors.New("ask requires exactly one target and one question")
	}
	o.target, o.question = positional[0], positional[1]
	if domain.ValidateIdentifier("target", o.target) != nil {
		return o, errors.New("invalid target Agent ID")
	}
	if o.from != "" && domain.ValidateIdentifier("from", o.from) != nil {
		return o, errors.New("invalid source Agent ID")
	}
	if o.timeout <= 0 {
		return o, errors.New("--timeout 必须是正时长")
	}
	var err error
	o.paths, err = resolveFleetPaths(manifest, database, socket, workers, credentials)
	if err != nil {
		return o, err
	}
	if !o.paths.localPeer {
		return o, errors.New("ask requires local_peer owner; explicit or environment credentials cannot fall back to owner")
	}
	return o, nil
}

func runAsk(o askOptions, deps Dependencies, run func(context.Context, codexask.Options, string) (string, error)) (err error) {
	base := deps.Context
	if base == nil {
		base = context.Background()
	}
	ctx, stop := signal.NotifyContext(base, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	// Authentication precedes reading the database, role, Worker config or @file.
	client, err := deps.NewConsole(o.paths.socket)
	if err != nil {
		return err
	}
	session, err := consoleclient.LocalSession(ctx, client)
	if err != nil {
		return err
	}
	if err = consoleclient.ValidateLocalSession(session, session.InstallationID); err != nil {
		return err
	}
	repo, err := sqlite.OpenMaintenance(ctx, o.paths.database, true, sqlite.Options{Now: deps.Now})
	if err != nil {
		return err
	}
	defer repo.Close()
	installation, err := repo.InstallationID(ctx)
	if err != nil {
		return err
	}
	if installation != session.InstallationID {
		return errors.New("local database installation does not match authenticated daemon")
	}
	record := askAuditRecord{RequestID: uuid.NewString(), InstallationID: installation, AuthKind: session.AuthKind, ActorUID: os.Geteuid(), PrincipalID: session.Principal.PrincipalID, UserID: session.Principal.UserID, Target: o.target, Source: "human", State: "accepted", StartedAt: time.Now().UTC()}
	audit, err := newAskAudit(o.paths.database, record)
	if err != nil {
		return fmt.Errorf("private ask audit: %w", err)
	}
	defer audit.Close()
	stage := "target_validation"
	defer func() {
		record.FinishedAt = time.Now().UTC()
		record.DurationMS = record.FinishedAt.Sub(record.StartedAt).Milliseconds()
		record.State = "succeeded"
		record.Reason = ""
		if err != nil {
			record.State = "failed"
			record.Reason = stage
			if errors.Is(err, context.Canceled) {
				record.Reason = "canceled"
			}
			if errors.Is(err, context.DeadlineExceeded) {
				record.Reason = "timeout"
			}
		}
		if e := audit.Append(record); e != nil {
			err = fmt.Errorf("private ask result audit failed; result withheld: %w", e)
		}
	}()
	opt, err := resolveAskTarget(ctx, repo, client, o, &record)
	if err != nil {
		return err
	}
	stage = "input"
	question, err := readAskQuestion(ctx, o.question, deps.In)
	if err != nil {
		return err
	}
	record.State = "running"
	if err = audit.Append(record); err != nil {
		stage = "audit"
		return fmt.Errorf("private ask metadata audit failed: %w", err)
	}
	stage = "runtime"
	answer, err := run(ctx, opt, question)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(answer) == "" || !utf8.ValidString(answer) || len(answer) > 1<<20 {
		return errors.New("runtime returned invalid or oversized final answer")
	}
	// Finalize the audit before emitting any answer. The deferred finalizer is
	// disabled by returning through a separate output closure below.
	record.State = "succeeded"
	record.FinishedAt = time.Now().UTC()
	record.DurationMS = record.FinishedAt.Sub(record.StartedAt).Milliseconds()
	if err = audit.Append(record); err != nil {
		stage = "audit"
		return fmt.Errorf("private ask result audit failed; result withheld: %w", err)
	}
	audit.finished = true
	stage = "output"
	if o.json {
		return json.NewEncoder(deps.Out).Encode(struct {
			RequestID string `json:"request_id"`
			Target    string `json:"target"`
			Answer    string `json:"answer"`
		}{record.RequestID, o.target, answer})
	}
	_, err = fmt.Fprintln(deps.Out, strings.TrimRight(answer, "\r\n"))
	return err
}

func readAskQuestion(ctx context.Context, source string, stdin io.Reader) (string, error) {
	var data []byte
	if strings.HasPrefix(source, "@") {
		path, err := filepath.Abs(strings.TrimPrefix(source, "@"))
		if err != nil {
			return "", err
		}
		data, err = readAskQuestionFile(path)
		if err != nil {
			return "", errors.New("cannot read question file: require a safe owned regular UTF-8 file within 64 KiB")
		}
	} else if source == "-" {
		type result struct {
			data []byte
			err  error
		}
		done := make(chan result, 1)
		go func() { b, e := io.ReadAll(io.LimitReader(stdin, askQuestionLimit+1)); done <- result{b, e} }()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case r := <-done:
			if r.err != nil {
				return "", errors.New("cannot read question from stdin")
			}
			data = r.data
		}
	} else {
		data = []byte(source)
	}
	if len(data) > askQuestionLimit || strings.TrimSpace(string(data)) == "" || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", errors.New("question must contain non-empty UTF-8 text within 64 KiB without NUL")
	}
	return string(data), nil
}

// O_NONBLOCK prevents a malicious FIFO from blocking before fstat can reject it.
func readAskQuestionFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || !info.Mode().IsRegular() || info.Size() > askQuestionLimit {
		return nil, errors.New("unsafe question file")
	}
	data, err := io.ReadAll(io.LimitReader(file, askQuestionLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > askQuestionLimit {
		return nil, errors.New("question file exceeds limit")
	}
	return data, nil
}
