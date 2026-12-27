package managedworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const reclaimSummaryCacheTTL = 60 * time.Second

type summaryCacheEntry struct {
	report assistantwire.WorkspaceReclaimSummaryReport
	at     time.Time
}

type reclaimSummaryCache struct {
	mu    sync.Mutex
	entry *summaryCacheEntry
}

func (sc *reclaimSummaryCache) get(now time.Time) (assistantwire.WorkspaceReclaimSummaryReport, bool) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.entry == nil || now.Sub(sc.entry.at) > reclaimSummaryCacheTTL {
		return assistantwire.WorkspaceReclaimSummaryReport{}, false
	}
	rep := sc.entry.report
	rep.Cached = true
	return rep, true
}

func (sc *reclaimSummaryCache) set(rep assistantwire.WorkspaceReclaimSummaryReport, now time.Time) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.entry = &summaryCacheEntry{report: rep, at: now}
}

func (sc *reclaimSummaryCache) invalidate() {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.entry = nil
}

// ReclaimSummary collects safely reclaimable worktree counts and estimated bytes
// across online machines. Results are lightly cached to avoid repeated disk scans.
func (c Component) ReclaimSummary(ctx context.Context, mirrors storageMirrors) assistantwire.WorkspaceReclaimSummaryReport {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	devices := c.host.DeviceList(ctx)
	now := time.Now().UTC()
	out := assistantwire.WorkspaceReclaimSummaryReport{
		CollectedAt: now,
		Machines:    make([]assistantwire.WorkspaceReclaimMachineSummary, 0, len(devices)),
	}
	for _, d := range devices {
		reachable := d.Reachable || d.Online
		entry := assistantwire.WorkspaceReclaimMachineSummary{
			MachineID: wireids.MachineID(d.ID),
			Name:      d.Name,
			Reachable: reachable,
		}
		if !reachable {
			out.OfflineMachines++
			entry.Unavailable = "node_unavailable"
			out.Machines = append(out.Machines, entry)
			continue
		}
		out.OnlineMachines++
		if ctx.Err() != nil {
			entry.Unavailable = "scan_budget"
			entry.Partial = true
			out.Partial = true
			out.Machines = append(out.Machines, entry)
			continue
		}
		rep := c.storageInventory(ctx, mirrors, d.ID, "", nil)
		entry.Unavailable = rep.Unavailable
		entry.Partial = rep.Partial
		if rep.Unavailable == "" {
			out.ScannedMachines++
		}
		if rep.Partial || rep.Unavailable != "" {
			out.Partial = true
		}
		for _, item := range rep.ManagedWorktrees {
			if !isWorktreeResourceKind(item.Kind) || !item.CanReclaim || item.SkipReason != "" {
				continue
			}
			entry.WorktreeCount++
			entry.EstimatedBytes += item.EstimatedBytes
			if item.SizePartial {
				entry.SizePartial = true
			}
		}
		out.WorktreeCount += entry.WorktreeCount
		out.EstimatedBytes += entry.EstimatedBytes
		if entry.SizePartial {
			out.SizePartial = true
		}
		out.Machines = append(out.Machines, entry)
	}
	return out
}

// RunSafeWorktreeReclaim previews or executes safe reclamation across all ready
// worktrees on online machines. It never removes mirrors or object stores, and
// every item is freshly verified against the node before removal.
func (c Component) RunSafeWorktreeReclaim(ctx context.Context, mirrors storageMirrors, key *storagePreviewKey, dryRun bool) assistantwire.WorkspaceReclaimRunReport {
	ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	devices := c.host.DeviceList(ctx)
	out := assistantwire.WorkspaceReclaimRunReport{
		DryRun:   dryRun,
		Machines: make([]assistantwire.WorkspaceReclaimMachineOutcome, 0, len(devices)),
	}
	var measuredTotal int64
	var anyMeasured bool
	for _, d := range devices {
		if !d.Reachable && !d.Online {
			continue
		}
		outcome := assistantwire.WorkspaceReclaimMachineOutcome{
			MachineID: wireids.MachineID(d.ID),
			Name:      d.Name,
		}
		if ctx.Err() != nil {
			outcome.Unavailable = "execution_budget"
			out.Partial = true
			out.Machines = append(out.Machines, outcome)
			continue
		}
		rep := c.storageInventory(ctx, mirrors, d.ID, "", key)
		if rep.Unavailable != "" {
			outcome.Unavailable = rep.Unavailable
			out.Partial = true
			out.Machines = append(out.Machines, outcome)
			continue
		}
		if rep.Partial {
			out.Partial = true
		}
		var selections []proto.StorageReclaimSelection
		for _, item := range rep.ManagedWorktrees {
			if !isWorktreeResourceKind(item.Kind) || !item.CanReclaim || item.SkipReason != "" {
				continue
			}
			if dryRun {
				outcome.RemovedCount++
				outcome.EstimatedBytes += item.EstimatedBytes
				if item.SizePartial {
					out.SizePartial = true
				}
				continue
			}
			if item.PreviewToken == "" || len(selections) >= proto.StorageSelectionLimit {
				if len(selections) >= proto.StorageSelectionLimit {
					out.Partial = true
				}
				continue
			}
			selections = append(selections, proto.StorageReclaimSelection{
				ResourceID:   item.ResourceID,
				PreviewToken: item.PreviewToken,
			})
		}
		if dryRun {
			out.RemovedCount += outcome.RemovedCount
			out.EstimatedBytes += outcome.EstimatedBytes
			if outcome.RemovedCount > 0 {
				out.Machines = append(out.Machines, outcome)
			}
			continue
		}
		if len(selections) == 0 {
			continue
		}
		now := time.Now()
		var previews []storagePreview
		for _, sel := range selections {
			if p, ok := key.verify(sel, d.ID, now); ok {
				previews = append(previews, p)
			}
		}
		if len(previews) == 0 {
			continue
		}
		execRep := c.executeStorage(ctx, mirrors, d.ID, previews)
		var machineMeasured int64
		var machineHasMeasured bool
		for _, item := range execRep.Items {
			if item.Removed {
				outcome.RemovedCount++
				outcome.EstimatedBytes += item.EstimatedBytes
				if item.SizePartial {
					out.SizePartial = true
				}
				if item.FreedBytes != nil {
					machineMeasured += *item.FreedBytes
					machineHasMeasured = true
				}
				if item.ContainerRemoved && item.ContainerFreedBytes != nil {
					machineMeasured += *item.ContainerFreedBytes
					machineHasMeasured = true
				}
			} else {
				outcome.SkippedCount++
			}
		}
		if machineHasMeasured {
			v := machineMeasured
			outcome.FreedBytes = &v
			measuredTotal += machineMeasured
			anyMeasured = true
		}
		out.RemovedCount += outcome.RemovedCount
		out.SkippedCount += outcome.SkippedCount
		out.EstimatedBytes += outcome.EstimatedBytes
		out.Machines = append(out.Machines, outcome)
	}
	if anyMeasured {
		out.FreedBytes = &measuredTotal
	}
	return out
}

func decodeWorkspaceReclaimRun(body io.Reader) (assistantwire.WorkspaceReclaimRunRequest, bool) {
	var req assistantwire.WorkspaceReclaimRunRequest
	d := json.NewDecoder(body)
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		return req, false
	}
	if req.DryRun == req.Confirm {
		return req, false
	}
	return req, true
}

func writeWorkspaceReclaimSummary(w http.ResponseWriter, r *http.Request, c Component, mirrors storageMirrors, cache *reclaimSummaryCache) {
	refresh := r.URL.Query().Get("refresh") == "1"
	now := time.Now()
	if !refresh {
		if cached, ok := cache.get(now); ok {
			apierr.WriteJSON(w, cached)
			return
		}
	}
	rep := c.ReclaimSummary(r.Context(), mirrors)
	cache.set(rep, time.Now())
	apierr.WriteJSON(w, rep)
}
