package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Agent presets for Agents (#14672, docs/assistant/model-profiles.md "Agent presets (tiers)"): an Agent that starts
// another one (a2a_send's new Agent, dispatch_start) names a tier of the profile in use as the assistant does with
// agent_start, and reads beforehand which presets each computer can start (a2a_sessions with presets,
// dispatch_read's overview). Preset expansion itself lives solely in launch.Resolve (resolveLaunch).

// presetsWait bounds how long a list of several computers' presets waits for their launcher lists.
const presetsWait = 8 * time.Second

// computerPresets is one computer's presets as presetsOn read them, or why they could not be read.
type computerPresets struct {
	presets []workerPreset
	err     error
}

// presetsOn reads at once, by device id, the Agent presets each of machines can start where its new Agents start
// (machinePresets in its default host, as New Agent lists them), within presetsWait. No computer is asked when the
// profile in use has no tiers.
func (s *Service) presetsOn(ctx context.Context, machines []Device) map[string]computerPresets {
	out := map[string]computerPresets{}
	if p, err := s.models().ActiveTiers(ctx); err != nil || p == nil || len(p.Tiers) == 0 || len(machines) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, presetsWait)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, m := range machines {
		wg.Go(func() {
			presets, err := s.machinePresets(ctx, m.ID, models.AgentStartHost(m, ""))
			mu.Lock()
			out[m.ID] = computerPresets{presets: presets, err: err}
			mu.Unlock()
		})
	}
	wg.Wait()
	return out
}

// runs is what preset p runs on, in a line (ModelTier.runs without a permission mode, which Agent-started Agents do
// not take from a tier).
func (p workerPreset) runs() string {
	run := models.ModelTier{Launcher: p.Launcher, Model: cmp.Or(p.Model, p.ResolvedModel), Effort: cmp.Or(p.Effort, p.ResolvedEffort), Speed: p.Speed}.Runs()
	if len(p.FallbackModels) > 0 {
		run += " (fallback: " + strings.Join(p.FallbackModels, " / ") + ")"
	}
	return run
}

// writePresets puts the presets read for machine under its line in dispatch_read's overview: one line each, with
// what it runs and when to use it.
func writePresets(b *strings.Builder, read map[string]computerPresets, machine string) {
	r, ok := read[machine]
	switch {
	case !ok:
		return
	case r.err != nil:
		b.WriteString("  - its Agent presets could not be read this time\n")
		return
	}
	for _, p := range r.presets {
		fmt.Fprintf(b, "  - tier %s: %s", p.Name, p.runs())
		if p.Description != "" {
			fmt.Fprintf(b, " (%s)", p.Description)
		}
		if p.Unavailable {
			b.WriteString("; unavailable now: its launcher's latest check failed")
		}
		b.WriteString("\n")
	}
}

// a2aComputer is one computer a2a_sessions lists with presets: where a2a_send can start an Agent, the Agent
// presets it can start there, and its projected runnable runtimes/channels/models from launch.ProjectCatalog.
type a2aComputer struct {
	Machine  string                               `json:"machine_id"`
	Name     string                               `json:"name,omitempty"`
	Online   bool                                 `json:"online"`
	Presets  []workerPreset                       `json:"presets,omitempty"`
	Runtimes []assistantwire.LaunchCatalogRuntime `json:"runtimes,omitempty"`
	// Unread: the computer is online but its launcher list could not be read this time.
	Unread bool `json:"presets_unread,omitempty"`
}

// a2aComputers are the computers an a2a_send launch can go to (machine: only that one), the caller's own included,
// each with its presets and projected runnable runtimes; none while launching is switched off (agents.a2a.launch).
func (s *Service) a2aComputers(ctx context.Context, cfg assistantwire.A2AConfig, machine string) []a2aComputer {
	out := []a2aComputer{}
	if !cfg.LaunchAllowed() {
		return out
	}
	var listed, online []Device
	for _, d := range s.devices(ctx) {
		if machine != "" && d.ID != machine || !s.a2aMachineAllowed(ctx, cfg, d.ID) {
			continue
		}
		listed = append(listed, d)
		if d.Online || d.Reachable {
			online = append(online, d)
		}
	}
	read := s.presetsOn(ctx, online)
	runtimesByMachine := map[string][]assistantwire.LaunchCatalogRuntime{}
	if len(online) > 0 {
		for _, mc := range s.models().LaunchCatalog(ctx, machine) {
			runtimesByMachine[string(mc.Machine)] = mc.Runtimes
		}
	}
	for _, d := range listed {
		c := a2aComputer{Machine: d.ID, Name: d.Name, Online: d.Online || d.Reachable}
		if r, ok := read[d.ID]; ok {
			c.Presets, c.Unread = r.presets, r.err != nil
		}
		if c.Online {
			c.Runtimes = runtimesByMachine[d.ID]
		}
		out = append(out, c)
	}
	return out
}

// a2aLaunchWhere is where the phone's card for a new a2a_send launch from an assistant conversation says it goes: the
// folder, and the resolved tier/spec summary plus any launch notices.
func (s *Service) a2aLaunchWhere(ctx context.Context, launch *a2aLaunch) string {
	where := launch.CWD
	if launch.Resolved == nil {
		return where
	}
	r := *launch.Resolved
	if launch.Tier != "" {
		runs := models.ModelTier{Launcher: cmp.Or(r.LegacyLauncher, r.Runtime), Model: r.EffectiveModel(), Effort: r.Effort, Speed: r.Speed}.Runs()
		where += i18n.T(s.lang(ctx), "assistant-tools.with_tier", i18n.Args{"tier": launch.Tier, "runs": runs})
	} else if m := r.EffectiveModel(); m != "" {
		where += i18n.T(s.lang(ctx), "assistant-tools.with_model", i18n.Args{"model": m})
	}
	if note := models.FormatLaunchNotices(r, s.lang(ctx)); note != "" {
		where += " · " + note
	}
	return where
}

// dispatchRetry: messageID names a dispatch this Agent asked for already (admitDispatchA2A answers it and matches the
// tier it named then), so its tier is not resolved again.
func (s *Service) dispatchRetry(ctx context.Context, from a2aRef, messageID string) bool {
	if messageID == "" {
		return false
	}
	st, err := s.a2aStore()
	if err != nil {
		return false
	}
	row, err := st.A2ARequest(ctx, a2aSessionCaller(from).Owner, messageID)
	return err == nil && row != nil
}
