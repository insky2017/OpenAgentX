package fleet

const ConsoleTerminalLabel = "OAX 状态 Console"

// NativeTerminalLabel receives an Agent ID validated by the Fleet entrypoints.
// Identifier characters cannot introduce tmux format expressions.
func NativeTerminalLabel(agentID string) string {
	return "OAX · " + agentID + " · Codex 原生终端"
}
