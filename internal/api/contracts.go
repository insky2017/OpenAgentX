package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const ContractVersion = "v1"

const (
	DefaultMaxRequestBodyBytes int64 = 1 << 20   // 1 MiB: HTTP entrypoint fallback & Worker API
	MaxLoginBodyBytes          int64 = 8 << 10   // 8 KiB: Web/CLI login JSON
	MaxSmallControlBodyBytes   int64 = 16 << 10  // 16 KiB: admin commands, model settings, session revoke
	MaxControlBodyBytes        int64 = 64 << 10  // 64 KiB: cancel, review, approval, network controls
	MaxAgentRegisterBodyBytes  int64 = 128 << 10 // 128 KiB: dynamic agent registration
	MaxTaskContentBodyBytes    int64 = 512 << 10 // 512 KiB: task/message/ask (fits 64 KiB escaped JSON + metadata)
	MaxInitialSessionBodyBytes int64 = 4 << 10   // 4 KiB: initial session request
)

const (
	ErrorInvalidRequest             = "INVALID_REQUEST"
	ErrorUnauthorized               = "UNAUTHORIZED"
	ErrorForbidden                  = "FORBIDDEN"
	ErrorNotFound                   = "NOT_FOUND"
	ErrorConflict                   = "CONFLICT"
	ErrorStaleVersion               = "STALE_VERSION"
	ErrorLeaseExpired               = "LEASE_EXPIRED"
	ErrorFencingRejected            = "FENCING_REJECTED"
	ErrorUnsupportedCapability      = "UNSUPPORTED_CAPABILITY"
	ErrorQueuedClaimCanceled        = "QUEUED_CLAIM_CANCELED"
	ErrorManagedCollaborationPaused = "MANAGED_COLLABORATION_PAUSED"
	ErrorBackendUnavailable         = "BACKEND_UNAVAILABLE"
	ErrorEventCursorExpired         = "EVENT_CURSOR_EXPIRED"
	ErrorCLIUnauthenticated         = "CLI_UNAUTHENTICATED"
	ErrorCLIForbidden               = "CLI_FORBIDDEN"
	ErrorInternal                   = "INTERNAL_ERROR"
)

type ErrorResponse struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	RequestID string         `json:"request_id,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
}

type CommandMeta struct {
	IdempotencyKey   string `json:"idempotency_key"`
	ExpectedVersion  int64  `json:"expected_version,omitempty"`
	ExpectedSequence int64  `json:"expected_sequence,omitempty"`
}

func (m CommandMeta) Validate(requireVersion bool) error {
	key := strings.TrimSpace(m.IdempotencyKey)
	if key == "" || len(key) > 128 || strings.ContainsAny(key, "\r\n\t") {
		return fmt.Errorf("invalid idempotency_key")
	}
	if requireVersion && m.ExpectedVersion <= 0 {
		return fmt.Errorf("expected_version must be positive")
	}
	if m.ExpectedVersion < 0 || m.ExpectedSequence < 0 {
		return fmt.Errorf("expected version and sequence cannot be negative")
	}
	return nil
}

func DecodeStrictJSON(reader io.Reader, destination any) error {
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("request body must contain exactly one JSON value")
		}
		return err
	}
	return nil
}

func IsRequestBodyTooLarge(err error) bool {
	var maxBytesErr *http.MaxBytesError
	return errors.As(err, &maxBytesErr)
}

func DecodeStrictJSONBody(w http.ResponseWriter, r *http.Request, limit int64, destination any) error {
	body := r.Body
	if body == nil {
		return io.EOF
	}
	if limit > 0 {
		body = http.MaxBytesReader(w, body, limit)
	}
	return DecodeStrictJSON(body, destination)
}

func WriteJSONDecodeError(w http.ResponseWriter, err error, badRequestMessage string) {
	if IsRequestBodyTooLarge(err) {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, badRequestMessage, http.StatusBadRequest)
}

func LimitRequestBody(limit int64, next http.Handler) http.Handler {
	if limit <= 0 || next == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

func ValidateContractVersion(version string) error {
	if version != ContractVersion {
		return fmt.Errorf("unsupported contract_version %q", version)
	}
	return nil
}
