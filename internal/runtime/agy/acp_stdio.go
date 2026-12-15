package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// A single owner issues requests in order. Server requests are answered
// while waiting for the matching response. Never pipe provider errors,
// tool inputs or private reasoning into worker diagnostics.
type acpProcess struct {
	cmd        *exec.Cmd
	controller *processCancelController
	in, out    *os.File
	frames     chan acpFrame
	exited     chan struct{}
	stop       chan struct{}
	closeOnce  sync.Once
	closeErr   error
	id         int64
	resume     bool
	dir        string
	env        []string
}

type acpFrame struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

var (
	errACPAuth     = errors.New("AGY 需要登录，请在该 Worker 的本机账号下运行 agy-graft login --no-browser")
	errACPProtocol = errors.New("invalid AGY ACP response")
	errACPClosed   = errors.New("AGY ACP connection closed")
)

func openACP(ctx context.Context, binary, dir string, env []string, grace time.Duration) (*acpProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Own both pipes: Wait may reap an exited server without racing buffered
	// reads, and a wedged server cannot block the writer past its deadline.
	childIn, in, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer childIn.Close()
	out, childOut, err := os.Pipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	defer childOut.Close()
	cmd := exec.Command(binary, "acp", "--stdio", "--include-default-customizations=false")
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout = dir, env, childIn, childOut
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return nil, fmt.Errorf("start AGY ACP: %w", err)
	}
	p := &acpProcess{cmd: cmd, in: in, out: out, dir: dir, env: env, controller: newProcessCancelController(cmd, grace),
		frames: make(chan acpFrame, 4), exited: make(chan struct{}), stop: make(chan struct{})}
	start, err := processStartTime(cmd.Process.Pid)
	if err != nil {
		_ = signalProcessGroup(cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		in.Close()
		out.Close()
		return nil, errors.New("cannot verify AGY ACP process")
	}
	p.controller.setRoot(processRef{pid: cmd.Process.Pid, startTime: start})
	go func() { _ = cmd.Wait(); close(p.exited) }()
	go p.read()
	return p, nil
}

func (p *acpProcess) read() {
	defer close(p.frames)
	scanner := bufio.NewScanner(p.out)
	scanner.Buffer(make([]byte, 64<<10), maxStreamLine)
	for scanner.Scan() {
		var m acpFrame
		if !utf8.Valid(scanner.Bytes()) || json.Unmarshal(scanner.Bytes(), &m) != nil || m.Version != "2.0" {
			return
		}
		select {
		case p.frames <- m:
		case <-p.stop:
			return
		}
	}
}

func (p *acpProcess) alive() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

// EOF is the normal ACP shutdown. If the server is stuck, reap only this
// worker's descendants, in tracee-before-tracer order just like Batch.
func (p *acpProcess) close() error {
	p.closeOnce.Do(func() {
		close(p.stop)
		_ = p.in.Close()
		defer p.out.Close()
		select {
		case <-p.exited:
			if !p.cmd.ProcessState.Success() {
				p.closeErr = errACPClosed
			}
		case <-time.After(2 * time.Second):
			_ = p.controller.cancel(true)
			p.closeErr = errors.Join(errors.New("AGY ACP shutdown timed out"), p.controller.wait())
			select {
			case <-p.exited:
			case <-time.After(time.Second):
			}
		}
	})
	return p.closeErr
}

func (p *acpProcess) write(ctx context.Context, msg map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	msg["jsonrpc"] = "2.0"
	line, err := json.Marshal(msg)
	if err != nil {
		return errACPProtocol
	}
	at := time.Now().Add(5 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(at) {
		at = d
	}
	if err = p.in.SetWriteDeadline(at); err != nil {
		return err
	}
	_, err = p.in.Write(append(line, '\n'))
	if err != nil {
		return errACPClosed
	}
	return nil
}

func (p *acpProcess) initialize(ctx context.Context) error {
	var init struct {
		Version      int `json:"protocolVersion"`
		Capabilities struct {
			Load    bool `json:"loadSession"`
			Session struct {
				Resume *struct{} `json:"resume"`
				Close  *struct{} `json:"close"`
			} `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	if err := p.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1, "clientCapabilities": struct{}{},
		"clientInfo": map[string]string{"name": "OpenAgentX", "version": "1"},
	}, &init, nil); err != nil {
		return err
	}
	p.resume = init.Capabilities.Session.Resume != nil
	if init.Version != 1 || (!p.resume && !init.Capabilities.Load) || init.Capabilities.Session.Close == nil {
		return errors.New("AGY ACP requires protocol v1, resume or load, and session/close")
	}
	return nil
}

type acpHandler func(context.Context, acpFrame) error

func (p *acpProcess) call(ctx context.Context, method string, params any, out any, handle acpHandler) error {
	p.id++
	if err := p.write(ctx, map[string]any{"id": p.id, "method": method, "params": params}); err != nil {
		return err
	}
	return p.receive(ctx, method, out, handle)
}

func (p *acpProcess) receive(ctx context.Context, method string, out any, handle acpHandler) error {
	wantID := strconv.FormatInt(p.id, 10)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case m, ok := <-p.frames:
			if !ok {
				return errACPClosed
			}
			if m.Method != "" {
				if m.Result != nil || m.Error != nil {
					return errACPProtocol
				}
				if handle != nil {
					if err := handle(ctx, m); err != nil {
						return err
					}
				} else if m.ID != nil {
					return errACPProtocol
				}
				continue
			}
			if string(m.ID) != wantID || (m.Result == nil) == (m.Error == nil) {
				return errACPProtocol
			}
			if m.Error != nil {
				var rpcErr struct {
					Code int `json:"code"`
				}
				if json.Unmarshal(m.Error, &rpcErr) != nil {
					return errACPProtocol
				}
				if rpcErr.Code == -32000 {
					return errACPAuth
				}
				return fmt.Errorf("AGY ACP %s failed (RPC %d)", method, rpcErr.Code)
			}
			if bytes.Equal(m.Result, []byte("null")) || json.Unmarshal(m.Result, out) != nil {
				return errACPProtocol
			}
			return nil
		}
	}
}
