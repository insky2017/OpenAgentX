package codex

import (
	"encoding/json"
	"testing"
)

// A resumed thread may have advanced. An answer from a newer native turn
// must never be attached to the unresolved OpenAgentX Run.
func TestMatchOriginalTurnAcrossCompactionAndLaterNativeActivity(t *testing.T) {
	target := RecoveryTarget{ThreadID: "thread", RunID: "run", TaskID: "task"}
	fixture := func() threadResponse {
		var read threadResponse
		read.Thread.ID = target.ThreadID
		read.Thread.Status.Type = "idle"
		read.Thread.CWD = "/project"
		read.Thread.Turns = []providerTurn{
			{ID: "first", Status: "completed", ItemsView: "full", Items: []providerItem{
				{ID: "c", Type: "contextCompaction"},
				{ID: "u", Type: "userMessage", ClientID: target.RunID, Content: []providerInput{{Type: "text", Text: "frozen input"}}},
				{ID: "p", Type: "agentMessage", Phase: "commentary", Text: "working"},
				{ID: "a", Type: "agentMessage", Phase: "final_answer", Text: "verified reply"},
			}},
			{ID: "later", Status: "completed", ItemsView: "full", Items: []providerItem{
				{ID: "x", Type: "userMessage", Content: []providerInput{{Type: "text", Text: "frozen input"}}},
				{ID: "y", Type: "agentMessage", Phase: "final_answer", Text: "other answer"},
			}},
		}
		return read
	}
	got, err := matchSharedReceipt(fixture(), "/project", target)
	if err != nil || got.TurnID != "first" || got.InputSHA256 != inputDigest("frozen input") || got.Reply != "verified reply" || got.ReplySHA256 != inputDigest(got.Reply) {
		t.Fatalf("failed to isolate one final reply: %v", err)
	}
	for name, mutate := range map[string]func(*threadResponse){
		"wrong thread":     func(r *threadResponse) { r.Thread.ID = "other" },
		"wrong workspace":  func(r *threadResponse) { r.Thread.CWD = "/elsewhere" },
		"busy":             func(r *threadResponse) { r.Thread.Status.Type = "active" },
		"incomplete":       func(r *threadResponse) { r.Thread.Turns[1].ItemsView = "summary" },
		"different client": func(r *threadResponse) { r.Thread.Turns[0].Items[1].ClientID = "unrelated" },
		"reused client id": func(r *threadResponse) { r.Thread.Turns[1].Items[0].ClientID = "run" },
		"additional input": func(r *threadResponse) {
			tr := &r.Thread.Turns[0]
			tr.Items = append(tr.Items, r.Thread.Turns[1].Items[0])
		},
		"missing final": func(r *threadResponse) { r.Thread.Turns[0].Items[3].Phase = "commentary" },
		"empty final":   func(r *threadResponse) { r.Thread.Turns[0].Items[3].Text = " " },
		"two finals":    func(r *threadResponse) { r.Thread.Turns[0].Items[2].Phase = "final_answer" },
		"unfinished":    func(r *threadResponse) { r.Thread.Turns[0].Status = "inProgress" },
		"error":         func(r *threadResponse) { r.Thread.Turns[0].Error = json.RawMessage(`{"message":"error"}`) },
	} {
		t.Run(name, func(t *testing.T) {
			r := fixture()
			mutate(&r)
			if _, e := matchSharedReceipt(r, "/project", target); e == nil {
				t.Fatal("unreliable receipt accepted")
			}
		})
	}
	for _, status := range []string{"interrupted", "failed"} {
		r := fixture()
		r.Thread.Turns[0].Status = status
		got, e := matchSharedReceipt(r, "/project", target)
		if e != nil || got.Reply != "" || got.ReplySHA256 != "" {
			t.Fatal("failed execution reported an answer")
		}
	}
	target.TurnID = "later"
	if _, err = matchSharedReceipt(fixture(), "/project", target); err == nil {
		t.Fatal("conflicting observed turn accepted")
	}
}
