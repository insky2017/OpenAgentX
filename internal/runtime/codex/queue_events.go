package codex

import "encoding/json"

// Only the first user input of a newly observed turn can identify an
// auto-consumed queue submission. A steer into an existing human turn cannot
// meet this condition. The RPC reader invokes match serially.
type queuedTurnEvents struct {
	threadID, clientID, prompt string
	candidate, proven          string
	seen                       map[string]bool
	identified                 chan string
}

func (q *queuedTurnEvents) match(m RPCMessage) bool {
	if m.Method != "turn/started" && m.Method != "turn/completed" && m.Method != "thread/settings/updated" && m.Method != "item/started" && m.Method != "item/completed" && m.Method != "thread/tokenUsage/updated" && len(m.ID) == 0 {
		return false
	}
	var p struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
		Turn     struct {
			ID string `json:"id"`
		} `json:"turn"`
		Item providerItem `json:"item"`
	}
	if json.Unmarshal(m.Params, &p) != nil || p.ThreadID != q.threadID {
		return false
	}
	if p.TurnID != "" && p.Turn.ID != "" && p.TurnID != p.Turn.ID {
		return false
	}
	switch m.Method {
	case "thread/settings/updated":
		return true
	case "turn/completed":
		if q.seen == nil {
			q.seen = map[string]bool{}
		}
		q.seen[p.Turn.ID] = true
		if q.candidate == p.Turn.ID {
			q.candidate = ""
		}
		return true
	case "turn/started":
		if p.Turn.ID == "" || q.seen[p.Turn.ID] {
			return false
		}
		if q.seen == nil {
			q.seen = map[string]bool{}
		}
		q.seen[p.Turn.ID] = true
		q.candidate = p.Turn.ID
		return true
	case "item/started", "item/completed":
		if q.proven == "" && q.candidate != "" && q.candidate == p.TurnID && p.Item.Type == "userMessage" {
			q.candidate = ""
			if len(m.ID) == 0 && p.Item.ID != "" && p.Item.ClientID == q.clientID && len(p.Item.Content) == 1 && p.Item.Content[0] == (providerInput{Type: "text", Text: q.prompt}) {
				q.proven = p.TurnID
				q.identified <- p.TurnID
			}
		}
	}
	id := p.TurnID
	if id == "" {
		id = p.Turn.ID
	}
	return q.proven != "" && id == q.proven
}
