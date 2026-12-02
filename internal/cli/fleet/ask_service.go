package fleet

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	api "openagentx/internal/api"
	"openagentx/internal/auth/localpeer"
	consoleclient "openagentx/internal/client/console"
	"openagentx/internal/localprofile"
	"openagentx/internal/runtime/codexask"
)

const askServiceLimit = 10 * time.Minute

type askServiceRequest struct {
	Installation string        `json:"installation"`
	Target       string        `json:"target"`
	Question     string        `json:"question"`
	Timeout      time.Duration `json:"timeout_ns"`
}

type askServiceReply struct {
	RequestID string `json:"request_id,omitempty"`
	Target    string `json:"target,omitempty"`
	Answer    string `json:"answer,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (r askServiceRequest) validate() error {
	switch r.Target {
	case "quote-service", "rhythm", "pay-service", "identity-service", "oneaxe-voice", "openagentx":
	default:
		return errors.New("只读服务仅接收六个领域专家的问询")
	}
	if r.Installation == "" || len(r.Installation) > 128 || r.Timeout <= 0 || r.Timeout > askServiceLimit ||
		len(r.Question) > askQuestionLimit || strings.TrimSpace(r.Question) == "" || !utf8.ValidString(r.Question) || strings.ContainsRune(r.Question, 0) {
		return errors.New("问询正文、时限或安装标识无效")
	}
	return nil
}

func writeAskFrame(w io.Writer, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(data)))
	if _, err = w.Write(size[:]); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func readAskFrame(r io.Reader, max uint32, body any) error {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n == 0 || n > max {
		return errors.New("只读服务数据帧超出上限")
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	if !utf8.Valid(data) {
		return errors.New("只读服务数据帧编码无效")
	}
	return api.DecodeStrictJSON(bytes.NewReader(data), body)
}

// Runs in a systemd Accept=yes instance. No user-selected executable, paths,
// flags or environment cross the socket. The regular Step 2 preflight, audit
// and OS read-only sandbox run in the service, using its trusted installation.
func ExecuteAskService() int {
	conn, err := net.FileConn(os.Stdin)
	if err != nil {
		return 1
	}
	defer conn.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if !localpeer.Authenticated(localpeer.ConnContext(ctx, conn)) {
		return 1
	}
	if err = serveAsk(ctx, conn); err != nil {
		// Send only a bounded diagnostic. Never echo an untrusted frame or
		// stderr, which may contain private input.
		_ = writeAskFrame(conn, askServiceReply{Error: err.Error()})
		return 1
	}
	return 0
}

func serveAsk(ctx context.Context, conn net.Conn) error {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var req askServiceRequest
	if err := readAskFrame(conn, 6*askQuestionLimit+1024, &req); err != nil {
		return errors.New("只读服务请求格式无效")
	}
	if err := req.validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	_ = conn.SetDeadline(time.Now().Add(req.Timeout))
	go func() {
		var trailer [1]byte
		_, _ = conn.Read(trailer[:])
		cancel() // client disconnect, deadline or unexpected second request
	}()
	paths, err := resolveFleetPaths(localprofile.PathFlag{}, localprofile.PathFlag{}, localprofile.PathFlag{}, localprofile.PathFlag{}, localprofile.PathFlag{})
	if err != nil || !paths.localPeer {
		return errors.New("只读服务的本机配置无效")
	}
	client, err := consoleclient.NewUnixClient(paths.socket)
	if err != nil {
		return errors.New("只读服务无法连接控制面")
	}
	session, err := client.UseLocalPeer(ctx)
	if err != nil || session.InstallationID != req.Installation {
		return errors.New("只读服务身份或安装标识不匹配")
	}
	var result bytes.Buffer
	deps := DefaultDependencies()
	deps.Context, deps.In, deps.Out = ctx, strings.NewReader(req.Question), &result
	o := askOptions{paths: paths, target: req.Target, from: "orchestrator", question: "-", timeout: req.Timeout, json: true}
	if err = runAsk(o, deps, codexask.Run); err != nil {
		return err
	}
	var reply askServiceReply
	if err = api.DecodeStrictJSON(&result, &reply); err != nil {
		return errors.New("只读服务未取得有效答复")
	}
	return writeAskFrame(conn, reply)
}

func runAskViaService(o askOptions, deps Dependencies) error {
	if (o.from != "" && o.from != "orchestrator") || strings.HasPrefix(o.question, "@") {
		return errors.New("总指挥只读服务仅接收同源文本或 stdin")
	}
	if o.timeout <= 0 || o.timeout > askServiceLimit {
		return errors.New("总指挥只读服务时限须在 10 分钟以内")
	}
	base := deps.Context
	if base == nil {
		base = context.Background()
	}
	ctx, stop := signal.NotifyContext(base, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	client, err := consoleclient.NewUnixClient(o.paths.socket)
	if err != nil {
		return err
	}
	session, err := client.UseLocalPeer(ctx)
	if err != nil {
		return err
	}
	question, err := readAskQuestion(ctx, o.question, deps.In)
	if err != nil {
		return err
	}
	req := askServiceRequest{Installation: session.InstallationID, Target: o.target, Question: question, Timeout: o.timeout}
	if err = req.validate(); err != nil {
		return err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(filepath.Dir(o.paths.socket), "orchestrator-ask.sock"))
	if err != nil {
		return fmt.Errorf("总指挥只读服务未连接: %w", err)
	}
	defer conn.Close()
	if !localpeer.Authenticated(localpeer.ConnContext(ctx, conn)) {
		return errors.New("只读服务端不是本机同 UID")
	}
	closeOnCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer closeOnCancel()
	if err = writeAskFrame(conn, req); err != nil {
		return err
	}
	var reply askServiceReply
	if err = readAskFrame(conn, 6*(1<<20)+1024, &reply); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	if reply.RequestID == "" || reply.Target != o.target || strings.TrimSpace(reply.Answer) == "" || len(reply.Answer) > 1<<20 {
		return errors.New("只读服务没有返回目标的有效答复")
	}
	if o.json {
		return json.NewEncoder(deps.Out).Encode(reply)
	}
	_, err = fmt.Fprintln(deps.Out, strings.TrimRight(reply.Answer, "\r\n"))
	return err
}
