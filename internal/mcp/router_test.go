package mcp

import (
	"testing"

	"openagentx/internal/domain"
	"openagentx/internal/routing"
)

func TestAutoRequiresCompleteIndependentOriginalAssignments(t *testing.T) {
	p := &domain.MCPRoute{Content: "pay: 校对账单：周一\nloyalty：校对权益", Intent: "mutation"}
	good := []routing.Candidate{{Target: "loyalty", Assignment: "loyalty：校对权益"}, {Target: "pay", Assignment: "pay: 校对账单：周一"}}
	items := assign(p, good)
	if len(items) != 2 || items[1].Assignment != "校对账单：周一" || items[0].Assignment != "校对权益" {
		t.Fatalf("altered assignments: %#v", items)
	}
	if assign(p, good[:1]) != nil {
		t.Fatal("omitted a constraint")
	}
	bad := append([]routing.Candidate(nil), good...)
	bad[0].Target, bad[1].Target = "pay", "loyalty"
	if assign(p, bad) != nil {
		t.Fatal("swapped mutation recipients")
	}
	for _, test := range []struct{ intent, one, two string }{
		{"mutation", "pay: 提交 A", "loyalty: 提交a。"},
		{"mutation", "提交账单", "更新积分"},
		{"query", "核实通知", "核实通知"},
	} {
		p.Intent = test.intent
		p.Content = test.one + "\n" + test.two
		if assign(p, []routing.Candidate{{Target: "pay", Assignment: test.one}, {Target: "loyalty", Assignment: test.two}}) != nil {
			t.Fatal("unsafe split", test)
		}
	}
	p.Content = "核实支付\n核实权益\n仅核对昨天"
	if assign(p, []routing.Candidate{{Target: "pay", Assignment: "核实支付"}, {Target: "loyalty", Assignment: "核实权益"}}) != nil {
		t.Fatal("dropped common time constraint")
	}
	if assign(p, []routing.Candidate{{Target: "pay", Assignment: "写入变更"}}) != nil {
		t.Fatal("accepted model rewrite")
	}
}
