package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
	openruntime "openagentx/internal/runtime"
)

// Golden read-model checks for inconsistent, historical or dangerous
// evidence that current transactional writers normally reject.
func TestMCPDeliveryEvidence(t *testing.T) {
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	previous := "prior reply"
	row := sqlite.MCPTaskSnapshot{
		Task: domain.Task{ID: "task", Version: 4, TargetAgentID: "quote", OrganizationID: "org", SenderPrincipalID: "owner",
			Status: domain.TaskStatusRunning, DispatchMode: domain.DispatchModeDirect, Intent: domain.TaskIntentQuery, Content: "question",
			IdempotencyKey: "input", CreatedAt: stamp, UpdatedAt: stamp, Result: &previous},
		RunID: "current", RunStatus: domain.RunAttemptStarting, RunVersion: 1,
	}
	project := func() object {
		t.Helper()
		out, err := taskProjection(row, true)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), "DO_NOT_EXPORT") {
			t.Fatal("private runtime evidence escaped")
		}
		return out
	}
	starting := project()
	if starting["execution"].(object)["phase"] != "starting" || starting["delivery"].(object)["has_result"] != false {
		t.Fatal("previous result inherited")
	}
	row.RunStatus = domain.RunAttemptRunning
	row.ActivitySequence, row.ActivityCount, row.LastActivityType = 47, 1, "run_attempt.running"
	row.LastActivityAt = now.Add(-2 * time.Minute)
	if execution(row, now)["stale"] != true || execution(row, now.Add(-time.Millisecond))["stale"] != false {
		t.Fatal("stale threshold")
	}
	row.Status, row.RunStatus = domain.TaskStatusUncertain, domain.RunAttemptSucceeded
	row.ResultJSON = `{"status":"succeeded","result":"answer","final_reply":true}`
	truncated := "partial [TRUNCATED]\n"
	row.Result = &truncated
	if out := project(); out["result_truncated"] != true || out["delivery"].(object)["final_reply_received"] != false {
		t.Fatal("task truncation marker ignored")
	}
	row.Result = nil
	row.ResultJSON = `{"status":"succeeded","result":"partial [TRUNCATED]","final_reply":true}`
	if out := project(); out["result_truncated"] != true || out["delivery"].(object)["final_reply_received"] != false {
		t.Fatal("run truncation marker ignored")
	}
	row.ResultJSON = `{"status":"succeeded","result":"answer","final_reply":true}`
	row.Intent = domain.TaskIntentMutation
	reason := "business_effect_unverified"
	row.Error = &reason
	out := project()
	if out["delivery"].(object)["final_reply_received"] != true || out["error_detail"].(object)["code"] != "BUSINESS_EFFECT_UNVERIFIED" || out["status"] != domain.TaskStatusUncertain {
		t.Fatal("unverified mutation lost its distinct delivery evidence")
	}
	row.RunStatus = domain.RunAttemptUncertain
	row.ResultJSON = `{"status":"uncertain","error":"dispatch not confirmed"}`
	row.Result = &previous
	if d := project()["delivery"].(object); d["has_result"] != false || d["final_reply_received"] != false {
		t.Fatal("previous reply escaped without receipt")
	}
	row.ReplyRecovered = true
	out = project()
	d := out["delivery"].(object)
	if d["reply_recovered"] != true || d["final_reply_received"] != true || d["has_error"] != true || out["status"] != domain.TaskStatusUncertain || *out["result"].(*string) != previous {
		t.Fatal("verified late reply lost or execution incorrectly confirmed")
	}
	row.ReplyRecovered, row.Result = false, nil
	row.Status, row.RunStatus = domain.TaskStatusCanceled, domain.RunAttemptCanceled
	row.Error = nil
	term := openruntime.NewTermination(openruntime.TerminationControlCancel, now)
	setStop := func() {
		raw, _ := json.Marshal(openruntime.TurnResult{Status: openruntime.TurnResultCanceled, Termination: term, Error: "DO_NOT_EXPORT"})
		row.ResultJSON = string(raw)
	}
	setStop()
	if project()["termination"] != nil {
		t.Fatal("control actor inferred without request")
	}
	by := "DO_NOT_EXPORT"
	row.CancelRequestedBy = &by
	if project()["termination"].(object)["actor_known"] != true {
		t.Fatal("missing control evidence")
	}
	term = openruntime.NewTermination(openruntime.TerminationUnknown, now)
	setStop()
	if project()["termination"].(object)["actor_known"] != false {
		t.Fatal("ambiguity lost")
	}
	term.Evidence = "DO_NOT_EXPORT"
	setStop()
	if bad := project(); bad["termination"] != nil || bad["error_detail"].(object)["code"] != "INVALID_RUN_RESULT" {
		t.Fatal("invalid evidence accepted")
	}
}
