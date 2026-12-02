package codexask

import "testing"

// A successful process exit alone can also describe a failed tool launch.
// These are the protocol boundaries that decide whether the CLI emits stdout.
func TestVerifiedAnswerRequiresOneCompleteMatchingTurn(t *testing.T) {
	const start = "{\"type\":\"thread.started\",\"thread_id\":\"fixture\"}\n" +
		"{\"type\":\"turn.started\"}\n"
	const message = "{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"answer\"}}\n"
	const end = "{\"type\":\"turn.completed\"}\n"
	const launchError = "{\"type\":\"item.completed\",\"item\":{\"type\":\"command_execution\",\"exit_code\":1,\"aggregated_output\":\"bwrap: launch failed\"}}\n"
	for _, tc := range []struct {
		name, events, final, want string
	}{
		{"complete", start + message + end, "answer\n", "answer"},
		{"empty final", start + message + end, "\n", ""},
		{"different final", start + message + end, "other", ""},
		{"missing completion", start + message, "answer", ""},
		{"reported turn failure", start + message + "{\"type\":\"turn.failed\"}", "answer", ""},
		{"extra terminal event", start + message + end + end, "answer", ""},
		{"sandbox launch failed", start + launchError + message + end, "answer", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := verifiedAnswer([]byte(tc.events), []byte(tc.final))
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("answer = %q, err = %v", got, err)
			}
		})
	}
}
