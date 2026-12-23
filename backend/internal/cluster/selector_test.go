package cluster

import (
	"testing"
)

func nodes() []Node {
	return []Node{
		{ID: "a", Name: "ast-01", Pools: []string{"pbx", "voiceblast"}, Weight: 100, Priority: 1, MaxChannels: 100, State: "active", Healthy: true, ActiveChannels: 50},
		{ID: "b", Name: "ast-02", Pools: []string{"pbx"}, Weight: 300, Priority: 1, MaxChannels: 100, State: "active", Healthy: true, ActiveChannels: 10},
		{ID: "c", Name: "ast-03", Pools: []string{"pbx"}, Weight: 100, Priority: 2, MaxChannels: 100, State: "active", Healthy: true, ActiveChannels: 0},
		{ID: "d", Name: "ast-04", Pools: []string{"pbx"}, Weight: 100, Priority: 1, MaxChannels: 100, State: "draining", Healthy: true},
		{ID: "e", Name: "ast-05", Pools: []string{"pbx"}, Weight: 100, Priority: 1, MaxChannels: 100, State: "active", Healthy: false},
	}
}

func pol(alg string) Policy {
	return Policy{Pool: "pbx", Algorithm: alg, HighWaterPct: 95, ResumePct: 85, MaxAttempts: 3}
}

func firsts(s *Selector, p Policy, ns []Node, n int, key string) map[string]int {
	c := map[string]int{}
	for i := 0; i < n; i++ {
		out := s.Order(p, ns, key)
		c[out[0].Name]++
	}
	return c
}

func TestRoundRobinSkipsDrainingAndUnhealthy(t *testing.T) {
	c := firsts(NewSelector(), pol("round_robin"), nodes(), 300, "")
	if c["ast-01"] != 100 || c["ast-02"] != 100 || c["ast-03"] != 100 || c["ast-04"] != 0 || c["ast-05"] != 0 {
		t.Fatalf("round robin spread wrong: %v", c)
	}
}

func TestLeastLoaded(t *testing.T) {
	out := NewSelector().Order(pol("least_loaded"), nodes(), "")
	if out[0].Name != "ast-03" || out[1].Name != "ast-02" || out[2].Name != "ast-01" {
		t.Fatalf("least loaded order wrong: %v %v %v", out[0].Name, out[1].Name, out[2].Name)
	}
}

func TestWeightedShares(t *testing.T) {
	c := firsts(NewSelector(), pol("weighted"), nodes(), 500, "")
	// weights 100/300/100 of 500
	if c["ast-01"] != 100 || c["ast-02"] != 300 || c["ast-03"] != 100 {
		t.Fatalf("weighted spread wrong: %v", c)
	}
}

func TestPriorityFailover(t *testing.T) {
	s := NewSelector()
	c := firsts(s, pol("priority_failover"), nodes(), 400, "")
	if c["ast-03"] != 0 || c["ast-01"] != 100 || c["ast-02"] != 300 {
		t.Fatalf("priority group 1 should take all calls by weight: %v", c)
	}
	out := s.Order(pol("priority_failover"), nodes(), "")
	if out[len(out)-1].Name != "ast-03" {
		t.Fatalf("standby node must be the last failover target, got %v", out)
	}
	// group 1 down -> standby takes over
	ns := nodes()
	ns[0].Healthy, ns[1].Healthy = false, false
	if out := s.Order(pol("priority_failover"), ns, ""); len(out) != 1 || out[0].Name != "ast-03" {
		t.Fatalf("failover to priority 2 failed: %v", out)
	}
}

func TestHighWaterHysteresis(t *testing.T) {
	s := NewSelector()
	ns := nodes()[:2]
	ns[0].ActiveChannels = 96 // above 95 -> full
	out := s.Order(pol("round_robin"), ns, "")
	if len(out) != 1 || out[0].Name != "ast-02" {
		t.Fatalf("full node must be skipped: %v", out)
	}
	ns[0].ActiveChannels = 90 // between resume and high water: still full
	if out := s.Order(pol("round_robin"), ns, ""); len(out) != 1 {
		t.Fatalf("node must stay full until below resume: %v", out)
	}
	ns[0].ActiveChannels = 80
	if out := s.Order(pol("round_robin"), ns, ""); len(out) != 2 {
		t.Fatalf("node must take calls again below resume: %v", out)
	}
}

func TestStickyTenantStable(t *testing.T) {
	s := NewSelector()
	p := pol("round_robin")
	p.StickyTenant = true
	first := s.Order(p, nodes(), "tenant-42")[0].Name
	for i := 0; i < 20; i++ {
		if got := s.Order(p, nodes(), "tenant-42")[0].Name; got != first {
			t.Fatalf("sticky tenant moved from %s to %s", first, got)
		}
	}
}

func TestMaxAttemptsAndEmpty(t *testing.T) {
	p := pol("round_robin")
	p.MaxAttempts = 2
	if out := NewSelector().Order(p, nodes(), ""); len(out) != 2 {
		t.Fatalf("max attempts not applied: %d", len(out))
	}
	p.Pool = "ai"
	if out := NewSelector().Order(p, nodes(), ""); out != nil {
		t.Fatalf("empty pool must return nil")
	}
}
