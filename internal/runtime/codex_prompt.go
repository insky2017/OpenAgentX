package runtime

import (
	"fmt"
	"strings"
)

// CodexPrompt is shared by dispatch and receipt verification. Rebuild the
// exact frozen input, never the current role or a substring of the question.
func CodexPrompt(request TurnRequest) string {
	var b strings.Builder
	if input := request.Execution.AgentInput; input != nil {
		fmt.Fprintf(&b, "OpenAgentX frozen Agent role (profile %d, SHA-256 %s):\n%s\n\n", input.ProfileVersion, input.InstructionsSHA256, input.InstructionsContent)
	}
	fmt.Fprintf(&b, "OpenAgentX Task ID: %s\nRun ID: %s\n\n%s", request.Task.ID, request.RunAttempt.ID, request.Task.Content)
	for _, m := range request.Messages {
		if m.Content != "" {
			b.WriteString("\n\nFollow-up:\n" + m.Content)
		}
	}
	return b.String()
}
