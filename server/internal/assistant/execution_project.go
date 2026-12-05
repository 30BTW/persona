package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The execution identity (docs/assistant/execution-spec.md "Execution identity"): a conversation's pick, a tier's
// candidates and a logical segment are the four dimensions, the model canonical. A launcher is only the alias that runs
// a (runtime, channel) pair: a record that names one alone (an older client, `personad launch`) is translated into its
// spec once, where it comes in, and the alias and the upstream's model id are made again where a turn goes out to a
// computer (execTurnOf). A launcher no declaration stands for (a computer's own, an external adapter) is kept as it is.

// projectTiers fills, in every tier, each candidate naming a runtime or a channel: its empty dimensions as the hub
// would run them and the alias that runs them. One naming only a launcher is kept as saved (it is read as its alias's
// spec where it runs). A combination that cannot run is refused with why.
func (s *Service) projectTiers(ctx context.Context, tiers map[string]ModelTier) error {
	var d *execDecl
	for name, t := range tiers {
		list := slices.Clone(t.List())
		changed := false
		for i, c := range list {
			if c.Runtime == "" && c.Channel == "" { // a preset that names only a launcher stays as its owner saved it
				continue
			}
			if d == nil {
				decl := s.execDecl(ctx)
				d = &decl
			}
			next, err := d.projectSpec(c.Launcher, proto.ExecutionSpec{Runtime: c.Runtime, Channel: c.Channel, Model: c.Model, Effort: c.Effort}, "")
			if err != nil {
				return err
			}
			if next.launcher == c.Launcher && next.spec.Runtime == c.Runtime && next.spec.Channel == c.Channel {
				continue
			}
			list[i].Launcher, list[i].Runtime, list[i].Channel = next.launcher, next.spec.Runtime, next.spec.Channel
			changed = true
		}
		if !changed {
			continue
		}
		if len(t.Candidates) > 0 {
			t.Candidates = list
		}
		t.SetFirst(list[0])
		tiers[name] = t
	}
	return nil
}

// reprojectCandidates is list with each candidate that keeps a runtime and channel run on the alias that runs them
// now: the spec is what it runs, the launcher it was saved with only a name that may have changed since. Candidates
// without them are left as they are, and nothing is read when none has them.
func (s *Service) reprojectCandidates(ctx context.Context, list []TierCandidate) []TierCandidate {
	if !slices.ContainsFunc(list, func(c TierCandidate) bool { return c.Runtime != "" && c.Channel != "" }) {
		return list
	}
	d := s.execDecl(ctx)
	out := slices.Clone(list)
	for i, c := range out {
		if c.Runtime == "" || c.Channel == "" {
			continue
		}
		if l := d.launcherFor(c.Runtime, c.Channel); l != "" {
			out[i].Launcher = l
		}
	}
	return out
}

// projected is a record's spec and the alias that runs it.
type projected struct {
	spec     proto.ExecutionSpec
	launcher string
}

// projectSpec is the spec a record runs and its alias: with a runtime or a channel, spec with its empty dimensions
// filled as the hub would run it on machine ("" for none), refused when it cannot run or no alias runs it; with only
// a launcher, the spec that alias stands for (as given, for a launcher none stands for). The model stays as asked,
// made canonical when the channel lists it.
func (d execDecl) projectSpec(launcher string, spec proto.ExecutionSpec, machine string) (projected, error) {
	spec = spec.Trimmed()
	if spec.Runtime == "" && spec.Channel == "" {
		got, ok := d.specOfLauncher(launcher, spec.Model, spec.Effort)
		if !ok {
			if spec.Model == "default" {
				spec.Model = ""
			} // an unreported launcher has no declaration making this a real ID
			return projected{spec: spec, launcher: launcher}, nil
		}
		if got.Model != "" {
			v := d.judgeOn(got, machine, launcher, false)
			if got.Runtime == "claude" && claudePickAlias(got.Model) != "" && len(v.reasons) != 0 && v.reasons[0].code == proto.ReasonModelNotOffered {
				return projected{}, v.err()
			}
			got.Model = v.spec.Model
		}
		return projected{spec: got, launcher: launcher}, nil
	}
	v := d.resolve(spec, machine)
	if v.blocked() {
		return projected{}, v.err()
	}
	if v.launcher == "" {
		return projected{}, i18n.Err("assistant-execution.err_no_alias", i18n.Args{"runtime": v.spec.Runtime, "channel": v.spec.Channel})
	}
	return projected{spec: v.spec, launcher: v.launcher}, nil
}

// projectPick is in as the spec it runs on the conversation's computer, with the alias that runs it there
// (projectSpec): the model stays canonical, never the upstream's id.
func (s *Service) projectPick(ctx context.Context, sid, machine string, in proto.ModelPick) (proto.ModelPick, error) {
	if proto.IsExternalLauncher(in.Launcher) && strings.TrimSpace(in.Runtime) == "" && strings.TrimSpace(in.Channel) == "" {
		return in, nil
	}
	on := s.logicalExecutionMachine(ctx, s.conversationMachine(ctx, sid, machine), sid)
	d := s.execDecl(withLauncherPurpose(ctx, "assistant"))
	var launcher string
	switch {
	case in.Runtime == "" && in.Channel == "":
		launcher = in.Launcher
	case in.Channel != "":
		runtime := cmp.Or(in.Runtime, d.channels[in.Channel].Runtime)
		launcher = d.launcherFor(runtime, in.Channel)
	}
	if d.skippedOwnService[execModelScope{machine: on, launcher: launcher}] {
		if l, ok := s.managedNamed(ctx, launcher); ok {
			return in, s.ownServiceErr(ctx, s.lang(ctx), l, on)
		}
	}
	p, err := d.projectSpec(in.Launcher, proto.ExecutionSpec{Runtime: in.Runtime, Channel: in.Channel, Model: in.Model, Effort: in.Effort}, on)
	if err != nil {
		return in, err
	}
	in.Launcher, in.Runtime, in.Channel, in.Model, in.Effort = p.launcher, p.spec.Runtime, p.spec.Channel, p.spec.Model, p.spec.Effort
	return in, nil
}

// execOut is a spec as a turn on it goes out to a computer.
type execOut struct {
	turn     proto.ExecTurn
	launcher string // the alias that runs it
	folded   bool   // the effort is the wire model's suffix: the runtime gets none of its own
}

// execTurnOf is what a turn on spec goes out to a computer as: the alias that runs it, and the model id and effort the
// runtime gets, beside the spec itself (proto.ExecTurn). false when spec names no runtime and channel, no alias runs
// it, or it no longer runs (the send's own checks then answer): the record's own launcher, model and effort go out.
func (d execDecl) execTurnOf(spec proto.ExecutionSpec) (execOut, bool) {
	return d.execTurnOn(spec, "")
}

func (d execDecl) execTurnOn(spec proto.ExecutionSpec, machine string) (execOut, bool) {
	spec = spec.Trimmed()
	if spec.Runtime == "" || spec.Channel == "" {
		return execOut{}, false
	}
	v := d.judgeOn(spec, machine, "", false)
	launcher := d.launcherFor(spec.Runtime, spec.Channel)
	if launcher == "" || v.blocked() {
		return execOut{}, false
	}
	out := execOut{turn: proto.ExecTurn{Spec: v.spec, WireEffort: v.wireEffort}, launcher: launcher, folded: v.folded}
	if spec.Model != "" {
		out.turn.WireModel = v.wireModel
	} else {
		out.turn.Spec.Model = "" // the alias's own default model
	}
	return out, true
}

// withExecTurn puts the turn pick runs into p, a send's or warm's params, when pick is a spec (execTurnOf): "exec",
// and the alias as the launcher with the upstream's model and effort beside it, for a computer that reads only those.
// It is pick as it goes out: its launcher the alias, its model the upstream's id. Any other pick is returned unchanged.
func (s *Service) withExecTurn(ctx context.Context, p map[string]any, pick modelPick) modelPick {
	if pick.Runtime == "" && pick.Channel == "" {
		return pick // not a spec: nothing to project, and no declarations to read
	}
	effort, _ := p["effort"].(string)
	spec := proto.ExecutionSpec{Runtime: pick.Runtime, Channel: pick.Channel, Model: pick.Model, Effort: effort}
	var out execOut
	var ok bool
	if spec.Runtime == "claude" && claudePickAlias(spec.Model) != "" && pick.MachineID != "" {
		out, ok = s.execDecl(withLauncherPurpose(ctx, "assistant")).execTurnOn(spec, pick.MachineID)
	} else {
		out, ok = s.execDeclStored(ctx).execTurnOf(spec)
		if !ok {
			out, ok = s.execDecl(ctx).execTurnOn(spec, pick.MachineID) // a computer's own channel: its reported launchers
		}
	}
	if !ok {
		return pick
	}
	p["exec"] = out.turn
	p["launcher"], pick.Launcher = out.launcher, out.launcher
	if spec.Model == "default" && out.turn.Spec.Model == "" {
		pick.Model = ""
		delete(p, "model") // also clean a placeholder saved before normalization existed
	}
	if out.turn.WireModel != "" {
		pick.Model = out.turn.WireModel
	}
	switch {
	case out.folded:
		delete(p, "effort")
	case out.turn.WireEffort != "":
		p["effort"] = out.turn.WireEffort
	}
	return pick
}

// withBindingTurn does for a start or message that runs on launcher with model and effort (a configured purpose, a
// default, a launcher-only pick: finishModel) what withExecTurn does for a spec pick: "exec", the spec they stand
// for with its model canonical. Only an effort the channel takes as the model id's suffix changes what goes out (the
// suffixed id as the model, no effort of the runtime's own: docs/assistant/execution-spec.md "ValidateCombination"); the
// launcher, model and effort beside it are otherwise left as they are. A launcher no declaration stands for, or a
// combination that no longer runs, is left alone.
func (s *Service) withBindingTurn(ctx context.Context, p map[string]any, launcher, model, effort string) {
	d := s.execDeclStored(ctx)
	spec, ok := d.specOfLauncher(launcher, model, effort)
	if !ok && s.reportedLauncher(ctx, launcher) {
		d = s.execDecl(ctx)
		spec, ok = d.specOfLauncher(launcher, model, effort)
	}
	if !ok {
		return
	}
	out, ok := d.execTurnOf(spec)
	if !ok {
		return
	}
	p["exec"] = out.turn
	if model == "default" && out.turn.Spec.Model == "" {
		delete(p, "model")
	}
	if out.folded && out.turn.WireModel != "" {
		p["model"] = out.turn.WireModel
		delete(p, "effort")
	}
}

// specSwitchRequest is p with its spec and alias (projectSpec) on its target computer: a switch that names a runtime
// or a channel runs that spec, one that names only a launcher the spec it stands for. A switch to a launcher no
// declaration stands for (an external adapter, a computer's own) is p as it is.
func (s *Service) specSwitchRequest(ctx context.Context, p logicalSwitchRequest) (logicalSwitchRequest, error) {
	p.Launcher, p.Runtime, p.Channel = strings.TrimSpace(p.Launcher), strings.TrimSpace(p.Runtime), strings.TrimSpace(p.Channel)
	if (proto.IsExternalLauncher(p.Launcher) && p.Runtime == "" && p.Channel == "") || p.Launcher == "" && p.Runtime == "" && p.Channel == "" {
		return p, nil
	}
	on := ""
	if p.Runtime != "" || p.Channel != "" {
		on = p.MachineID
	}
	got, err := s.execDecl(ctx).projectSpec(p.Launcher, proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort}, on)
	if err != nil {
		return p, &rpc.Error{Code: CodeBadRequest, Message: err.Error(), Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	p.Launcher, p.Runtime, p.Channel, p.Model, p.Effort = got.launcher, got.spec.Runtime, got.spec.Channel, got.spec.Model, got.spec.Effort
	return p, nil
}

// withSwitchExec puts the turn a switch's target segment runs into params (assistant.segment.prepare / receipt), as
// withExecTurn does for a send: "exec", and the upstream's model and effort beside the alias.
func (s *Service) withSwitchExec(ctx context.Context, params map[string]any, p logicalSwitchRequest) {
	out, ok := s.execDecl(ctx).execTurnOn(proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort}, p.MachineID)
	if !ok {
		return
	}
	params["exec"] = out.turn
	if out.turn.WireModel != "" {
		params["model"] = out.turn.WireModel
	}
	switch {
	case out.folded:
		delete(params, "effort")
	case out.turn.WireEffort != "":
		params["effort"] = out.turn.WireEffort
	}
}

// verdicts are the catalog's verdicts on machine (proto.ExecutionCatalog.Verdicts): every pair the declarations run,
// once per model its channel lists and level it takes, else with the model and effort of the alias that runs it
// (none: the runtime's own default), worded in lang. A model no one gave levels, listed or the alias's own, takes the
// catalog's (catalogEfforts); one the catalog does not know either is judged once, at its default.
func (d execDecl) verdicts(machine string, lang i18n.Lang) []proto.CombinationVerdict {
	out := []proto.CombinationVerdict{}
	judge := func(spec proto.ExecutionSpec) {
		v := d.judge(spec, machine)
		if v.blocked() {
			v.alternatives = d.alternatives(v.spec, machine)
		}
		out = append(out, v.wire(lang))
	}
	for _, p := range d.pairs() {
		base := proto.ExecutionSpec{Runtime: p.runtime, Channel: p.channel}
		baseVerdict := d.judge(base, machine)
		if baseVerdict.blocked() {
			baseVerdict.alternatives = d.alternatives(baseVerdict.spec, machine)
			out = append(out, baseVerdict.wire(lang))
			continue
		}
		models := d.channelOn(p.channel, machine).Models
		if len(models) == 0 {
			spec := base
			if a, ok := d.alias(d.launcherFor(p.runtime, p.channel)); ok {
				spec.Model, spec.Effort = a.spec.Model, a.spec.Effort
			}
			efforts := []string{spec.Effort}
			if spec.Effort == "" {
				if known := d.catalogEfforts(p.runtime, spec.Model); len(known) > 0 {
					efforts = known
				}
			}
			for _, e := range efforts {
				spec.Effort = e
				judge(spec)
			}
			continue
		}
		for _, m := range models {
			if m.EffortWire != nil && m.EffortWire.Via == proto.EffortNone {
				spec := base
				spec.Model = m.Canonical
				judge(spec)
				continue
			}
			efforts := m.Efforts
			if len(efforts) == 0 {
				efforts = d.catalogEfforts(p.runtime, m.Canonical)
			}
			if len(efforts) == 0 {
				efforts = []string{m.DefaultEffort}
			}
			for _, e := range efforts {
				spec := base
				spec.Model, spec.Effort = m.Canonical, e
				judge(spec)
			}
		}
	}
	return out
}

// catalogEfforts are the levels the catalog knows model takes (catalogClaudeEfforts) that runtime takes too; none for a
// runtime that takes no level of its own.
func (d execDecl) catalogEfforts(runtime, model string) []string {
	rc := d.runtimes[runtime]
	if rc.EffortVia == proto.EffortNone || len(rc.Efforts) == 0 {
		return nil
	}
	return proto.ProjectEfforts(catalogClaudeEfforts(model), rc.Efforts)
}

// reportedLauncher says whether a computer's last reported launchers (the hub's copy, launchersZshrcKey) name one
// called name. Plain "claude" may be omitted from launchers.zshrc when another Claude shell launcher exists while a
// computer still reports claude_version (#4660), so "claude" falls through once any launcher snapshot exists. For other
// unknown names it lists no devices, so the node calls a start makes stay as they were.
func (s *Service) reportedLauncher(ctx context.Context, name string) bool {
	st := &s.models
	st.zshrcMu.Lock()
	seen := st.zshrc
	st.zshrcMu.Unlock()
	if seen == nil {
		if store := s.store(); store != nil {
			_, _ = memoSetting(ctx, store, launchersZshrcKey, &seen)
		}
	}
	for _, list := range seen {
		if slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name }) {
			return true
		}
	}
	return name == "claude" && len(seen) > 0
}

// projectStartSpec translates a new client's explicit dimensions at the start boundary. Clients need no alias
// catalog. finishModel carries the resulting identity in exec and drops the old runtime hint for legacy nodes.
func (s *Service) projectStartSpec(ctx context.Context, machine string, params map[string]any) error {
	runtime, _ := params["runtime"].(string)
	channel, _ := params["channel"].(string)
	runtime, channel = strings.TrimSpace(runtime), strings.TrimSpace(channel)
	if strings.TrimSpace(runtime) == "" && strings.TrimSpace(channel) == "" {
		return nil
	}
	d := s.execDecl(ctx)
	if channel == "" && (runtime == "agentsdk" || runtime == "cli") {
		return nil
	} // an older client's SDK/CLI runtime hint
	launcher, _ := params["launcher"].(string)
	model, _ := params["model"].(string)
	effort, _ := params["effort"].(string)
	pick, err := d.projectSpec(launcher, proto.ExecutionSpec{Runtime: runtime, Channel: channel, Model: model, Effort: effort}, machine)
	if err != nil {
		return err
	}
	if reqLauncher, _ := params["require_launcher"].(bool); reqLauncher && launcher != "" {
		if a, ok := d.alias(launcher); ok && a.spec.Runtime == pick.spec.Runtime && a.spec.Channel == pick.spec.Channel {
			pick.launcher = launcher
		}
	}
	params["launcher"], params["runtime"], params["channel"] = pick.launcher, pick.spec.Runtime, pick.spec.Channel
	params["agent_type"] = pick.spec.Runtime // a stale client launcher hint cannot select a different engine
	if pick.spec.Model != "" {
		params["model"] = pick.spec.Model
	} else {
		delete(params, "model")
	}
	if pick.spec.Effort != "" {
		params["effort"] = pick.spec.Effort
	} else {
		delete(params, "effort")
	}
	return nil
}

// projectConversationStart resolves an explicit conversation route before launch defaults or recovery can replace it.
func (s *Service) projectConversationStart(ctx context.Context, machine string, p StartParams) (StartParams, error) {
	p.Runtime, p.Channel = strings.TrimSpace(p.Runtime), strings.TrimSpace(p.Channel)
	if p.Runtime == "" && p.Channel == "" {
		return p, nil
	}
	pick, err := s.execDecl(ctx).projectSpec(p.Launcher, proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort}, machine)
	if err != nil {
		return p, err
	}
	p.Launcher, p.Runtime, p.Channel = pick.launcher, pick.spec.Runtime, pick.spec.Channel
	p.Model, p.Effort = pick.spec.Model, pick.spec.Effort
	p.RequireLauncher = true
	return p, nil
}
