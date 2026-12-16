package api

import (
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

type AgentReadiness struct {
	Ready       bool   `json:"ready"`
	CanStartNow bool   `json:"can_start_now"`
	ReasonCode  string `json:"reason_code"`
	Reason      string `json:"reason"`
	NextAction  string `json:"next_action,omitempty"`
}

// ProjectAgentReadiness consumes the latest Worker and generation-bound backend
// registrations returned by ListWorkerBackends, the same facts used to schedule.
func ProjectAgentReadiness(agentID string, worker *domain.WorkerInstance, tasks []domain.Task, backends []openruntime.BackendRegistration, now time.Time) AgentReadiness {
	state := AgentReadiness{ReasonCode: "WORKER_OFFLINE", Reason: "后台未运行", NextAction: "openagentx agent resume " + agentID}
	if worker == nil {
		return state
	}
	if worker.Status == domain.WorkerStatusDraining {
		state.ReasonCode = "DRAINING"
		state.Reason = "暂停中，当前工作结束后停止"
		return state
	}
	if worker.Status == domain.WorkerStatusBootstrapping {
		state.ReasonCode, state.Reason, state.NextAction = "WORKER_STARTING", "后台正在启动", ""
		return state
	}
	if worker.Status != domain.WorkerStatusOnline && worker.Status != domain.WorkerStatusDegraded {
		return state
	}
	if !worker.LeaseUntil.After(now) {
		state.ReasonCode = "LEASE_EXPIRED"
		state.Reason = "后台连接已过期，请恢复"
		return state
	}
	var busy bool
	for _, backend := range backends {
		if backend.ReadinessCode == openruntime.RuntimeUnresolved || backend.RuntimeAdmission == domain.RuntimeUnresolved {
			return AgentReadiness{ReasonCode: openruntime.RuntimeUnresolved, Reason: "上次执行结果待核实", NextAction: "openagentx agent recover " + agentID}
		}
		busy = busy || backend.RuntimeAdmission == domain.RuntimeBusy
	}
	state.ReasonCode = "RUNTIME_UNAVAILABLE"
	state.Reason = "运行环境或网络尚未就绪"
	// A rejected network binding may itself cause a degraded heartbeat.
	// Keep the authoritative backend diagnosis without reopening admission.
	if worker.Status == domain.WorkerStatusDegraded {
		state.Reason = "运行环境不可用"
	}
	for _, backend := range backends {
		if worker.Status == domain.WorkerStatusOnline && backend.Health == openruntime.BackendHealthy {
			state = AgentReadiness{Ready: true, CanStartNow: true, ReasonCode: "READY", Reason: "可开始工作"}
			break
		}
		if backend.ReadinessCode == "" {
			continue
		}
		state.NextAction = "openagentx agent resume " + agentID + " --no-open"
		state.ReasonCode = backend.ReadinessCode
		switch backend.ReadinessCode {
		case openruntime.NetworkRevalidating:
			if now.Before(worker.StartedAt.Add(domain.InheritRecoveryWindow)) {
				state.Reason, state.NextAction = "正在重新核验网络配置", ""
			} else {
				state.ReasonCode, state.Reason = openruntime.NetworkOwnerRequired, "网络核验已超时，需要管理员确认"
			}
		case openruntime.NetworkGenerationMismatch:
			state.Reason = "网络配置尚未在当前后台实例生效"
		case openruntime.NetworkMissing:
			state.Reason = "尚未绑定网络配置"
		case openruntime.NetworkOwnerRequired:
			state.Reason = "需要管理员确认网络配置"
		}
	}
	if state.Ready {
		for _, task := range tasks {
			if task.TargetAgentID == agentID && (task.Status == domain.TaskStatusRunning || task.Status == domain.TaskStatusWaitingApproval || task.Status == domain.TaskStatusCancelRequested) {
				busy = true
				break
			}
		}
		if busy {
			state.CanStartNow = false
			state.ReasonCode, state.Reason = "READY_BUSY", "正在工作，新任务将排队"
		}
	}
	return state
}
