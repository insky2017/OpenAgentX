package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/auth/localpeer"
	console "openagentx/internal/client/console"
	"openagentx/internal/domain"
	"openagentx/internal/runtime/agy"
	"openagentx/internal/runtime/codex"
	"openagentx/internal/transport/unixhttp"
)

type RecoveryIdentity struct {
	AgentID    string `json:"agent_id"`
	WorkerID   string `json:"worker_id"`
	Generation int64  `json:"generation"`
}
type RecoveryReport struct {
	AGY                *domain.AGYSessionProof `json:"agy_proof,omitempty"`
	InitializedSession *domain.AgentSession    `json:"initialized_session,omitempty"`
	RecoveryIdentity
	codex.RecoveryObservation
	BackendID       string `json:"backend_id"`
	UncertainReason string `json:"uncertain_reason,omitempty"`
}
type recoveryRequest struct {
	AGY        *domain.AGYSessionAdoption `json:"agy,omitempty"`
	Initialize bool                       `json:"initialize,omitempty"`
	RecoveryIdentity
	Expected *codex.RecoveryTarget `json:"expected,omitempty"`
}

// Instance-bound addresses isolate installations and process generations.
func recoverySocket(socket string, id RecoveryIdentity) string {
	key := fmt.Sprintf("%s/%s/%s/%d", socket, id.AgentID, id.WorkerID, id.Generation)
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(filepath.Dir(socket), fmt.Sprintf("r%x", sum[:6]))
}

func RequestRecovery(ctx context.Context, socket string, id RecoveryIdentity, expected *codex.RecoveryTarget) (RecoveryReport, error) {
	return requestRecovery(ctx, socket, recoveryRequest{RecoveryIdentity: id, Expected: expected})
}

func RequestInitialSession(ctx context.Context, socket string, id RecoveryIdentity) (RecoveryReport, error) {
	return requestRecovery(ctx, socket, recoveryRequest{RecoveryIdentity: id, Initialize: true})
}

func InspectAGYSession(ctx context.Context, socket, agent string, input domain.AGYSessionAdoption) (*domain.AGYSessionProof, error) {
	id := RecoveryIdentity{agent, input.WorkerID, input.Generation}
	result, err := requestRecovery(ctx, socket, recoveryRequest{RecoveryIdentity: id, AGY: &input})
	if err != nil {
		return nil, err
	}
	if result.AGY == nil || result.BackendID != input.BackendID {
		return nil, errors.New("AGY Worker 回执身份不符")
	}
	return result.AGY, nil
}

func requestRecovery(ctx context.Context, socket string, input recoveryRequest) (RecoveryReport, error) {
	id := input.RecoveryIdentity
	var out RecoveryReport
	path := recoverySocket(socket, id)
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0600 {
		return out, errors.New("目标 Worker 的本机恢复通道不可用，请核对 Worker 版本及运行状态")
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		c, e := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if e != nil {
			return nil, e
		}
		if !localpeer.Authenticated(localpeer.ConnContext(ctx, c)) {
			c.Close()
			return nil, errors.New("恢复通道的 UID 不符")
		}
		return c, nil
	}}
	defer tr.CloseIdleConnections()
	body, _ := json.Marshal(input)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/recovery", bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return out, fmt.Errorf("Worker 恢复请求被拒绝 (%d): %s", resp.StatusCode, bytes.TrimSpace(b))
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out)
	if err == nil && out.RecoveryIdentity != id {
		err = errors.New("Worker 恢复回执身份不符")
	}
	return out, err
}

func (r *Runner) recoveryServer(session *api.WorkerSession, manager *ActiveRunManager) *unixhttp.Server {
	if r.config.Transport != domain.WorkerTransportUnix || !r.config.EnableControlLoop || r.config.UnixSocket == "" || !localpeer.Supported() {
		return nil
	}
	var adapter *codex.Adapter
	var acp *agy.ACPAdapter
	var backendID string
	for _, b := range r.backends.backends {
		if a, ok := b.Adapter.(*agy.ACPAdapter); ok && len(r.backends.backends) == 1 {
			acp, backendID = a, b.ID
		}
		if a, ok := b.Adapter.(*codex.Adapter); ok {
			if adapter != nil {
				return nil
			} // this command addresses one managed Codex host per Agent
			adapter, backendID = a, b.ID
		}
	}
	if adapter == nil && acp == nil {
		return nil
	}
	id := RecoveryIdentity{r.config.AgentID, session.Worker.ID, session.Worker.Generation}
	var client *console.Client // requests are serialized with Worker admission
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !localpeer.Authenticated(req.Context()) {
			http.Error(w, "需要同 UID 本机连接", http.StatusForbidden)
			return
		}
		if req.Method != http.MethodPost || req.URL.Path != "/recovery" {
			http.NotFound(w, req)
			return
		}
		var input recoveryRequest
		if err := api.DecodeStrictJSON(http.MaxBytesReader(w, req.Body, 4096), &input); err != nil || input.RecoveryIdentity != id {
			http.Error(w, "目标 Worker 实例或代际不符", http.StatusConflict)
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 15*time.Second)
		defer cancel()
		// Serialize with beginActive and drain; adapter independently checks raw
		// provider turns under its mutex again immediately prior to admission.
		manager.stateMu.Lock()
		defer manager.stateMu.Unlock()
		if client == nil {
			var err error
			client, err = console.NewUnixClient(r.config.UnixSocket)
			if err != nil {
				http.Error(w, "无法访问控制面", http.StatusServiceUnavailable)
				return
			}
		}
		owner, err := client.UseLocalPeer(ctx)
		if err != nil || !slices.Contains(owner.Principal.Scopes, string(domain.CLIScopeFleetLifecycle)) {
			http.Error(w, "需要本机 owner 生命周期权限", http.StatusForbidden)
			return
		}
		attached, err := client.Attach(ctx, id.AgentID, "normal")
		if err != nil || attached.WorkerInstanceID != id.WorkerID || attached.AgentID != id.AgentID || attached.Generation != id.Generation ||
			!attached.LeaseUntil.After(time.Now()) || (attached.WorkerStatus != domain.WorkerStatusOnline && attached.WorkerStatus != domain.WorkerStatusDegraded) {
			http.Error(w, "控制面当前 Worker 身份或租约不符", http.StatusConflict)
			return
		}
		ctx, end := context.WithDeadline(ctx, attached.LeaseUntil)
		defer end()
		if acp != nil || input.AGY != nil {
			a := input.AGY
			if acp == nil || a == nil || input.Expected != nil || input.Initialize || a.WorkerID != id.WorkerID || a.Generation != id.Generation || a.BackendID != backendID ||
				attached.WorkerStatus != domain.WorkerStatusOnline || attached.ActiveRun != nil || !manager.IsIdle() || r.draining.Load() || !slices.Contains(owner.Principal.Scopes, string(domain.CLIScopeConsoleControl)) {
				http.Error(w, "需要空闲且身份匹配的 AGY ACP Worker", http.StatusConflict)
				return
			}
			proof, err := acp.InspectConversation(ctx, *a)
			if err != nil {
				http.Error(w, "AGY 会话、工作区或历史问答未核实", http.StatusConflict)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(RecoveryReport{RecoveryIdentity: id, BackendID: backendID, AGY: &proof})
			return
		}
		if input.Initialize {
			if input.Expected != nil || attached.ActiveRun != nil || !manager.IsIdle() || r.draining.Load() || !slices.Contains(owner.Principal.Scopes, string(domain.CLIScopeConsoleControl)) {
				http.Error(w, "initial session requires idle owner-controlled Worker", 409)
				return
			}
			initial := domain.InitialSessionRequest{BackendID: backendID, WorkerID: id.WorkerID, Generation: id.Generation}
			preview, e := client.InitializeAgentSession(ctx, id.AgentID, initial)
			if e != nil || preview == nil || preview.Session == nil {
				http.Error(w, "initial session preflight rejected", 409)
				return
			}
			published := preview.Session
			if published.ThreadID == "" {
				published, e = adapter.InitializeSession(ctx, preview.Input, func(thread string) (*domain.AgentSession, error) {
					initial.ThreadID = thread
					result, err := client.InitializeAgentSession(ctx, id.AgentID, initial)
					if err != nil {
						return nil, err
					}
					return result.Session, nil
				})
			} else {
				e = adapter.ApplyPublishedSession(ctx, *published)
			}
			if e != nil {
				http.Error(w, "initial session unconfirmed; no model task dispatched", 409)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(RecoveryReport{RecoveryIdentity: id, BackendID: backendID, InitializedSession: published})
			return
		}
		report := RecoveryReport{RecoveryIdentity: id, BackendID: backendID, RecoveryObservation: adapter.InspectRecovery(ctx)}
		if report.Unresolved {
			snapshot, e := client.TaskSnapshot(ctx, id.AgentID, report.TaskID)
			run := snapshot.LatestRun
			if e != nil || snapshot.Task.TaskID != report.TaskID || snapshot.Task.AgentID != id.AgentID || snapshot.Task.Status != domain.TaskStatusUncertain ||
				run == nil || run.ID != report.RunID || run.TaskID != report.TaskID || run.AgentID != id.AgentID || run.BackendID != backendID || run.AdapterID != codex.AdapterID || run.Status != domain.RunAttemptUncertain {
				report.Eligible, report.Reason = false, "历史 Task/Run 的身份或不确定终态尚未得到控制面确认"
			} else if run.TurnResult != nil && run.TurnResult.Error != "" {
				report.UncertainReason = run.TurnResult.Error
			} else if snapshot.Task.Error != nil {
				report.UncertainReason = *snapshot.Task.Error
			}
			if report.UncertainReason == "" {
				report.UncertainReason = "未收到可验证的执行终态"
			}
		}
		if attached.ActiveRun != nil || !manager.IsIdle() || r.draining.Load() {
			report.Busy = true
			report.Eligible, report.Reason = false, "Worker 有活动 Run 或正在暂停"
		}
		if report.Unresolved && report.Process == "shared" && report.Eligible {
			if input.Expected != nil && *input.Expected != report.RecoveryTarget {
				http.Error(w, "确认的原轮次已变化", http.StatusConflict)
				return
			}
			check, e := client.ReconcileCodexReply(ctx, id.AgentID, domain.CodexReceiptRequest{
				WorkerID: id.WorkerID, Generation: id.Generation, BackendID: backendID,
				TaskID: report.TaskID, RunID: report.RunID, ThreadID: report.ThreadID, TurnID: report.TurnID,
				PID: report.PID, InputSHA256: report.InputSHA256, ReplySHA256: report.ReplySHA256, Confirm: input.Expected != nil,
			})
			if e != nil || check == nil || check.Version <= 0 || (input.Expected != nil && report.ReplySHA256 != "" && !check.Recorded) {
				report.Eligible, report.Reason = false, "控制面未确认原派单、完整输入与答复，请重新预览"
			}
		}
		if input.Expected != nil {
			replay := !report.Unresolved && report.LastRecovery != nil && report.LastRecovery.RecoveryTarget == *input.Expected
			if report.Busy || !replay && (!report.Eligible || report.RecoveryTarget != *input.Expected) {
				http.Error(w, "确认的旧执行或可恢复条件已变化", http.StatusConflict)
				return
			}
			receipt := codex.RecoveryReceipt{RecoveryTarget: *input.Expected, AgentID: id.AgentID, BackendID: backendID, WorkerID: id.WorkerID, Generation: id.Generation, PrincipalID: owner.Principal.PrincipalID, InputSHA256: report.InputSHA256, ReplySHA256: report.ReplySHA256}
			report.RecoveryObservation, err = adapter.ConfirmRecovery(ctx, receipt)
			if err != nil {
				http.Error(w, "复核或持久写入恢复回执失败", http.StatusConflict)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(report)
	})
	server, _ := unixhttp.NewServer(recoverySocket(r.config.UnixSocket, id), handler, nil)
	return server
}
