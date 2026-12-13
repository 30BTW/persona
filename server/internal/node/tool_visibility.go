package node

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	mcpSnapshotTTL           = 5 * time.Minute
	mcpSnapshotMaxEntries    = 64
	mcpDiscoverFlightTimeout = 15 * time.Second
	mcpPrewarmTimeout        = 10 * time.Second
	mcpPrewarmMaxFlights     = 16
)

type mcpSnapshotKey struct {
	session   string
	assistant bool
	guest     bool
	toolSet   string
	callerCwd string
	sota      bool
	sotaScene bool
	client    assistantwire.CapabilityBudgetClient
	budget    int
}

type mcpSnapshotEntry struct {
	transport uint64
	epoch     uint64
	reply     assistantwire.MCPToolsReply
	lastUsed  time.Time
	expiresAt time.Time
}

type mcpFlightKey struct {
	transport uint64
	epoch     uint64
	key       mcpSnapshotKey
}

type mcpDiscoverFlight struct {
	done chan struct{}
	res  assistantwire.MCPToolsReply
	err  error
}

type toolVisibilityCache struct {
	mu        sync.Mutex
	epoch     uint64
	transport uint64
	decisions map[string]assistantwire.ToolVisibilityDecision
	snapshots map[mcpSnapshotKey]*mcpSnapshotEntry
	flights   map[mcpFlightKey]*mcpDiscoverFlight
	now       func() time.Time
}

func (c *toolVisibilityCache) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *toolVisibilityCache) clearLocked() {
	c.decisions = nil
	c.snapshots = nil
	c.flights = nil
}

func (c *toolVisibilityCache) getSnapshotLocked(key mcpSnapshotKey, transport, epoch uint64, now time.Time) (assistantwire.MCPToolsReply, bool) {
	entry, ok := c.snapshots[key]
	if !ok {
		return assistantwire.MCPToolsReply{}, false
	}
	if entry.transport != transport || entry.epoch != epoch || !now.Before(entry.expiresAt) {
		delete(c.snapshots, key)
		return assistantwire.MCPToolsReply{}, false
	}
	entry.lastUsed = now
	return cloneMCPToolsReply(entry.reply), true
}

func (c *toolVisibilityCache) putSnapshotLocked(key mcpSnapshotKey, transport, epoch uint64, res assistantwire.MCPToolsReply, now time.Time) {
	if c.snapshots == nil {
		c.snapshots = make(map[mcpSnapshotKey]*mcpSnapshotEntry)
	}
	for k, e := range c.snapshots {
		if e.transport != transport || e.epoch != epoch || !now.Before(e.expiresAt) {
			delete(c.snapshots, k)
		}
	}
	if _, exists := c.snapshots[key]; !exists && len(c.snapshots) >= mcpSnapshotMaxEntries {
		var oldestKey mcpSnapshotKey
		var oldestTime time.Time
		first := true
		for k, e := range c.snapshots {
			if first || e.lastUsed.Before(oldestTime) {
				oldestKey, oldestTime, first = k, e.lastUsed, false
			}
		}
		if !first {
			delete(c.snapshots, oldestKey)
		}
	}
	c.snapshots[key] = &mcpSnapshotEntry{
		transport: transport,
		epoch:     epoch,
		reply:     cloneMCPToolsReply(res),
		lastUsed:  now,
		expiresAt: now.Add(mcpSnapshotTTL),
	}
}

func (c *toolVisibilityCache) evictSessionSnapshotsLocked(session string) {
	maps.DeleteFunc(c.snapshots, func(k mcpSnapshotKey, _ *mcpSnapshotEntry) bool { return k.session == session })
}

func cloneMCPToolsReply(res assistantwire.MCPToolsReply) assistantwire.MCPToolsReply {
	out := res
	out.SOTALoading = slices.Clone(res.SOTALoading)
	if res.Tools != nil {
		tools := make([]proto.Tool, len(res.Tools))
		for i, t := range res.Tools {
			t.InputSchema = bytes.Clone(t.InputSchema)
			t.Shell = slices.Clone(t.Shell)
			tools[i] = t
		}
		out.Tools = tools
	}
	if res.ToolVisibility != nil {
		v := *res.ToolVisibility
		v.Allowlist = slices.Clone(v.Allowlist)
		v.Denylist = slices.Clone(v.Denylist)
		out.ToolVisibility = &v
	}
	return out
}

func mcpSnapshotCacheableQuery(params assistantwire.MCPToolsQuery) (mcpSnapshotKey, bool) {
	session := params.SessionID.String()
	if session == "" || params.Revision != "" || params.VisibilityOnly || params.LeaderOnly || params.Guest {
		return mcpSnapshotKey{}, false
	}
	key := mcpSnapshotKey{
		session:   session,
		assistant: params.Assistant,
		guest:     params.Guest,
		toolSet:   params.ToolSet,
		callerCwd: params.CallerCwd,
		sota:      params.WithSOTASurface,
		sotaScene: params.WithSOTASurfaceScene,
	}
	if params.SOTAClient != nil {
		key.client, key.budget = params.SOTAClient.Client, params.SOTAClient.BudgetBytes
	}
	return key, true
}

func mcpSnapshotCacheableReply(res assistantwire.MCPToolsReply) bool {
	if res.Error != "" || res.Revision == "" || res.Unchanged || len(res.Tools) == 0 {
		return false
	}
	if res.ToolVisibility != nil && res.ToolVisibility.Mode == assistantwire.ToolVisibilityFailClosed {
		return false
	}
	return true
}

func init() {
	nodeRPC(assistantwire.NodeMCPVisibilityInvalidate, (*Node).invalidateToolVisibility)
}

func (n *Node) invalidateToolVisibility(_ context.Context, _ struct{}) (struct{}, error) {
	c := &n.toolVisibility
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++
	c.clearLocked()
	return struct{}{}, nil
}

// visibilityStateLocked also notices transport resumes, when the same Node and runtimes remain in use.
func (n *Node) visibilityStateLocked() (epoch uint64, transport uint64, live bool) {
	c := &n.toolVisibility
	if n.peer == nil {
		return c.epoch, c.transport, false
	}
	transport, live = n.peer.TransportEpoch()
	if !live || transport != c.transport {
		c.epoch++
		c.transport = transport
		c.clearLocked()
	}
	return c.epoch, c.transport, live
}

func (n *Node) visibilityEpochLocked() (uint64, bool) {
	epoch, _, live := n.visibilityStateLocked()
	return epoch, live
}

func (n *Node) normalizeMCPQuery(params assistantwire.MCPToolsQuery) assistantwire.MCPToolsQuery {
	if params.ToolSet == "" && params.SessionID != "" && n.assistantOrigin(params.SessionID.String()) == originAside {
		params.ToolSet = asideToolSet
	}
	return params
}

func (n *Node) runMCPDiscoverFlight(ctx context.Context, peer *rpc.Peer, params assistantwire.MCPToolsQuery, key mcpSnapshotKey, fkey mcpFlightKey, flight *mcpDiscoverFlight) {
	flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mcpDiscoverFlightTimeout)
	defer cancel()
	var res assistantwire.MCPToolsReply
	err := peer.Call(flightCtx, assistantwire.NodeMCPTools, params, &res)

	c := &n.toolVisibility
	c.mu.Lock()
	retired := c.flights[fkey] != flight
	if !retired {
		delete(c.flights, fkey)
	}
	if err == nil {
		current, curTransport, curLive := n.visibilityStateLocked()
		if !curLive || fkey.epoch != current || fkey.transport != curTransport {
			res = assistantwire.MCPToolsReply{}
			err = i18n.Err("assistant-tool_visibility.unavailable")
		} else if retired {
			// The revision-aware watcher won the race. Give earlier callers the accepted directory when
			// it covers their client variant, or let them retry without restoring the obsolete snapshot.
			var ok bool
			if res, ok = c.getSnapshotLocked(key, curTransport, current, c.nowTime()); !ok {
				err = i18n.Err("assistant-tool_visibility.unavailable")
			}
		} else if n.managerToolVisibility.Load() && (key.session != "" || params.VisibilityOnly) && res.Error == "" && res.ToolVisibility == nil {
			res = assistantwire.MCPToolsReply{}
			err = i18n.Err("assistant-tool_visibility.unavailable")
		} else {
			if key.session != "" && res.Error == "" {
				if c.decisions == nil {
					c.decisions = make(map[string]assistantwire.ToolVisibilityDecision)
				}
				c.decisions[key.session] = discoveryVisibility(res)
			}
			if mcpSnapshotCacheableReply(res) {
				c.putSnapshotLocked(key, curTransport, current, res, c.nowTime())
			}
		}
	}
	flight.res = res
	flight.err = err
	close(flight.done)
	c.mu.Unlock()
}

// prewarmMCPDiscovery starts a bounded, non-blocking tool-snapshot discovery for session so a cold cache miss
// overlaps with runtime process startup instead of counting against a runtime's MCP preload deadline.
func (n *Node) prewarmMCPDiscovery(session string, assistant bool) {
	if n == nil || session == "" {
		return
	}
	if assistant {
		session = n.canonicalAssistantSession(session)
	}
	if isGuest, _, _, _, _ := n.guestSessionInfoFast(session, ""); session == "" || isGuest {
		return
	}
	params := n.normalizeMCPQuery(assistantwire.MCPToolsQuery{
		SessionID:      wireids.SessionID(session),
		Assistant:      assistant,
		WithVisibility: true,
	})
	key, cacheable := mcpSnapshotCacheableQuery(params)
	if !cacheable {
		return
	}
	c := &n.toolVisibility
	c.mu.Lock()
	epoch, transport, live := n.visibilityStateLocked()
	if !live {
		c.mu.Unlock()
		return
	}
	if _, ok := c.getSnapshotLocked(key, transport, epoch, c.nowTime()); ok {
		c.mu.Unlock()
		return
	}
	fkey := mcpFlightKey{transport: transport, epoch: epoch, key: key}
	if c.flights[fkey] != nil || len(c.flights) >= mcpPrewarmMaxFlights {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mcpPrewarmTimeout)
		defer cancel()
		_, _ = n.discoverMCP(ctx, params)
	}()
}

func (n *Node) discoverMCP(ctx context.Context, params assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
	params = n.normalizeMCPQuery(params)
	session := params.SessionID.String()
	key, cacheable := mcpSnapshotCacheableQuery(params)

	c := &n.toolVisibility
	c.mu.Lock()
	epoch, transport, live := n.visibilityStateLocked()
	if !live {
		c.mu.Unlock()
		return assistantwire.MCPToolsReply{}, errors.New("Persona hub is not connected")
	}
	peer := n.peer
	if cacheable {
		if hit, ok := c.getSnapshotLocked(key, transport, epoch, c.nowTime()); ok {
			if session != "" && hit.Error == "" {
				if c.decisions == nil {
					c.decisions = make(map[string]assistantwire.ToolVisibilityDecision)
				}
				c.decisions[session] = discoveryVisibility(hit)
			}
			c.mu.Unlock()
			return hit, nil
		}
		fkey := mcpFlightKey{transport: transport, epoch: epoch, key: key}
		flight := c.flights[fkey]
		if flight == nil {
			if err := ctx.Err(); err != nil {
				c.mu.Unlock()
				return assistantwire.MCPToolsReply{}, err
			}
			flight = &mcpDiscoverFlight{done: make(chan struct{})}
			if c.flights == nil {
				c.flights = make(map[mcpFlightKey]*mcpDiscoverFlight)
			}
			c.flights[fkey] = flight
			go n.runMCPDiscoverFlight(ctx, peer, params, key, fkey, flight)
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return assistantwire.MCPToolsReply{}, ctx.Err()
		case <-flight.done:
			if flight.err != nil {
				return assistantwire.MCPToolsReply{}, flight.err
			}
			return cloneMCPToolsReply(flight.res), nil
		}
	}
	c.mu.Unlock()

	var res assistantwire.MCPToolsReply
	if err := peer.Call(ctx, assistantwire.NodeMCPTools, params, &res); err != nil {
		return res, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current, curTransport, curLive := n.visibilityStateLocked()
	if !curLive || epoch != current || transport != curTransport {
		return assistantwire.MCPToolsReply{}, i18n.Err("assistant-tool_visibility.unavailable")
	}
	if n.managerToolVisibility.Load() && (session != "" || params.VisibilityOnly) && res.Error == "" && res.ToolVisibility == nil {
		return assistantwire.MCPToolsReply{}, i18n.Err("assistant-tool_visibility.unavailable")
	}
	if session != "" && res.Error == "" {
		if c.decisions == nil {
			c.decisions = make(map[string]assistantwire.ToolVisibilityDecision)
		}
		c.decisions[session] = discoveryVisibility(res)
	}
	if params.Revision != "" && session != "" && !res.Unchanged {
		c.evictSessionSnapshotsLocked(session)
		if params.WithSOTASurface && params.SOTAClient != nil {
			for key := range c.flights {
				if key.key.session == session && key.key.sota {
					delete(c.flights, key)
				}
			}
		}
		if !params.VisibilityOnly && !params.LeaderOnly && !params.Guest && mcpSnapshotCacheableReply(res) {
			params.Revision = ""
			watchKey, _ := mcpSnapshotCacheableQuery(params)
			c.putSnapshotLocked(watchKey, curTransport, current, res, c.nowTime())
		}
	}
	return res, nil
}

func discoveryVisibility(res assistantwire.MCPToolsReply) assistantwire.ToolVisibilityDecision {
	if res.ToolVisibility == nil {
		// Older managers do not send a decision and have no visibility policy.
		return assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	}
	return *res.ToolVisibility
}

func (n *Node) localToolVisible(ctx context.Context, session, name string) bool {
	return n.localToolVisibleThrough(ctx, session, name, name)
}

func (n *Node) localToolVisibleThrough(ctx context.Context, session, name, authority string) bool {
	c := &n.toolVisibility
	c.mu.Lock()
	_, live := n.visibilityEpochLocked()
	decision := c.decisions[session]
	c.mu.Unlock()
	if !live {
		return false
	}
	if decision.Mode == assistantwire.ToolVisibilityOpen {
		return true
	}
	// Recheck missing, restricted and fail-closed decisions. An empty session never borrows any cached decision.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := n.discoverMCP(ctx, assistantwire.MCPToolsQuery{
		SessionID: wireids.SessionID(session), VisibilityOnly: true,
	})
	return err == nil && res.Error == "" && discoveryVisibility(res).AllowsAdapter(name, authority)
}

func toolVisibilityDenied() proto.ToolResult {
	return proto.TextResult(i18n.Err("assistant-tool_visibility.refused").Error(), true)
}
