package mcp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"openagentx/internal/domain"
)

type testAuthorization struct{}

func (testAuthorization) Authenticate(*http.Request) (domain.MCPGrant, error) {
	return domain.MCPGrant{}, nil
}
func (testAuthorization) Challenge(w http.ResponseWriter) { w.WriteHeader(401) }

func TestInvalidCallsNeverReachCommandService(t *testing.T) {
	// No repository or command service attached. Invalid messages must be
	// rejected before consulting either, even with an authenticated transport.
	s := &Server{auth: testAuthorization{}, issuer: "https://test.invalid", tools: definitions()}
	args := `"target":"pay","content":"check","intent":"query","idempotency_key":"once"`
	prefix := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"oax_dispatch","arguments":{`
	call := prefix + args + "}}}"
	wait := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"oax_wait_task","arguments":{"task_id":"task-1",`
	for name, body := range map[string]string{
		"invalid-progress":    wait + `"return_on_progress":"true"}}}`,
		"negative-sequence":   wait + `"after_activity_sequence":-1}}}`,
		"fractional-sequence": wait + `"after_activity_sequence":1.5}}}`,
		"no-id":               strings.Replace(call, `"id":1,`, "", 1),
		"duplicate":           prefix + args + `,"target":"other"}}}`,
		"unknown":             prefix + args + `,"sender_principal_id":"internal"}}}`,
		"internal":            prefix + args + `,"route_id":"route-internal"}}}`,
		"parent":              prefix + args + `,"parent_task_id":"task-1"}}}`,
		"response":            strings.Replace(call, `"id":1`, `"id":1,"result":{}`, 1),
		"batch":               "[" + call + "]",
		"trailing":            call + "{}",
		"task-wrapper":        strings.Replace(call, `"params":{`, `"params":{"task":{},`, 1),
		"approval":            strings.Replace(call, "oax_dispatch", "oax_approve", 1),
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "test")
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if !strings.Contains(rec.Body.String(), `"error":`) {
				t.Fatal(rec.Body.String())
			}
		})
	}
}
