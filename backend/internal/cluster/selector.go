// Package cluster runs the Asterisk media node pool: node registry, health and load monitoring,
// and call distribution (round-robin, least-loaded, weighted, priority/failover) for Kamailio and
// for calls the platform originates itself (VoiceBlast, click-to-call, voice OTP).
//
// All nodes are active-active: every healthy node in a pool takes new calls. The policy only
// decides the order in which nodes are tried; the next node in the list is the failover target.
package cluster

import (
	"hash/fnv"
	"sort"
	"sync"
	"time"
)

var Pools = []string{"pbx", "callcenter", "voiceblast", "ai"}

var Algorithms = []string{"round_robin", "least_loaded", "weighted", "priority_failover"}

// DispatcherSet is the Kamailio dispatcher set id used for each pool (fallback routing).
var DispatcherSet = map[string]int{"pbx": 1, "callcenter": 2, "voiceblast": 3, "ai": 4}

type Node struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Site            string     `json:"site"`
	Pools           []string   `json:"pools"`
	SIPURI          string     `json:"sip_uri"`
	ARIURL          string     `json:"ari_url"`
	ARIUser         string     `json:"ari_user"`
	ARISecretSet    bool       `json:"ari_secret_set"`
	Weight          int        `json:"weight"`
	Priority        int        `json:"priority"`
	MaxChannels     int        `json:"max_channels"`
	State           string     `json:"state"` // active | draining | disabled
	Healthy         bool       `json:"healthy"`
	HealthReason    string     `json:"health_reason"`
	FailCount       int        `json:"fail_count"`
	ActiveChannels  int        `json:"active_channels"`
	AsteriskVersion string     `json:"asterisk_version"`
	LastCheckAt     *time.Time `json:"last_check_at"`
	LastOKAt        *time.Time `json:"last_ok_at"`
	RoutedTotal     int64      `json:"routed_total"`
	LoadPct         float64    `json:"load_pct"`
	Full            bool       `json:"full"`

	ariSecret []byte
}

func (n *Node) InPool(p string) bool {
	for _, x := range n.Pools {
		if x == p {
			return true
		}
	}
	return false
}

func (n *Node) load() float64 {
	if n.MaxChannels <= 0 {
		return 100
	}
	return float64(n.ActiveChannels) * 100 / float64(n.MaxChannels)
}

type Policy struct {
	Pool          string    `json:"pool"`
	Algorithm     string    `json:"algorithm"`
	StickyTenant  bool      `json:"sticky_tenant"`
	HighWaterPct  int       `json:"high_water_pct"`
	ResumePct     int       `json:"resume_pct"`
	MaxAttempts   int       `json:"max_attempts"`
	FailoverCodes string    `json:"failover_codes"`
	FallbackPool  *string   `json:"fallback_pool"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Selector keeps the small amount of state the algorithms need (round-robin cursor, smooth
// weighted round-robin weights, high-water hysteresis). One per API process; with several API
// processes each keeps its own cursor, which still spreads calls evenly over time.
type Selector struct {
	mu   sync.Mutex
	rr   map[string]uint64
	swrr map[string]map[string]int
	full map[string]bool
}

func NewSelector() *Selector {
	return &Selector{rr: map[string]uint64{}, swrr: map[string]map[string]int{}, full: map[string]bool{}}
}

// Clone copies the state, so a simulation does not move the live cursors.
func (s *Selector) Clone() *Selector {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := NewSelector()
	for k, v := range s.rr {
		c.rr[k] = v
	}
	for k, m := range s.swrr {
		c.swrr[k] = map[string]int{}
		for a, b := range m {
			c.swrr[k][a] = b
		}
	}
	for k, v := range s.full {
		c.full[k] = v
	}
	return c
}

// Eligible returns the nodes of a pool that may take a new call now: state active, healthy and
// below the high-water mark (with hysteresis: a full node takes calls again below resume_pct).
func (s *Selector) Eligible(p Policy, nodes []Node) []Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eligible(p, nodes)
}

func (s *Selector) eligible(p Policy, nodes []Node) []Node {
	var out []Node
	for _, n := range nodes {
		if !n.InPool(p.Pool) || n.State != "active" || !n.Healthy {
			continue
		}
		l := n.load()
		if s.full[n.ID] {
			if l < float64(p.ResumePct) {
				s.full[n.ID] = false
			}
		} else if l >= float64(p.HighWaterPct) {
			s.full[n.ID] = true
		}
		if s.full[n.ID] {
			continue
		}
		n.LoadPct = l
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// IsFull reports the hysteresis state of a node (for the monitor).
func (s *Selector) IsFull(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.full[id]
}

// Order returns the nodes to try for one new call, best first, at most p.MaxAttempts long.
// key is the tenant id when the pool is tenant-sticky.
func (s *Selector) Order(p Policy, nodes []Node, key string) []Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	el := s.eligible(p, nodes)
	if len(el) == 0 {
		return nil
	}
	var out []Node
	switch p.Algorithm {
	case "least_loaded":
		out = append(out, el...)
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].LoadPct != out[j].LoadPct {
				return out[i].LoadPct < out[j].LoadPct
			}
			return out[i].ActiveChannels < out[j].ActiveChannels
		})
	case "weighted":
		out = s.weighted(p.Pool, el)
	case "priority_failover":
		groups := map[int][]Node{}
		var prios []int
		for _, n := range el {
			if _, ok := groups[n.Priority]; !ok {
				prios = append(prios, n.Priority)
			}
			groups[n.Priority] = append(groups[n.Priority], n)
		}
		sort.Ints(prios)
		for i, pr := range prios {
			if i == 0 {
				// share the top priority group by weight; lower groups are standby, in weight order
				out = append(out, s.weighted(p.Pool, groups[pr])...)
				continue
			}
			g := groups[pr]
			sort.SliceStable(g, func(a, b int) bool { return g[a].Weight > g[b].Weight })
			out = append(out, g...)
		}
	default: // round_robin
		c := s.rr[p.Pool]
		s.rr[p.Pool] = c + 1
		start := int(c % uint64(len(el)))
		out = append(out, el[start:]...)
		out = append(out, el[:start]...)
	}
	if p.StickyTenant && key != "" {
		out = sticky(out, key)
	}
	max := p.MaxAttempts
	if max <= 0 {
		max = 3
	}
	if len(out) > max {
		out = out[:max]
	}
	return out
}

// weighted is nginx-style smooth weighted round-robin for the first pick; the rest follow by weight.
func (s *Selector) weighted(pool string, el []Node) []Node {
	cw := s.swrr[pool]
	if cw == nil {
		cw = map[string]int{}
		s.swrr[pool] = cw
	}
	total, best := 0, -1
	for i, n := range el {
		cw[n.ID] += n.Weight
		total += n.Weight
		if best < 0 || cw[n.ID] > cw[el[best].ID] {
			best = i
		}
	}
	cw[el[best].ID] -= total
	out := []Node{el[best]}
	rest := make([]Node, 0, len(el)-1)
	for i, n := range el {
		if i != best {
			rest = append(rest, n)
		}
	}
	sort.SliceStable(rest, func(a, b int) bool { return rest[a].Weight > rest[b].Weight })
	return append(out, rest...)
}

// sticky moves the tenant's home node (rendezvous hashing, weight-aware) to the front.
// Adding or removing a node only moves the tenants that hashed to that node.
func sticky(nodes []Node, key string) []Node {
	best, bestScore := -1, uint64(0)
	for i, n := range nodes {
		h := fnv.New64a()
		h.Write([]byte(key + "/" + n.ID))
		score := (h.Sum64() >> 16) * uint64(n.Weight)
		if best < 0 || score > bestScore {
			best, bestScore = i, score
		}
	}
	if best <= 0 {
		return nodes
	}
	out := []Node{nodes[best]}
	out = append(out, nodes[:best]...)
	return append(out, nodes[best+1:]...)
}
