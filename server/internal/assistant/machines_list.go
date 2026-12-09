package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type (
	machineFact  = placementrank.MachineFact
	machineFacts = placementrank.MachineFacts
)

func known(v any) machineFact           { return placementrank.KnownFact(v) }
func unknown(reason string) machineFact { return placementrank.UnknownFact(reason) }

// machineSilentAfter: a node samples every proto.MetricEvery; with a link that looks up but nothing reported for this
// long (18 samples), it is not answering (a half-open connection), whatever the link says.
const machineSilentAfter = 3 * time.Minute

// silentNode reports a machine whose link is up but whose node has sent no sample for machineSilentAfter, counted from
// the later of its last sample and its current connection (a fresh reconnect is not silent yet), and for how long.
// A machine that never sampled is not judged: there is nothing to compare with.
func (s *Service) silentNode(d Device, sample *proto.MetricSample, now time.Time) (bool, time.Duration) {
	if !d.Reachable || sample == nil {
		return false, 0
	}
	last := time.Unix(sample.T, 0)
	if s.devs != nil {
		if c := s.devs.ConnectedAt(d.ID); c.After(last) {
			last = c
		}
	}
	silent := now.Sub(last)
	return silent > machineSilentAfter, silent
}

func (s *Service) isHubMachine(ctx context.Context, d Device, m *proto.Machine) bool {
	if d.Kind == "local" || (m != nil && m.Kind == "local") {
		return true
	}
	if d.Kind == "" && (m == nil || m.Kind == "") {
		if hubID := s.settings(ctx).MachineID; hubID != "" && s.canonical(d.ID) == s.canonical(hubID) {
			return true
		}
	}
	return false
}

func machinePlatformOS(m *proto.Machine) string   { return placementrank.PlatformOS(m) }
func machinePlatformArch(m *proto.Machine) string { return placementrank.PlatformArch(m) }

type machineResourceSnapshot struct {
	facts   machineFacts
	summary assistantwire.MachineResourceSummary
}

func (s *Service) machineNowTime() time.Time {
	if s.machineNow != nil {
		return s.machineNow()
	}
	return time.Now()
}

func (s *Service) collectMachineSnapshots(ctx context.Context, excludeSpaceSessions bool) ([]machineResourceSnapshot, bool, int, error) {
	var listed struct {
		Devices  []Device `json:"devices"`
		Complete bool     `json:"complete"`
		Others   []string `json:"others"`
	}
	if err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &listed); err != nil {
		return nil, false, 0, fmt.Errorf("machine list unavailable: %w", err)
	}
	if s.devs == nil {
		return nil, false, 0, fmt.Errorf("machine resource manager unavailable")
	}
	snaps := make([]machineResourceSnapshot, 0, len(listed.Devices))
	for _, d := range listed.Devices {
		m, sample, outdated := s.devs.MachineResources(d.ID)
		now := s.machineNowTime()
		row := machineFacts{ID: d.ID, Name: d.Name, State: "pending", StateReason: unknown("connection_pending"),
			OS: unknown("system_not_reported"), Cores: unknown("system_not_reported"),
			CPUBusyPercent: unknown("sample_not_reported"), Load: unknown("sample_not_reported"),
			MemoryAvailableBytes: unknown("sample_not_reported"), Swap: unknown("sample_not_reported"), DiskFreeBytes: unknown("sample_not_reported"),
			RxBytesPerSec: unknown("sample_not_reported"), TxBytesPerSec: unknown("sample_not_reported"),
			SampleAgeSeconds: unknown("sample_not_reported"), WorkingAgents: unknown("connection_not_available"),
			FailingLaunchers: unknown("health_not_available"), NodeOutdated: unknown("connection_not_available"), SecretFill: s.secretFillFact(d)}
		sum := assistantwire.MachineResourceSummary{
			ID:    wireids.MachineID(d.ID),
			Name:  d.Name,
			State: assistantwire.MachineResourceStatePending,
			IsHub: s.isHubMachine(ctx, d, m),
		}
		if stale, silent := s.silentNode(d, sample, now); stale {
			row.State = "unresponsive"
			row.StateReason = known(map[string]any{"category": "no_recent_report", "last_report_age_seconds": int64(silent.Seconds()),
				"detail": fmt.Sprintf("the link is up but the node has reported nothing for %s", silent.Round(time.Second))})
		} else if d.Reachable {
			row.State, row.StateReason = "online", unknown("not_applicable")
		} else if m == nil {
			row.StateReason = unknown("manager_snapshot_unavailable")
		} else if m.Error != "" {
			row.State, row.StateReason = "offline", known(map[string]string{"category": placementrank.ConnectionReason(m.Error), "detail": m.Error})
		} else if !d.Online {
			row.State, row.StateReason = "offline", unknown("no_connection_error_reported")
		}
		sum.State = assistantwire.MachineResourceState(row.State)
		sum.Online = row.State == "online"
		if m != nil {
			if osName := machinePlatformOS(m); osName != "" {
				sum.OS = &osName
			}
			if arch := machinePlatformArch(m); arch != "" {
				sum.Arch = &arch
			}
			if m.System != nil {
				os := m.System.Name
				if os == "" {
					os = m.System.OS
				}
				if os == "" {
					os = m.OS
				}
				if os != "" {
					row.OS = known(os)
				}
				if m.System.Cores > 0 {
					cores := m.System.Cores
					row.Cores = known(cores)
					sum.Cores = &cores
				}
			} else if m.OS != "" {
				row.OS = known(m.OS)
			}
			if d.Reachable && outdated != nil {
				row.NodeOutdated = known(*outdated)
			} else if d.Reachable {
				row.NodeOutdated = unknown("target_version_not_confirmed")
			}
		}
		if sample != nil {
			age := now.Sub(time.Unix(sample.T, 0)).Seconds()
			if age < 0 {
				row.SampleAgeSeconds = unknown("sample_clock_in_future")
				row.CPUBusyPercent, row.Load, row.MemoryAvailableBytes, row.Swap, row.DiskFreeBytes = unknown("sample_clock_in_future"), unknown("sample_clock_in_future"), unknown("sample_clock_in_future"), unknown("sample_clock_in_future"), unknown("sample_clock_in_future")
				row.RxBytesPerSec, row.TxBytesPerSec = unknown("sample_clock_in_future"), unknown("sample_clock_in_future")
			} else {
				ageVal := age
				row.SampleAgeSeconds = known(ageVal)
				sum.SampleAgeSeconds = &ageVal
				reason := "sample_stale"
				if age <= 30 && d.Reachable {
					reason = "metric_not_reported"
					if connected := s.devs.ConnectedAt(d.ID); !connected.IsZero() && sample.T <= connected.Unix() {
						reason = "sample_before_current_connection"
					}
				} else if age <= 30 {
					reason = "connection_not_available"
				}
				row.CPUBusyPercent, row.Load, row.MemoryAvailableBytes, row.Swap, row.DiskFreeBytes = unknown(reason), unknown(reason), unknown(reason), unknown(reason), unknown(reason)
				row.RxBytesPerSec, row.TxBytesPerSec = unknown(reason), unknown(reason)
				if reason == "metric_not_reported" {
					if sample.CPU != nil {
						v := *sample.CPU
						row.CPUBusyPercent = known(v)
						sum.CPUBusyPercent = &v
					}
					if sample.Load != nil {
						v := *sample.Load
						row.Load = known(v)
						sum.Load1M = &v
					}
					if sample.MemTotal > 0 && sample.MemUsed > 0 && sample.MemUsed <= sample.MemTotal {
						avail, total := sample.MemTotal-sample.MemUsed, sample.MemTotal
						row.MemoryAvailableBytes = known(avail)
						sum.MemoryAvailableBytes = &avail
						sum.MemoryTotalBytes = &total
					} else {
						row.MemoryAvailableBytes = unknown("memory_measurement_missing_or_ambiguous")
					}
					if sample.SwapTotal > 0 && sample.SwapUsed >= 0 && sample.SwapUsed <= sample.SwapTotal {
						row.Swap = known(map[string]int64{"used": sample.SwapUsed, "total": sample.SwapTotal})
					} else {
						row.Swap = unknown("swap_measurement_missing_or_ambiguous")
					}
					if sample.DiskTotal > 0 && sample.DiskUsed > 0 && sample.DiskUsed <= sample.DiskTotal {
						free, total := sample.DiskTotal-sample.DiskUsed, sample.DiskTotal
						row.DiskFreeBytes = known(free)
						sum.DiskFreeBytes = &free
						sum.DiskTotalBytes = &total
					} else {
						row.DiskFreeBytes = unknown("disk_measurement_missing_or_ambiguous")
					}
					if sample.BatteryPercent != nil {
						f := known(*sample.BatteryPercent)
						row.BatteryPercent = &f
						if sample.BatteryCharging != nil {
							c := known(*sample.BatteryCharging)
							row.BatteryCharging = &c
						}
					}
					if sample.TempC != nil {
						f := known(*sample.TempC)
						row.TempC = &f
					}
					row.RxBytesPerSec, sum.RxBytesPerSec = placementrank.NetworkRateFact(sample.NetRx)
					row.TxBytesPerSec, sum.TxBytesPerSec = placementrank.NetworkRateFact(sample.NetTx)
				}
			}
		}
		if d.Reachable {
			if shown, ok := s.devs.Shown(d.ID); ok && !shown.Listed {
				row.WorkingAgents = unknown("sessions_not_listed")
			} else if list, err := s.sessions(ctx, d.ID); err != nil {
				row.WorkingAgents = unknown("sessions_unavailable")
			} else {
				count := 0
				for _, c := range list {
					if !c.HiddenByDirectory() && !c.Assistant && !c.Archived && c.State == proto.StateWorking {
						if excludeSpaceSessions && (runSpace(c) != "" || identity.InSpace(c.Cwd)) {
							continue
						}
						count++
					}
				}
				row.WorkingAgents = known(count)
				sum.WorkingAgents = &count
			}
		}
		recs := s.models().HealthRecords(ctx, "", d.ID)
		loaded := s.models().HealthLoaded()
		if loaded {
			failed := make([]models.LauncherHealth, 0)
			names := make([]string, 0)
			for _, r := range recs {
				if r.Failing() {
					failed = append(failed, r)
					if name := strings.TrimSpace(r.Launcher); name != "" && !slices.Contains(names, name) {
						names = append(names, name)
					}
				}
			}
			slices.Sort(names)
			row.FailingLaunchers = known(failed)
			sum.FailingLaunchers = names
		}
		snaps = append(snaps, machineResourceSnapshot{facts: row, summary: sum})
	}
	return snaps, listed.Complete, len(listed.Others), nil
}

func (s *Service) machineHeadroom(machineID string) *assistantwire.MachinePlacementHeadroom {
	facts, managed, why := s.machineFacts(machineID)
	if !managed || why != nil {
		return nil
	}
	h, _ := s.evaluateMachineHeadroom(machineID, facts, nil, false)
	return h
}

func (s *Service) evaluateMachineHeadroom(id string, facts admissionMachineFacts, summaryWorking *int, excludeSpaces bool) (*assistantwire.MachinePlacementHeadroom, *placementrank.CandidateScore) {
	s.admission.mu.Lock()
	claims := s.admission.machineClaims[id]
	s.admission.mu.Unlock()
	fleetWorking, hasFleetWorking := 0, false
	if !excludeSpaces {
		fleetWorking, hasFleetWorking = s.workingSessions(id)
	}
	workingPtr := placementrank.ResolveWorkingCount(summaryWorking, fleetWorking, hasFleetWorking, facts.claudeProcs, excludeSpaces)
	return placementrank.BuildHeadroomAndScore(id, facts.available, facts.memTotal, facts.diskFree, facts.diskTotal, facts.diskMount, workingPtr, claims, facts.cores, facts.load1)
}

func (s *Service) machinePlacementRecommendations(ctx context.Context, snaps []machineResourceSnapshot, excludeSpaces bool) []assistantwire.MachinePlacementRecommendation {
	cfg, now := s.admissionSettings(ctx), s.placementNow()
	inputs := make([]placementrank.RecommendationInput, 0, len(snaps))
	for _, snap := range snaps {
		id := snap.facts.ID
		var h *assistantwire.MachinePlacementHeadroom
		var score *placementrank.CandidateScore
		var exclusions []placementrank.Hit
		if snap.facts.State != "online" {
			exclusions = []placementrank.Hit{placementrank.NewHit(snap.facts.State, nil)}
		} else if facts, managed, why := s.machineFacts(id); !managed {
			exclusions = []placementrank.Hit{placementrank.NewHit("no_resources", nil)}
		} else if why != nil {
			exclusions = []placementrank.Hit{placementrank.NewHit(why.Key, why.Args)}
		} else {
			h, score = s.evaluateMachineHeadroom(id, facts, snap.summary.WorkingAgents, excludeSpaces)
			if verdict, ok := s.currentPlacementMachineVerdict(id, now); ok && verdict.Level == placementMachineVerdictBlocked {
				exclusions = append(exclusions, placementrank.NewHit("machine_blocked_by_scheduler", nil))
			}
			lim := s.limitsForAt(ctx, now, id, "", "", cfg)
			if !lim.minMemoryExplicit && lim.minMemory < recommendMinMemoryBytes {
				lim.minMemory = recommendMinMemoryBytes
			}
			pl := newPlacement("auto", "report")
			s.machineViolationWith(pl, id, lim, h.InFlightClaims)
			for _, hit := range pl.candidate(id).Hits {
				exclusions = append(exclusions, placementrank.NewHit(hit.Key, hit.Args))
			}
			if len(exclusions) > 0 {
				score = nil
			}
		}
		inputs = append(inputs, placementrank.NewRecommendationInput(id, snap.facts.Name, snap.summary.IsHub, h, score, exclusions))
	}
	return placementrank.BuildRecommendations(inputs, s.lang(ctx))
}

func (s *Service) toolMachinesList(ctx context.Context) (string, error) {
	snaps, complete, excluded, err := s.collectMachineSnapshots(ctx, false)
	if err != nil {
		return "", err
	}
	rows := make([]machineFacts, 0, len(snaps))
	for _, snap := range snaps {
		rows = append(rows, snap.facts)
	}
	recs := s.machinePlacementRecommendations(ctx, snaps, false)
	out, err := json.Marshal(map[string]any{"machines": rows, "recommendations": recs, "complete": complete, "excluded_count": excluded})
	return string(out), err
}
