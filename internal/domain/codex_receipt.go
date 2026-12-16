package domain

// CodexReceiptRequest is local to the owner control socket. A caller never
// supplies a provider address, prompt, answer or terminal outcome.
type CodexReceiptRequest struct {
	WorkerID    string `json:"worker_id"`
	Generation  int64  `json:"generation"`
	BackendID   string `json:"backend_id"`
	TaskID      string `json:"task_id"`
	RunID       string `json:"run_id"`
	ThreadID    string `json:"thread_id"`
	TurnID      string `json:"turn_id"`
	PID         int    `json:"pid"`
	InputSHA256 string `json:"input_sha256"`
	ReplySHA256 string `json:"reply_sha256"`
	Confirm     bool   `json:"confirm"`
}

// The server obtains this independently over the official peer-checked
// socket. Never return the body, even in a local recovery preview.
type CodexReceiptProof struct {
	ThreadID, TurnID, RunID  string
	InputSHA256, ReplySHA256 string
	Workspace                string
	Reply                    string `json:"-"`
}

type CodexReceiptResult struct {
	Recorded  bool   `json:"recorded"`
	Version   int64  `json:"version"`
	Workspace string `json:"-"`
}
