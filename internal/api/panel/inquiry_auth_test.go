package panel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"openagentx/internal/api"
	"openagentx/internal/domain"
)

func TestInquiryRejectsWebOwnerAndAnonymousBeforeDispatch(t *testing.T) {
	f := newPanelIntegrationFixture(t, false)
	server := httptest.NewServer(panelIntegrationHandler(t, f))
	defer server.Close()
	before, err := f.repository.LatestJournalSequence(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	request := api.CreateTaskRequest{Meta: api.CommandMeta{IdempotencyKey: "web-inquiry"}, TargetAgentID: "quote", OrganizationID: "org-main", Intent: domain.TaskIntentQuery, Content: "read only", Inquiry: &domain.InquiryContext{}}
	resp := panelPOST(t, server.Client(), server.URL+"/api/control/v1/tasks", f.cookie, f.session.CSRFToken, request.Meta.IdempotencyKey, request, nil)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("Web owner inquiry HTTP=%d", resp.StatusCode)
	}
	resp, err = server.Client().Post(server.URL+"/api/control/v1/tasks", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous inquiry HTTP=%d", resp.StatusCode)
	}
	after, err := f.repository.LatestJournalSequence(context.Background())
	if err != nil || after != before {
		t.Fatalf("denied inquiry wrote journal: %d -> %d, %v", before, after, err)
	}
}
