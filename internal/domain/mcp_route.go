package domain

// MCPRoute is an authorization-bound routing receipt, not an executable
// business Task. It has no client-supplied sender, ancestry or writable status.
type MCPRoute struct {
	ID, Content, Intent, State, Explanation string
	Grant                                   MCPGrant
	Items                                   []MCPRouteItem
}

type MCPRouteItem struct {
	Target, Reason, Assignment, Key, TaskID, Failure string
	AgentVersion, ProfileVersion                     int64
}

func (r MCPRoute) Delivery(i MCPRouteItem) MCPWrite {
	return MCPWrite{Operation: "oax_dispatch", RouteID: r.ID, Target: i.Target, Intent: r.Intent, Content: i.Assignment, IdempotencyKey: i.Key}
}
