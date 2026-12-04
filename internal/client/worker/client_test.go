package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	openapi "openagentx/internal/api"
	"openagentx/internal/domain"
)

func TestBeginAttemptPreservesDomainErrorsAcrossHTTP(t *testing.T) {
	testCases := []struct {
		name       string
		statusCode int
		apiCode    string
		domainErrs []error
	}{
		{name: "unsupported", statusCode: http.StatusUnprocessableEntity, apiCode: openapi.ErrorUnsupportedCapability, domainErrs: []error{domain.ErrUnsupportedCapability}},
		{name: "collaboration-paused", statusCode: http.StatusConflict, apiCode: openapi.ErrorManagedCollaborationPaused, domainErrs: []error{domain.ErrManagedCollaborationPaused}},
		{name: "unauthorized", statusCode: http.StatusUnauthorized, apiCode: openapi.ErrorUnauthorized, domainErrs: []error{domain.ErrUnauthorized}},
		{name: "lease", statusCode: http.StatusConflict, apiCode: openapi.ErrorLeaseExpired, domainErrs: []error{domain.ErrLeaseExpired}},
		{name: "fencing", statusCode: http.StatusConflict, apiCode: openapi.ErrorFencingRejected, domainErrs: []error{domain.ErrFencingRejected}},
		{name: "stale", statusCode: http.StatusConflict, apiCode: openapi.ErrorStaleVersion, domainErrs: []error{domain.ErrStaleVersion, domain.ErrSessionGenerationConflict}},
	}
	responses := make(map[string]struct {
		statusCode int
		apiCode    string
	}, len(testCases))
	for _, testCase := range testCases {
		responses[replacePath(openapi.MailboxBeginAttemptPath, "{item-id}", testCase.name)] = struct {
			statusCode int
			apiCode    string
		}{testCase.statusCode, testCase.apiCode}
	}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		failure, ok := responses[request.URL.Path]
		if !ok || request.Method != http.MethodPost || request.Header.Get("Authorization") != "Bearer worker-token" {
			http.Error(response, "unexpected request", http.StatusInternalServerError)
			return
		}
		response.Header().Set("Content-Type", "application/json")
		response.WriteHeader(failure.statusCode)
		_ = json.NewEncoder(response).Encode(openapi.ErrorResponse{Code: failure.apiCode, Message: "fixed diagnostic"})
	}))
	defer server.Close()
	client, err := NewHTTPWorkerClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.sessionToken = "worker-token"

	allDomainErrors := []error{
		domain.ErrUnsupportedCapability, domain.ErrUnauthorized, domain.ErrLeaseExpired,
		domain.ErrFencingRejected, domain.ErrStaleVersion, domain.ErrSessionGenerationConflict,
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_, beginErr := client.BeginAttempt(context.Background(), testCase.name, openapi.BeginAttemptRequest{})
			var apiErr *APIError
			if !errors.As(beginErr, &apiErr) || apiErr.StatusCode != testCase.statusCode || apiErr.Code != testCase.apiCode {
				t.Fatalf("BeginAttempt error=%v", beginErr)
			}
			for _, target := range allDomainErrors {
				want := false
				for _, expected := range testCase.domainErrs {
					want = want || target == expected
				}
				if errors.Is(beginErr, target) != want {
					t.Fatalf("errors.Is(%v)=%v want=%v", target, errors.Is(beginErr, target), want)
				}
			}
		})
	}
}

func TestWorkerRecoveryRequiresProtocolReceipt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", http.StatusTemporaryRedirect, ""},
		{"unexpected_acknowledgement", http.StatusOK, "{}"},
		{"missing_claim_body", http.StatusOK, ""},
		{"null_claim_body", http.StatusOK, "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var redirected atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/elsewhere" {
					redirected.Add(1)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer server.Close()
			client, err := NewHTTPWorkerClient(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			client.sessionToken = "fixture"
			if strings.Contains(tc.name, "claim") {
				_, err = client.ClaimMailbox(context.Background(), openapi.ClaimRequest{WorkerInstanceID: "worker"})
			} else {
				err = client.Heartbeat(context.Background(), openapi.HeartbeatRequest{WorkerInstanceID: "worker"})
			}
			if err == nil || CanReconnect(err) || redirected.Load() != 0 {
				t.Fatalf("invalid receipt=%v redirected=%d", err, redirected.Load())
			}
		})
	}
}
