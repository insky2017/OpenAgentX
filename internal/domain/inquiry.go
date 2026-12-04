package domain

// InquiryContext describes a synchronous inquiry delivered through the ordinary
// durable Task/Mailbox path. It grants no identity or execution permission.
type InquiryContext struct {
	FromAgentID string `json:"from_agent_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
}

const InquiryInstructions = "本轮为 OpenAgentX 跨域只读询问。只核查事实并作答，必要时读取源码或资料；不要修改文件、配置、服务或派发写任务。只读是提示词软约束，并非 OS 沙箱保证。需要补充信息时直接说明；最终回复给出答案及可核对依据。\n\n问题：\n"
