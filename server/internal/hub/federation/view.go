package federation

import (
	"math"
	"slices"
)

// topologyView is the lock-free read-only mesh routing graph computed from
// published topology records. Root holds atomic.Pointer[TopologyView] and
// federation reads it directly without interface boxing.
type topologyView struct {
	self string
	hubs map[string]*viewHub
}

// TopologyView is the exported alias for the unexported topology view struct.
type TopologyView = topologyView

// viewHub is one hub's routing entry in a TopologyView.
type viewHub struct {
	Rec       *Record
	Reachable bool
	visit     int    // index in the route search queue
	Hops      int    // mesh links from here (0: this hub)
	RTT       int    // ms over those links; -1 when a link's is unknown
	Next      string // the direct peer the way there starts with ("" for this hub)
}

// ViewHub is the exported alias for one hub entry in a TopologyView.
type ViewHub = viewHub

// NewTopologyView constructs a TopologyView from an explicit hub map (used by
// white-box tests).
func NewTopologyView(self string, hubs map[string]*ViewHub) *TopologyView {
	return &topologyView{self: self, hubs: hubs}
}

// RecordLists reports whether r advertises hubID as a direct neighbor.
func RecordLists(r *Record, hubID string) (Neighbor, bool) {
	if r == nil {
		return Neighbor{}, false
	}
	for _, n := range r.Neighbors {
		if n.HubID == hubID {
			return n, true
		}
	}
	return Neighbor{}, false
}

// Available reports whether a topology view has been published.
func (v *topologyView) Available() bool { return v != nil }

// Self returns the local hub ID of the view.
func (v *topologyView) Self() string {
	if v == nil {
		return ""
	}
	return v.self
}

// Len returns the number of hubs tracked in the view.
func (v *topologyView) Len() int {
	if v == nil {
		return 0
	}
	return len(v.hubs)
}

// Hub returns the routing entry for id, or nil when absent.
func (v *topologyView) Hub(id string) *ViewHub {
	if v == nil {
		return nil
	}
	return v.hubs[id]
}

// AllHubs yields every hub ID and entry in the view.
func (v *topologyView) AllHubs(yield func(string, *ViewHub) bool) {
	if v == nil {
		return
	}
	for id, vh := range v.hubs {
		if !yield(id, vh) {
			return
		}
	}
}

func (v *topologyView) online(id string) *viewHub {
	if v != nil {
		if hub := v.hubs[id]; hub != nil && hub.Reachable {
			return hub
		}
	}
	return nil
}

// Reachable reports whether id is currently reachable in the topology.
func (v *topologyView) Reachable(id string) bool { return v.online(id) != nil }

// Next returns the direct peer hub ID that starts the route to id, or "" when
// id is unreachable or is this hub itself.
func (v *topologyView) Next(id string) string {
	if hub := v.online(id); hub != nil && id != v.self {
		return hub.Next
	}
	return ""
}

// RTTTo returns the measured round-trip time to id in milliseconds, or -1 when
// id is unreachable or any hop along the route has an unknown RTT.
func (v *topologyView) RTTTo(id string) int {
	if hub := v.online(id); hub != nil {
		return hub.RTT
	}
	return -1
}

// Name returns the published name of id ("" when unknown).
func (v *topologyView) Name(id string) string {
	if v != nil {
		if vh := v.hubs[id]; vh != nil && vh.Rec != nil && vh.Rec.Name != "" {
			return vh.Rec.Name
		}
	}
	return ""
}

// OnlineIDs yields the hub ID of every reachable hub in the view.
func (v *topologyView) OnlineIDs(yield func(string) bool) {
	if v != nil {
		for id, hub := range v.hubs {
			if hub != nil && hub.Reachable && !yield(id) {
				return
			}
		}
	}
}

// ReachableIDs returns all reachable hub IDs in sorted order.
func (v *topologyView) ReachableIDs() []string { return slices.Sorted(v.OnlineIDs) }

// HasCenterMember reports whether any other hub in the view reports self as its center.
func (v *topologyView) HasCenterMember(self string) bool {
	if v == nil {
		return false
	}
	for id, vh := range v.hubs {
		if id != self && vh != nil && vh.Rec != nil && vh.Rec.Center == self {
			return true
		}
	}
	return false
}

// RouteHubs returns every row of the routing picture in map order; callers sort as needed.
func (v *topologyView) RouteHubs() []RouteHub {
	if v == nil {
		return nil
	}
	out := make([]RouteHub, 0, len(v.hubs))
	for id, vh := range v.hubs {
		if vh == nil {
			continue
		}
		var name string
		if vh.Rec != nil {
			name = vh.Rec.Name
		}
		out = append(out, RouteHub{
			HubID: id, Name: name, Reachable: vh.Reachable, Hops: vh.Hops, RTT: vh.RTT,
			Next: vh.Next, Self: id == v.self,
		})
	}
	return out
}

// NewlyReachable returns the sorted IDs of other hubs reachable in v that were
// not reachable in old.
func NewlyReachable(old, v *TopologyView) []string {
	if v == nil {
		return nil
	}
	var out []string
	for id := range v.OnlineIDs {
		if id != v.self && !old.Reachable(id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// ReachableHubs returns how many hubs of the group are online, this one included.
func ReachableHubs(v *TopologyView) int {
	n := 0
	for range v.OnlineIDs {
		n++
	}
	return max(n, 1)
}

// ComputeView works out from the records (own's record plus peers') how every
// hub can be reached over symmetric neighbor links.
func ComputeView(own *Record, recs map[string]*Record) *TopologyView {
	count := len(recs)
	if recs[own.HubID] == nil {
		count++
	}
	v := &topologyView{self: own.HubID, hubs: make(map[string]*viewHub, count)}
	hubs := make([]viewHub, 1, count)
	hubs[0] = viewHub{Rec: own, Reachable: true}
	root := &hubs[0]
	v.hubs[v.self] = root
	for id, r := range recs {
		if id != v.self && r != nil {
			hubs = append(hubs, viewHub{Rec: r, Hops: -1, RTT: -1})
			v.hubs[id] = &hubs[len(hubs)-1]
		}
	}
	v.routes(root)
	return v
}

type meshPath struct {
	rtt  int
	next string
}

func (p meshPath) better(rtt int, next string) bool {
	return p.rtt < rtt || p.rtt == rtt && p.next < next
}

// Search in hop order, retaining the cheapest prefix for unknown tails and the best measured prefix for known tails.
func (v *topologyView) routes(root *viewHub) {
	type visit struct {
		hub      *viewHub
		cheapest meshPath
	}
	var small [8]visit
	queue := small[:1]
	if len(v.hubs) > len(small) {
		queue = make([]visit, 1, len(v.hubs))
	}
	queue[0].hub = root
	// On high-degree hubs, scanning the reverse edge for each neighbor is quadratic.
	var indexed map[*viewHub]map[string]int
	lookup := func(hub *viewHub, id string) (int, bool) {
		if len(hub.Rec.Neighbors) <= 8 {
			n, found := RecordLists(hub.Rec, id)
			return n.RTTMS, found
		}
		if indexed == nil {
			indexed = make(map[*viewHub]map[string]int)
		}
		edges := indexed[hub]
		if edges == nil {
			edges = make(map[string]int, len(hub.Rec.Neighbors))
			for _, n := range slices.Backward(hub.Rec.Neighbors) {
				edges[n.HubID] = n.RTTMS // the first advertisement wins
			}
			indexed[hub] = edges
		}
		rtt, found := edges[id]
		return rtt, found
	}
	for head := 0; head < len(queue); head++ {
		cur, prefix := queue[head].hub, queue[head].cheapest
		for _, edge := range cur.Rec.Neighbors {
			to := v.hubs[edge.HubID]
			if to == nil || to.Reachable && to.Hops <= cur.Hops {
				continue
			}
			reverse, ok := lookup(to, cur.Rec.HubID)
			if !ok {
				continue
			}
			forward, _ := lookup(cur, edge.HubID)
			lo, hi := min(forward, reverse), max(forward, reverse)
			weight := max(hi, 0) // one measurement suffices
			if lo > 0 {
				weight = lo + (hi-lo)/2
			}
			extend := func(rtt int, next string) meshPath {
				if cur == root {
					next = edge.HubID
				}
				return meshPath{min(rtt, math.MaxInt-weight) + weight, next}
			}
			path := extend(prefix.rtt, prefix.next)
			if !to.Reachable {
				to.Reachable, to.Hops, to.visit = true, cur.Hops+1, len(queue)
				queue = append(queue, visit{to, path})
			} else if old := queue[to.visit].cheapest; path.better(old.rtt, old.next) {
				queue[to.visit].cheapest = path
			}
			if cur.RTT >= 0 && weight > 0 {
				known := extend(cur.RTT, cur.Next)
				if to.RTT < 0 || known.better(to.RTT, to.Next) {
					to.RTT, to.Next = known.rtt, known.next
				}
			}
		}
		if cur.RTT < 0 {
			cur.Next = prefix.next
		}
	}
}
