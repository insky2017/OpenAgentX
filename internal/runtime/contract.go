package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"openagentx/internal/domain"
)

var (
	ErrSteerUnsupported    = errors.New("runtime steering is unsupported")
	ErrApprovalUnsupported = errors.New("runtime approval is unsupported")
	ErrCancelUnsupported   = errors.New("runtime cancellation is unsupported")
	ErrSessionUnsupported  = errors.New("runtime session mode is unsupported")
	ErrBackendCrashed      = errors.New("runtime backend crashed")
)

const MaxPublicOutputEvents = 256

const (
	AGYBatch = "agy-batch"
	AGYACP   = "agy-acp"
)

func IsAGY(id string) bool { return id == AGYBatch || id == AGYACP }

type SteerMode string

const (
	SteerNative      SteerMode = "native"
	SteerQueued      SteerMode = "queued"
	SteerUnsupported SteerMode = "unsupported"
)

func (m SteerMode) Valid() bool {
	return m == SteerNative || m == SteerQueued || m == SteerUnsupported
}

type ApprovalMode string

const (
	ApprovalNative      ApprovalMode = "native"
	ApprovalPreflight   ApprovalMode = "preflight"
	ApprovalUnsupported ApprovalMode = "unsupported"
)

func (m ApprovalMode) Valid() bool {
	return m == ApprovalNative || m == ApprovalPreflight || m == ApprovalUnsupported
}

type CancelMode string

const (
	CancelNative        CancelMode = "native"
	CancelProcessSignal CancelMode = "process_signal"
	CancelUnsupported   CancelMode = "unsupported"
)

func (m CancelMode) Valid() bool {
	return m == CancelNative || m == CancelProcessSignal || m == CancelUnsupported
}

type AdapterDescriptor struct {
	SessionHandoff        bool                   `json:"session_handoff,omitempty"`
	ModelReasoningEfforts map[string][]string    `json:"model_reasoning_efforts,omitempty"`
	DefaultTimeout        time.Duration          `json:"default_timeout,omitempty"`
	AdapterID             string                 `json:"adapter_id"`
	BackendType           string                 `json:"backend_type"`
	Version               string                 `json:"version"`
	LaunchProtocol        string                 `json:"launch_protocol"`
	Models                []string               `json:"models"`
	ReasoningModes        []domain.ReasoningMode `json:"reasoning_modes"`
	SessionModes          []domain.SessionMode   `json:"session_modes"`
	Steer                 SteerMode              `json:"steer"`
	Approval              ApprovalMode           `json:"approval"`
	Cancel                CancelMode             `json:"cancel"`
	Permissions           []string               `json:"permissions"`
	Sandboxes             []string               `json:"sandboxes"`
	NetworkModes          []string               `json:"network_modes"`
	Streams               bool                   `json:"streams"`
	BackendOptionsJSON    json.RawMessage        `json:"backend_options_schema"`
	MaxConcurrency        int                    `json:"max_concurrency"`
	RuntimeIdentity       domain.RuntimeIdentity `json:"runtime_identity,omitempty"`
}

type BackendHealth string

const (
	BackendHealthy     BackendHealth = "healthy"
	BackendDegraded    BackendHealth = "degraded"
	BackendUnavailable BackendHealth = "unavailable"
)

func (h BackendHealth) Valid() bool {
	return h == BackendHealthy || h == BackendDegraded || h == BackendUnavailable
}

// Projection-only codes. A Worker cannot declare its own network eligibility.
const (
	NetworkMissing            = "NETWORK_BINDING_MISSING"
	NetworkGenerationMismatch = "NETWORK_GENERATION_MISMATCH"
	NetworkOwnerRequired      = "NETWORK_OWNER_CONFIRMATION_REQUIRED"
	NetworkRevalidating       = "NETWORK_REVALIDATING"
	RuntimeUnresolved         = "RUNTIME_UNRESOLVED"
)

type BackendRegistration struct {
	RuntimeAdmission domain.RuntimeAdmission `json:"-"`
	ReadinessCode    string                  `json:"-"`
	BackendID        string                  `json:"backend_id"`
	Descriptor       AdapterDescriptor       `json:"descriptor"`
	Health           BackendHealth           `json:"health"`
	Network          domain.NetworkPolicy    `json:"network,omitempty"`
}

func (r BackendRegistration) Validate() error {
	if err := domain.ValidateIdentifier("backend_id", r.BackendID); err != nil {
		return err
	}
	if err := r.Descriptor.Validate(); err != nil {
		return err
	}
	if !r.Health.Valid() {
		return domain.ErrInvalidInput("unsupported Backend health")
	}
	if err := r.Network.Validate(); err != nil {
		return err
	}
	return nil
}

func (d AdapterDescriptor) Validate() error {
	if d.DefaultTimeout < 0 {
		return domain.ErrInvalidInput("adapter default_timeout cannot be negative")
	}
	if err := domain.ValidateIdentifier("adapter_id", d.AdapterID); err != nil {
		return err
	}
	if err := domain.ValidateIdentifier("backend_type", d.BackendType); err != nil {
		return err
	}
	if err := domain.ValidateOpaqueID("adapter version", d.Version); err != nil {
		return err
	}
	if err := domain.ValidateIdentifier("launch_protocol", d.LaunchProtocol); err != nil {
		return err
	}
	if len(d.Models) == 0 {
		return domain.ErrInvalidInput("adapter must declare at least one model")
	}
	seenModels := make(map[string]struct{}, len(d.Models))
	for _, model := range d.Models {
		if err := domain.ValidateIdentifier("model", model); err != nil {
			return err
		}
		if _, exists := seenModels[model]; exists {
			return domain.ErrInvalidInput("adapter models must be unique")
		}
		seenModels[model] = struct{}{}
	}
	for model, efforts := range d.ModelReasoningEfforts {
		if _, ok := seenModels[model]; !ok {
			return domain.ErrInvalidInput("reasoning catalog references an unknown model")
		}
		seen := map[string]bool{}
		for _, effort := range efforts {
			if err := domain.ValidateIdentifier("reasoning effort", effort); err != nil {
				return err
			}
			if seen[effort] {
				return domain.ErrInvalidInput("model reasoning efforts must be unique")
			}
			seen[effort] = true
		}
	}
	for _, mode := range d.ReasoningModes {
		if !mode.Valid() {
			return domain.ErrInvalidInput("adapter has unsupported reasoning mode")
		}
	}
	for _, mode := range d.SessionModes {
		if !mode.Valid() {
			return domain.ErrInvalidInput("adapter has unsupported session mode")
		}
	}
	if !d.Steer.Valid() || !d.Approval.Valid() || !d.Cancel.Valid() {
		return domain.ErrInvalidInput("adapter has unsupported control capability")
	}
	if len(d.BackendOptionsJSON) != 0 && !json.Valid(d.BackendOptionsJSON) {
		return domain.ErrInvalidInput("backend options schema must be valid JSON")
	}
	seenNetworkModes := make(map[string]struct{}, len(d.NetworkModes))
	for _, value := range d.NetworkModes {
		mode := domain.NetworkMode(value)
		if !mode.Valid() {
			return domain.ErrInvalidInput("adapter has unsupported network mode")
		}
		if _, exists := seenNetworkModes[value]; exists {
			return domain.ErrInvalidInput("adapter network modes must be unique")
		}
		seenNetworkModes[value] = struct{}{}
	}
	if d.MaxConcurrency <= 0 {
		return domain.ErrInvalidInput("max_concurrency must be positive")
	}
	if !d.RuntimeIdentity.IsZero() {
		if err := d.RuntimeIdentity.Validate(); err != nil {
			return err
		}
		if d.RuntimeIdentity.AdapterID != d.AdapterID || d.RuntimeIdentity.AdapterVersion != d.Version {
			return domain.ErrInvalidInput("runtime identity does not match Adapter descriptor")
		}
	}
	return nil
}

type RuntimeEvent struct {
	Type       string          `json:"type"`
	Payload    json.RawMessage `json:"payload"`
	OccurredAt time.Time       `json:"occurred_at"`
}

func (e RuntimeEvent) Validate() error {
	if err := domain.ValidateIdentifier("runtime event type", e.Type); err != nil {
		return err
	}
	if len(e.Payload) == 0 || !json.Valid(e.Payload) {
		return domain.ErrInvalidInput("runtime event payload must be valid JSON")
	}
	if e.OccurredAt.IsZero() {
		return domain.ErrInvalidInput("runtime event occurred_at is required")
	}
	return nil
}

type EventSink interface {
	Emit(context.Context, RuntimeEvent) error
}

type EventSinkFunc func(context.Context, RuntimeEvent) error

func (f EventSinkFunc) Emit(ctx context.Context, event RuntimeEvent) error {
	return f(ctx, event)
}

type TurnRequest struct {
	Task           domain.Task                  `json:"task"`
	RunAttempt     domain.RunAttempt            `json:"run_attempt"`
	SessionBinding *domain.SessionBinding       `json:"session_binding,omitempty"`
	Messages       []domain.Message             `json:"messages"`
	Execution      domain.ResolvedExecutionSpec `json:"execution"`
}

type TurnResultStatus string

const (
	TurnResultSucceeded    TurnResultStatus = "succeeded"
	TurnResultFailed       TurnResultStatus = "failed"
	TurnResultCanceled     TurnResultStatus = "canceled"
	TurnResultUncertain    TurnResultStatus = "uncertain"
	TurnResultWaitingInput TurnResultStatus = "waiting_input"
)

func (s TurnResultStatus) Valid() bool {
	return s == TurnResultSucceeded || s == TurnResultFailed || s == TurnResultCanceled || s == TurnResultUncertain || s == TurnResultWaitingInput
}

type TurnResult struct {
	Termination       *Termination     `json:"termination,omitempty"`
	Status            TurnResultStatus `json:"status"`
	ProviderSessionID string           `json:"provider_session_id,omitempty"`
	Result            string           `json:"result,omitempty"`
	ResultTruncated   bool             `json:"result_truncated,omitempty"`
	// FinalReply is Adapter evidence of a complete terminal reply, not a
	// declaration that the answer is true or that execution was read-only.
	FinalReply              bool            `json:"final_reply"`
	Error                   string          `json:"error,omitempty"`
	ErrorTruncated          bool            `json:"error_truncated,omitempty"`
	UsageJSON               json.RawMessage `json:"usage,omitempty"`
	SideEffectsKnown        bool            `json:"side_effects_known"`
	RuntimeSideEffectsKnown *bool           `json:"runtime_side_effects_known,omitempty"`
}

func (r TurnResult) Validate() error {
	if !r.Status.Valid() {
		return domain.ErrInvalidInput("unsupported turn result status")
	}
	if r.Termination != nil {
		if err := r.Termination.ValidateStatus(r.Status); err != nil {
			return err
		}
	}
	if len(r.UsageJSON) != 0 && !json.Valid(r.UsageJSON) {
		return domain.ErrInvalidInput("turn usage must be valid JSON")
	}
	if r.ResultTruncated && r.Result == "" {
		return domain.ErrInvalidInput("truncated turn result must include a safe result")
	}
	if r.ErrorTruncated && r.Error == "" {
		return domain.ErrInvalidInput("truncated turn error must include a safe error")
	}
	if r.FinalReply && (r.Status != TurnResultSucceeded || strings.TrimSpace(r.Result) == "" || r.ResultTruncated || r.Error != "" || r.ErrorTruncated) {
		return domain.ErrInvalidInput("final reply requires a complete successful result")
	}
	return nil
}

type AgentRuntimeAdapter interface {
	Descriptor(context.Context) (AdapterDescriptor, error)
	Validate(context.Context, domain.ExecutionSpec) error
	Health(context.Context) error
	StartTurn(context.Context, TurnRequest, EventSink) (TurnHandle, error)
}

// NetworkPolicyApplier is implemented by process adapters whose child
// environment can be changed between turns. Applying a policy never mutates a
// running process; the next StartTurn observes the new policy.
type NetworkPolicyApplier interface {
	ApplyNetworkPolicy(domain.NetworkPolicy) error
}

type RuntimeIdentityVerifier interface {
	// The boolean reports a changed executable digest, which is advisory.
	// Invalid identities and changes to the Adapter/wrapper/helper remain errors.
	VerifyRuntimeIdentity(context.Context, domain.RuntimeIdentity) (bool, error)
}

// InheritNetworkEnvironment exposes the actual filtered child environment only
// inside the Worker. Callers must never log or persist its secret-bearing values.
type InheritNetworkEnvironment interface {
	InheritNetworkEnvironment() ([]string, error)
}

// NetworkProbeSource provides the current outbound transport inputs for a
// live, no-turn probe. Values are private to the Worker and never persisted.
type NetworkProbeSource interface {
	NetworkProbeEnvironment(context.Context, domain.NetworkMode) (env []string, endpoint string, err error)
}

// NetworkProbeCloner creates an isolated Adapter for candidate diagnostics.
type NetworkProbeCloner interface {
	CloneForNetworkProbe(domain.NetworkPolicy) (AgentRuntimeAdapter, error)
}

type TurnHandle interface {
	Wait(context.Context) (TurnResult, error)
	Steer(context.Context, domain.Message) error
	DecideApproval(context.Context, domain.ApprovalDecision) error
	RequestCancel(context.Context) error
}
