package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (d execDecl) launchFacts() (launch.LaunchFacts, bool) {
	built, fail := kitoutcome.Unpack(launchadapt.BuildLaunchFacts(d.factsSnapshot()))
	return built, fail == nil
}

func (d execDecl) factsSnapshot() assistantwire.LaunchFactsSnapshot {
	var snap assistantwire.LaunchFactsSnapshot
	for _, name := range slices.Sorted(maps.Keys(d.runtimes)) {
		snap.Runtimes = append(snap.Runtimes, d.runtimes[name])
	}
	for _, name := range slices.Sorted(maps.Keys(d.channels)) {
		ch := d.channels[name]
		if base, ok := d.unhydratedChannels[name]; ok {
			ch = base
		}
		snap.Channels = append(snap.Channels, ch)
	}
	for _, a := range d.aliases {
		snap.Aliases = append(snap.Aliases, proto.LauncherAlias{Launcher: a.name, Spec: a.spec})
	}
	pairs := d.pairs()
	for _, id := range slices.Sorted(maps.Keys(d.machines)) {
		mr := d.machines[id]
		snap.Machines = append(snap.Machines, mr)
		for chName, notLogged := range d.channelNotLoggedIn[id] {
			if notLogged {
				snap.NotLoggedIn = append(snap.NotLoggedIn, assistantwire.LaunchMachineFlagInput{Machine: id, Channel: chName})
			}
		}
		for _, up := range d.unhealthyPairs[id] {
			snap.Unhealthy = append(snap.Unhealthy, assistantwire.LaunchMachineFlagInput{Machine: id, Runtime: up[0], Channel: up[1]})
		}
		if !mr.Online {
			continue
		}
		for _, p := range pairs {
			if d.judge(proto.ExecutionSpec{Runtime: p.runtime, Channel: p.channel}, id).blocked() {
				continue
			}
			ch, rc := d.channelOn(p.channel, id), d.runtimes[p.runtime]
			sup := proto.ChannelSupply{Name: ch.Name, DisplayName: ch.DisplayName, Kind: ch.Kind, Runtime: ch.Runtime, Endpoints: ch.Endpoints, ModelPolicy: ch.ModelPolicy}
			for _, cm := range ch.Models {
				if len(cm.Efforts) == 0 && (cm.EffortWire == nil || cm.EffortWire.Via != proto.EffortNone) {
					cm.Efforts = d.catalogEfforts(p.runtime, cm.Canonical)
				}
				edge := proto.ChannelEdge{Tier: proto.EdgeNative}
				if ch.Kind == proto.ChannelManaged {
					if e, ok := bestEdge(rc, ch, cm); ok {
						if len(cm.Edges) == 0 && len(rc.Families) > 0 && e.Tier.Rank() < proto.EdgeBridgedExperimental.Rank() {
							if fam := proto.ModelFamily(cm, cm.Canonical); fam != "" && !slices.Contains(rc.Families, fam) {
								e.Tier = proto.EdgeBridgedExperimental
							}
						}
						edge = proto.ChannelEdge{Tier: e.Tier, WireModel: e.WireModel, EffortVia: e.EffortVia}
					}
				}
				cm.Edges = []proto.ChannelEdge{edge}
				sup.Models = append(sup.Models, cm)
			}
			snap.PairCatalogs = append(snap.PairCatalogs, assistantwire.LaunchPairCatalogInput{
				Machine: id, Runtime: p.runtime, Channel: p.channel, Supply: sup,
				Known: len(sup.Models) > 0 || proto.EffectiveModelPolicy(ch.ModelPolicy, ch.Models) == proto.ModelPolicyFixed,
			})
		}
	}
	return snap
}

func (d execDecl) catalogView(machine string, lang i18n.Lang) []assistantwire.LaunchCatalogMachine {
	facts, ok := d.launchFacts()
	if !ok {
		return []assistantwire.LaunchCatalogMachine{}
	}
	return launchadapt.LocalizeCatalog(launchadapt.WireCatalog(launchadapt.ProjectCatalog(facts, machine)), string(lang))
}

func (d execDecl) executionCatalog(machine string, lang i18n.Lang) proto.ExecutionCatalog {
	out := d.catalog(machine)
	if machine != "" {
		out.Verdicts = d.verdicts(machine, lang)
	}
	_ = d.catalogView(machine, lang)
	return out
}

func (s *Service) launchCatalog(ctx context.Context, machine string) []assistantwire.LaunchCatalogMachine {
	return s.execDecl(ctx).catalogView(strings.TrimSpace(machine), s.lang(ctx))
}

func formatLaunchRefusalFromCatalog(catalog []assistantwire.LaunchCatalogMachine, machine, runtime, channel string, lang i18n.Lang) string {
	return launchadapt.FormatRefusalFromCatalog(catalog, machine, runtime, channel, string(lang)).Text
}

func formatLaunchFailure(f launch.Fail, lang i18n.Lang, reqArgs ...string) error {
	if f == nil {
		return nil
	}
	asked, rawModel := "", ""
	if len(reqArgs) > 0 {
		asked = reqArgs[0]
	}
	if len(reqArgs) > 1 {
		rawModel = reqArgs[1]
	}
	d := launchadapt.InspectFailure(f)
	err := launchadapt.FormatFailureWithContext(f, assistantwire.LaunchFailureContext{
		Lang: string(lang), Asked: asked, RawModel: rawModel, AgentLabel: kindName(d.Runtime),
	})
	if d.Code == assistantwire.LaunchFailMachineUnavailable && d.BlockReason == "offline" {
		return fmt.Errorf("%w: %s", apierr.ErrOffline, err.Error())
	}
	return err
}

func formatLaunchNotices(r assistantwire.ResolvedLaunchWire, lang i18n.Lang) string {
	return launchadapt.FormatNoticesForReceipt(r, string(lang)).Text
}

type launchResolveReq struct {
	Draft         assistantwire.LaunchDraftInput
	DraftFn       func(assistantwire.LaunchDraftInput) kitoutcome.Of[launch.LaunchDraft, launch.Fail]
	Space         string
	SpaceDefaults *assistantwire.LaunchDefaultsInput
	Caller        assistantwire.LaunchCallerInput
	Keep          *tierKeep
	Lang          i18n.Lang
	Target        *Device
	OutAgent      *startAgent

	SkipModelDefaults, IgnorePresetPermission, AllowUnlistedMachine, AllowUnlistedExplicitLauncher, AllowManagedAgyReadonly, RequireLauncher, LauncherDefaultEffort, SkipPresenceCheck bool
}

type launchCustodyMeta struct {
	ParentKind, ParentMachine, ParentSession, Origin, A2ATaskID, TodoID string
}

func (s *Service) spaceDispatchDefaults(ctx context.Context, space string) assistantwire.LaunchDefaultsInput {
	if t, ok := s.spaceTrack(ctx, strings.TrimSpace(space)); ok && t.Config.Dispatch != nil {
		dp := t.Config.Dispatch
		return assistantwire.LaunchDefaultsInput{
			Machine: dp.Machine, Pool: dp.Pool, Workdir: dp.Workdir, Host: dp.Host,
			Runtime: dp.Runtime, Channel: dp.Channel, Launcher: dp.Launcher,
			Model: dp.Model, Effort: dp.Effort, Speed: dp.Speed, Capability: dp.Capability,
		}
	}
	return assistantwire.LaunchDefaultsInput{}
}

func (s *Service) modelStartDefaults(ctx context.Context, skipModel bool) assistantwire.LaunchDefaultsInput {
	b, err := s.resolveModel(ctx, "agent.new")
	if err != nil {
		return assistantwire.LaunchDefaultsInput{}
	}
	launcher, _ := strings.CutPrefix(b.Provider, "launcher.")
	out := assistantwire.LaunchDefaultsInput{Launcher: launcher, Effort: b.Effort, Capability: b.PermissionMode}
	if !skipModel && b.Model != "" && proto.ValidModelID(b.Model) {
		out.Model = b.Model
	}
	return out
}

func applyDeclPatch(d *execDecl, mr *proto.MachineReadiness, patch assistantwire.UnknownTargetPatch, overwriteNonManaged bool) {
	for _, rt := range patch.Runtimes {
		if _, ok := d.runtimes[rt.Runtime]; !ok && rt.Runtime != "" {
			d.runtimes[rt.Runtime] = rt
		}
		if mr != nil {
			mr.Runtimes = execAdd(mr.Runtimes, rt.Runtime)
		}
	}
	for _, ch := range patch.Channels {
		if _, ok := d.channels[ch.Name]; !ok {
			d.channels[ch.Name] = ch
		}
		if mr != nil {
			mr.Channels = execAdd(mr.Channels, ch.Name)
		}
	}
	for _, a := range patch.Aliases {
		if idx := slices.IndexFunc(d.aliases, func(x execAlias) bool { return x.name == a.Launcher }); idx < 0 {
			d.aliases = append(d.aliases, execAlias{name: a.Launcher, spec: a.Spec})
		} else if overwriteNonManaged && d.channels[d.aliases[idx].spec.Channel].Kind != proto.ChannelManaged {
			d.aliases[idx].spec = a.Spec
		}
	}
}

func (s *Service) synthesizeUnknown(ctx context.Context, d *execDecl, machine string, aliases []string) {
	hints := make([]assistantwire.UnknownAliasHint, 0, len(aliases))
	for _, raw := range aliases {
		if raw = strings.TrimSpace(raw); raw == "" || proto.IsExternalLauncher(raw) {
			continue
		}
		if existing, ok := d.alias(raw); ok {
			hints = append(hints, assistantwire.UnknownAliasHint{Name: raw, Runtime: existing.spec.Runtime})
			continue
		}
		rt := ""
		if machine != "" {
			for _, ov := range s.hello(ctx).Models.Launchers[machine] {
				if ov.Name == raw && ov.AgentType != "" && !proto.IsExternalLauncher(ov.Name) {
					rt = ov.AgentType
					break
				}
			}
			rt = cmp.Or(rt, s.lastSeenAgent(ctx, machine, raw).agent)
		}
		hints = append(hints, assistantwire.UnknownAliasHint{Name: raw, Runtime: rt})
	}
	applyDeclPatch(d, nil, launchadapt.SynthesizeUnknownPatch(hints), false)
}

func (s *Service) hydrateExecDeclTarget(
	ctx context.Context, d *execDecl, dev Device, hasDev bool, machine, host, wantModel string,
	wantRO, allowUnlisted, hasPreset bool, aliases []string,
) (list []proto.Launcher, effHost string, hostRuntime, liveKnown bool) {
	if machine == "" {
		anyUnknown := false
		for id, mr := range d.machines {
			if mr.Online && mr.Known && len(mr.Runtimes) == 0 {
				mr.Known = false
				d.machines[id] = mr
			}
			anyUnknown = anyUnknown || (mr.Online && !mr.Known)
		}
		if anyUnknown {
			s.synthesizeUnknown(ctx, d, "", aliases)
		}
		d.channels = runnableRuntimes(d.channels, d.runtimes)
		return nil, "", false, false
	}
	mr, exists := d.machines[machine]
	if !exists && hasDev {
		mr, machine, exists = proto.MachineReadiness{Machine: dev.ID, Name: dev.Name, Online: dev.Online || dev.Reachable || dev.Kind == "local"}, dev.ID, true
	}
	if !exists && (allowUnlisted || len(d.machines) == 0) {
		mr, dev, exists = proto.MachineReadiness{Machine: machine, Name: machine, Online: true}, Device{ID: machine, Name: machine, Online: true}, true
	}
	effHost = agentStartHost(dev, host)
	if exists && mr.Known && len(mr.Runtimes) == 0 && effHost == "" {
		mr.Known = false
	}
	missingAlias := slices.ContainsFunc(aliases, func(a string) bool {
		a = strings.TrimSpace(a)
		al, ok := d.alias(a)
		return a != "" && a != "claude" && !proto.IsExternalLauncher(a) && (!ok || !slices.Contains(mr.Channels, al.spec.Channel))
	})
	needLive := effHost != "" || wantModel != "" || wantRO || hasPreset || len(s.storedLaunchers(ctx)) > 0 || missingAlias ||
		slices.ContainsFunc(aliases, func(a string) bool { a = strings.TrimSpace(a); return a != "" && a != "claude" })
	if exists && needLive {
		lctx, cancel := context.WithTimeout(withLauncherStartRead(withUnhidden(ctx, aliases...)), agentStartListTimeout)
		var err error
		list, hostRuntime, liveKnown, err = s.machineLaunchersOn(lctx, machine, effHost)
		cancel()
		liveKnown = err == nil && liveKnown && (hostRuntime || slices.ContainsFunc(list, func(l proto.Launcher) bool {
			src := compat.Source(l.Source)
			return src != "persona" && src != "builtin"
		}))
		if err == nil && (len(list) > 0 || liveKnown) {
			list = s.launchersWithinScope(ctx, machine, list)
			for _, ov := range s.hello(ctx).Models.Launchers[machine] {
				if ov.Name != "" && !proto.IsExternalLauncher(ov.Name) && ov.Source != proto.ExternalLauncherSource &&
					!slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == ov.Name }) {
					list = append(list, ov.Launcher)
				}
			}
			if hostRuntime {
				mr.Runtimes, mr.Channels = nil, nil
			}
			mr.Known = liveKnown
			if d.machineChannels[machine] == nil {
				d.machineChannels[machine] = map[string]proto.ChannelSupply{}
			}
			items := make([]assistantwire.LiveLauncherInput, 0, len(list))
			for _, l := range list {
				rt := snapshotRuntime(l)
				ch, kind := snapshotChannel(l, rt)
				if existing, ok := d.alias(l.Name); l.Source == "persona" && ok {
					ch, kind = existing.spec.Channel, proto.ChannelManaged
				}
				items = append(items, assistantwire.LiveLauncherInput{Name: l.Name, Runtime: rt, Channel: ch, Kind: kind, Model: l.Model})
			}
			applyDeclPatch(d, &mr, launchadapt.ProjectLivePatch(items), true)
		} else if !liveKnown {
			mr.Known = false
		}
		d.machines[machine] = mr
	}
	if _, bare := bareModelFamily(wantModel); exists && wantModel != "" && (bare || proto.ModelFamily(proto.ChannelModel{}, wantModel) != "") {
		if d.machineChannels[machine] == nil {
			d.machineChannels[machine] = map[string]proto.ChannelSupply{}
		}
		names := slices.Clone(aliases)
		for _, l := range list {
			names = execAdd(names, l.Name)
		}
		for _, name := range names {
			name = strings.TrimSpace(name)
			a, ok := d.alias(name)
			if name == "" || proto.IsExternalLauncher(name) || !ok || len(d.machineChannels[machine][a.spec.Channel].Models) > 0 || len(d.channels[a.spec.Channel].Models) > 0 {
				continue
			}
			mctx, mcancel := context.WithTimeout(ctx, 3*time.Second)
			if effHost != "" {
				mctx = context.WithValue(mctx, launcherModelHostKey{}, effHost)
			}
			if rows, rerr := s.launcherModelRows(mctx, machine, name, false); rerr == nil && len(rows.Models) > 0 {
				sup := hydrateChannelModels(d.channels[a.spec.Channel], rows.Models)
				if rows.Locked != "" {
					sup.ModelPolicy = &proto.ModelPolicy{Mode: proto.ModelPolicyFixed}
				}
				d.machineChannels[machine][a.spec.Channel] = sup
			}
			mcancel()
		}
	}
	if exists && !mr.Known {
		d.machines[machine] = mr
		s.synthesizeUnknown(ctx, d, machine, aliases)
	}
	d.channels = runnableRuntimes(d.channels, d.runtimes)
	return list, effHost, hostRuntime, liveKnown
}

func hasCompanionInList(list []proto.Launcher) bool {
	return slices.ContainsFunc(list, func(l proto.Launcher) bool {
		return compat.Source(l.Source) == proto.HostAgy && l.Agent == "agy"
	})
}

func (s *Service) hasAgyCompanion(ctx context.Context, machine string) bool {
	if dev, ok := s.machineByName(ctx, machine); ok {
		list, known := s.launchersHere(withUnhidden(ctx, proto.HostAgy), dev.ID)
		return known && hasCompanionInList(list)
	}
	return false
}

func (s *Service) resolvedStartAgent(ctx context.Context, machine string, list []proto.Launcher, liveKnown bool, r assistantwire.ResolvedLaunchWire) startAgent {
	if r.Runtime == "unknown" {
		return startAgent{}
	}
	launcher, overrides := cmp.Or(r.LegacyLauncher, r.Runtime), s.hello(ctx).Models.Launchers[machine]
	if liveKnown {
		discovered := make([]ConfiguredLauncher, len(list))
		for i, l := range list {
			discovered[i] = ConfiguredLauncher{Launcher: l}
		}
		if a := configuredStartAgentLookup(discovered, overrides)(launcher); a.agent != "" {
			return a
		}
	}
	if managed, ok := s.managedNamed(ctx, launcher); ok {
		k := managed.AgentType()
		return startAgent{agent: k, snapshot: k, source: "persona"}
	}
	for _, ov := range overrides {
		if ov.Name == launcher && ov.AgentType != "" && ov.Source != proto.ExternalLauncherSource && !proto.IsExternalLauncher(ov.Name) {
			return startAgent{agent: ov.AgentType, snapshot: ov.AgentType, source: ov.Source, autoAccept: ov.AutoAccept, permissionModes: ov.PermissionModes}
		}
	}
	if last := s.lastSeenAgent(ctx, machine, launcher); last.agent != "" {
		return last
	}
	snap := ""
	if slices.Contains([]string{"claude", "codex", "traex", "agy"}, launcher) {
		snap = launcher
	}
	return startAgent{agent: r.Runtime, snapshot: snap}
}

// resolveLaunch is the single unified server-side pipeline: draftFrom<entry> -> launch.Resolve -> ResolvedLaunchWire.
func (s *Service) resolveLaunch(ctx context.Context, req launchResolveReq) (assistantwire.ResolvedLaunchWire, *tierPick, error) {
	lang, draftIn := cmp.Or(req.Lang, s.requestCtxLang(ctx)), req.Draft
	targetMachine, targetDev, hasTargetDev := strings.TrimSpace(draftIn.Machine), Device{}, false
	if req.Target != nil && (targetMachine == "" || req.Target.ID == targetMachine || strings.EqualFold(req.Target.Name, targetMachine)) {
		targetDev, hasTargetDev, targetMachine, draftIn.Machine = *req.Target, true, req.Target.ID, req.Target.ID
	} else if dev, ok := s.machineByName(ctx, targetMachine); targetMachine != "" && ok {
		targetDev, hasTargetDev, targetMachine, draftIn.Machine = dev, true, dev.ID, dev.ID
	} else if targetMachine == "" && req.AllowUnlistedMachine {
		targetMachine, draftIn.Machine = "_", "_"
	}
	var spaceDefs assistantwire.LaunchDefaultsInput
	if req.SpaceDefaults != nil {
		spaceDefs = *req.SpaceDefaults
	} else if req.Space != "" {
		spaceDefs = s.spaceDispatchDefaults(ctx, req.Space)
	}
	modelDefs := s.modelStartDefaults(ctx, req.SkipModelDefaults)

	var pick *tierPick
	var presetInput *assistantwire.LaunchPresetInput
	if draftIn.Preset != "" {
		picked, err := s.pickTierCandidate(ctx, draftIn.Preset, tierFacts{
			Machine: targetMachine, Launcher: strings.TrimSpace(draftIn.Launcher), Model: strings.TrimSpace(draftIn.Model), Keep: req.Keep,
		})
		if err != nil {
			return assistantwire.ResolvedLaunchWire{}, nil, err
		}
		if picked.Bypass {
			draftIn.Preset = ""
		} else {
			pick, draftIn.Preset = &picked, picked.Name
			if draftIn.Model != "" && picked.ResolvedModel != "" {
				draftIn.Model = picked.ResolvedModel
			}
			pi := launchadapt.BuildPresetInput(assistantwire.PresetMergeInput{
				Name: picked.Name, Description: picked.description, Launcher: picked.Tier.Launcher, Model: picked.Tier.Model,
				Effort: picked.Tier.Effort, Speed: picked.Tier.Speed, PermissionMode: picked.Tier.PermissionMode,
				Host: picked.Tier.StartHost(), CallerModel: draftIn.Model, IgnorePermission: req.IgnorePresetPermission,
			})
			presetInput = &pi
		}
	}

	selLauncher, selModel, presetLauncher, presetPerm := strings.TrimSpace(draftIn.Launcher), strings.TrimSpace(draftIn.Model), "", ""
	if presetInput != nil {
		presetLauncher, presetPerm = strings.TrimSpace(presetInput.Launcher), presetInput.Capability
		if selLauncher == "" {
			selLauncher, selModel = presetLauncher, cmp.Or(selModel, strings.TrimSpace(presetInput.Model))
		}
	}
	if effLauncher := cmp.Or(selLauncher, spaceDefs.Launcher, modelDefs.Launcher); proto.IsExternalLauncher(effLauncher) {
		return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("external-adapter.purpose_unsupported")
	} else if slices.ContainsFunc(s.storedLaunchers(ctx), func(sl storedLauncher) bool {
		return sl.Name == effLauncher && sl.Kind == "api" && !messagesAPI(sl.API)
	}) {
		return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-models.err_api_as_launcher")
	}

	var preloaded []Device
	if hasTargetDev {
		preloaded = []Device{targetDev}
	}
	d := s.execDeclOf(ctx, true, "", preloaded)
	wantModel := cmp.Or(selModel, spaceDefs.Model, modelDefs.Model)
	wantRO := draftIn.ReadonlyWork || draftIn.Capability == "readonly" || draftIn.LegacyPermissionMode == "plan" || modelDefs.Capability == "plan"
	aliases := []string{draftIn.Launcher, presetLauncher, spaceDefs.Launcher, modelDefs.Launcher}
	if strings.TrimSpace(draftIn.Runtime) != "" && selLauncher == "" {
		aliases = append(aliases, draftIn.Runtime)
	}
	list, effHost, hostRuntime, liveKnown := s.hydrateExecDeclTarget(
		ctx, &d, targetDev, hasTargetDev, targetMachine, strings.TrimSpace(draftIn.Host), wantModel,
		wantRO, req.AllowUnlistedMachine, presetInput != nil, aliases,
	)

	var swapNotes []assistantwire.LaunchSwapNoteInput
	targetName := firstNonEmpty(targetDev.Name, targetMachine)
	if defDesktop := cmp.Or(spaceDefs.Launcher, modelDefs.Launcher); !personStart(ctx) && selLauncher == "" && draftIn.Runtime == "" && draftIn.Channel == "" &&
		defDesktop != "" && s.desktopAppProvider(ctx, launcherProvider(defDesktop)) {
		to := launcherInsteadForFamily(targetDev, list, s.preferredReplacementKind(ctx, targetMachine, defDesktop))
		spaceDefs, modelDefs = assistantwire.LaunchDefaultsInput{}, assistantwire.LaunchDefaultsInput{Launcher: to}
		if mr, ok := d.machines[targetMachine]; ok {
			cd, ca := proto.ShellChannel(claudeDesktopLauncher), proto.ShellChannel("codex-app")
			mr.Channels = slices.DeleteFunc(mr.Channels, func(ch string) bool { return ch == cd || ch == ca })
			if !mr.Known {
				s.synthesizeUnknown(ctx, &d, targetMachine, []string{to})
			}
			d.machines[targetMachine] = mr
		}
		swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteDesktop, Machine: targetName, From: defDesktop, Model: strings.TrimSpace(draftIn.Model), Lang: string(lang)})
	}
	if hostRuntime && liveKnown && strings.TrimSpace(draftIn.Channel) == "" {
		if asked := cmp.Or(selLauncher, spaceDefs.Launcher, modelDefs.Launcher); asked == "" {
			if i := slices.IndexFunc(list, func(l proto.Launcher) bool { return compat.Source(l.Source) == effHost }); i >= 0 {
				modelDefs.Launcher = list[i].Name
			}
		} else if !slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == asked }) {
			if req.RequireLauncher || strings.TrimSpace(draftIn.Pool) != "" {
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("apierr-apierr.launcher_missing", i18n.Args{"machine": targetName, "launcher": asked})
			}
			kind := s.launcherKindOn(ctx, targetMachine, asked)
			standIn := sameKindLauncher(list, effHost, kind)
			if standIn == "" {
				var names []string
				for _, l := range list {
					if compat.Source(l.Source) == effHost {
						names = append(names, l.Name)
					}
				}
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-tasks.launcher_kind_missing", i18n.Args{
					"engine": proto.EngineNames[effHost], "machine": targetName, "launcher": asked, "kind": kindName(kind), "launchers": cmp.Or(strings.Join(names, ", "), "—"),
				})
			}
			draftIn.Launcher = standIn
			if presetInput != nil {
				presetInput.Launcher = standIn
			}
			dropped := ""
			if wantModel != "" && strings.TrimSpace(draftIn.Model) == "" && !s.launcherModelSet(ctx, targetMachine, standIn)[wantModel] && !s.isCustomModel(ctx, targetMachine, standIn, wantModel) {
				dropped, modelDefs.Model, spaceDefs.Model = wantModel, "", ""
				if presetInput != nil {
					presetInput.Model = ""
				}
			}
			swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteStandIn, From: asked, To: standIn, Text: apierr.StartInstead(lang, proto.EngineNames[effHost], targetName, &proto.StartInstead{Launcher: asked, Model: dropped}, proto.Session{Launcher: standIn})})
		}
	}
	strict := cmp.Or(strings.TrimSpace(draftIn.Launcher), presetLauncher)
	if strict == "" && req.RequireLauncher {
		strict = cmp.Or(spaceDefs.Launcher, modelDefs.Launcher)
	}
	launcherPresent := func(mr proto.MachineReadiness, name string) bool {
		a, ok := d.alias(name)
		return slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name }) || (ok && slices.Contains(mr.Channels, a.spec.Channel))
	}
	if strict != "" && targetMachine != "" && !hostRuntime {
		if scopeErr := s.launcherScopeErr(ctx, targetMachine, strict); scopeErr != nil {
			placementOf(ctx).hit(targetMachine, "launcher_missing", i18n.Args{"launcher": strict})
			return assistantwire.ResolvedLaunchWire{}, pick, scopeErr
		}
		if mr, ok := d.machines[targetMachine]; ok && mr.Known && !launcherPresent(mr, strict) {
			if req.SkipPresenceCheck || (req.AllowUnlistedExplicitLauncher && strings.TrimSpace(draftIn.Launcher) != "" && draftIn.Preset == "") {
				s.synthesizeUnknown(ctx, &d, targetMachine, []string{strict})
				if a, aok := d.alias(strict); aok {
					mr.Runtimes, mr.Channels = execAdd(mr.Runtimes, a.spec.Runtime), execAdd(mr.Channels, a.spec.Channel)
					d.machines[targetMachine] = mr
				}
			} else {
				placementOf(ctx).hit(targetMachine, "launcher_missing", i18n.Args{"launcher": strict})
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-tasks.launcher_not_on_machine", i18n.Args{
					"machine": targetName, "launcher": strict, "launchers": strings.Join(launcherNamesOn(targetDev, list), ", "),
				})
			}
		}
	} else if defL := cmp.Or(spaceDefs.Launcher, modelDefs.Launcher); defL != "" && targetMachine != "" && !hostRuntime && len(swapNotes) == 0 {
		if mr, ok := d.machines[targetMachine]; ok && (mr.Known || s.launcherScopeErr(ctx, targetMachine, defL) != nil) &&
			(!launcherPresent(mr, defL) || s.launcherScopeErr(ctx, targetMachine, defL) != nil) {
			placementOf(ctx).hit(targetMachine, "launcher_missing", i18n.Args{"launcher": defL})
			to := launcherInsteadForFamily(targetDev, list, s.preferredReplacementKind(ctx, targetMachine, defL))
			spaceDefs, modelDefs = assistantwire.LaunchDefaultsInput{}, assistantwire.LaunchDefaultsInput{Launcher: to}
			if targetDev.ClaudeVersion != "" && to == "claude" && !slices.Contains(mr.Channels, proto.NativeChannel("claude")) {
				s.synthesizeUnknown(ctx, &d, targetMachine, []string{"claude"})
				mr.Runtimes, mr.Channels = execAdd(mr.Runtimes, "claude"), execAdd(mr.Channels, proto.NativeChannel("claude"))
				d.machines[targetMachine] = mr
			}
			swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteDefault, Machine: targetName, From: defL, Model: strings.TrimSpace(draftIn.Model), Lang: string(lang)})
		}
	}

	ompNative := false
	if mr, mrok := d.machines[targetMachine]; mrok && mr.Known {
		if a, ok := d.alias("omp"); ok && a.spec.Runtime == "omp" && a.spec.Channel == proto.NativeChannel("omp") {
			ompNative = true
		}
	}
	defaultHost := proto.EngineHostsOf(targetDev.Engine).Default
	modelDefs = launchadapt.AdjustModelDefaults(assistantwire.LaunchModelDefaultsAdjustInput{
		SelectedLauncher: selLauncher, SelectedModel: selModel, DraftLauncher: draftIn.Launcher, DraftEffort: draftIn.Effort,
		DraftHost: draftIn.Host, DefaultEngineHost: defaultHost,
		OmpIsNative: ompNative, LauncherDefaultEffort: req.LauncherDefaultEffort, ModelDefaults: modelDefs,
	})

	d.channels = runnableRuntimes(d.channels, d.runtimes)
	caller := req.Caller
	caller.Ceiling = cmp.Or(strings.TrimSpace(caller.Ceiling), "full")
	caller.PromptReadonly = caller.PromptReadonly || hostRuntime
	hasCompanion := liveKnown && hasCompanionInList(list)
	if !caller.PromptReadonly && targetMachine != "" && !proto.IsEngineHost(strings.TrimSpace(draftIn.Host)) {
		exp := cmp.Or(strings.TrimSpace(draftIn.Launcher), presetLauncher, spaceDefs.Launcher, modelDefs.Launcher)
		a, ok := d.alias(exp)
		if strings.TrimSpace(draftIn.Runtime) == "agy" || exp == "agy" || (ok && a.spec.Runtime == "agy") {
			if !liveKnown {
				hasCompanion = s.hasAgyCompanion(ctx, targetMachine)
			}
			_, managed := s.managedNamed(ctx, exp)
			nonTerminal := managed || slices.ContainsFunc(list, func(l proto.Launcher) bool {
				return l.Name == exp && !isTerminalLauncherSource(l.Source, l.Agent)
			})
			caller.PromptReadonly = hasCompanion || (req.AllowManagedAgyReadonly && nonTerminal)
		}
	}

	snap := d.factsSnapshot()
	snap.EffectiveHost, snap.DeferNoModeExplicitEffort = cmp.Or(strings.TrimSpace(draftIn.Host), defaultHost), personStart(ctx)
	snap.Preset, snap.SpaceDefaults, snap.ModelDefaults, snap.Caller = presetInput, spaceDefs, modelDefs, caller
	wire, rf := kitoutcome.Unpack(launchadapt.ResolveDraft(req.DraftFn, assistantwire.LaunchResolveInput{
		Draft: draftIn, Facts: snap, SwapNotes: swapNotes, PresetPerm: presetPerm,
		SetCompanion: !personStart(ctx) && !proto.IsEngineHost(strings.TrimSpace(draftIn.Host)) && hasCompanion,
	}))
	if rf != nil {
		return assistantwire.ResolvedLaunchWire{}, pick, formatLaunchFailure(rf, lang, draftIn.Launcher, draftIn.Model)
	}
	if req.OutAgent != nil {
		*req.OutAgent = s.resolvedStartAgent(ctx, targetMachine, list, liveKnown, wire)
	}
	return wire, pick, nil
}

func (s *Service) applyResolvedToParams(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any) {
	launcher := r.ApplyToParams(params, permissionModeSupported(r.Runtime, 0, r.LegacyMode))
	if launcher == "" {
		return
	}
	b := ModelBinding{Provider: launcherProvider(launcher), Model: r.EffectiveModel()}
	if r.WireEffort != "" && !r.Folded {
		b.Effort = r.WireEffort
	}
	if rawOrch, ok := params["orchestrator"]; ok && rawOrch != nil {
		if orch, err := parseOrchestratorParam(rawOrch); err == nil && orch != nil {
			b.Orchestrator = orch.Value()
		}
	}
	s.stampBindingFingerprints(ctx, params, b)
}

func (s *Service) startResolved(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody launchCustodyMeta) (proto.Session, error) {
	s.applyResolvedToParams(ctx, r, params)
	mid, companion := string(r.Machine), r.Host == "companion"
	if r.Runtime == "agy" && params["host"] == nil && s.hasAgyCompanion(ctx, mid) {
		params["host"], companion = proto.HostAgy, true
	}
	var res struct {
		Session proto.Session `json:"session"`
	}
	err := s.call(ctx, mid, DeviceSessionStart, params, &res)
	if companionAway(err, companion) && params["permission_mode"] != "plan" {
		delete(params, "host")
		s.logf("startResolved: Antigravity companion offline on %s; retrying on default host", mid)
		err = s.call(ctx, mid, DeviceSessionStart, params, &res)
	}
	if err == nil && res.Session.SessionID != "" {
		s.recordCustodyResolvedLaunch(ctx, mid, res.Session.SessionID, r, custody)
	}
	return res.Session, err
}

func (s *Service) recordCustodyResolvedLaunch(ctx context.Context, machine, session string, r assistantwire.ResolvedLaunchWire, meta launchCustodyMeta) {
	if machine == "" || session == "" {
		return
	}
	machine, cp := s.canonical(machine), r
	s.fleet.subagentsMu.Lock()
	if s.fleet.subagents == nil {
		s.fleet.subagents = map[[2]string]subagentLink{}
	}
	key := [2]string{machine, session}
	cur := s.fleet.subagents[key]
	cur.ResolvedLaunch, cur.Origin, cur.A2ATaskID = &cp, cmp.Or(cur.Origin, meta.Origin), cmp.Or(cur.A2ATaskID, meta.A2ATaskID)
	if cur.ParentSession == "" && meta.ParentSession != "" {
		cur.ParentMachine, cur.ParentSession = meta.ParentMachine, meta.ParentSession
	}
	s.fleet.subagents[key] = cur
	s.fleet.subagentsMu.Unlock()
	raw, err := json.Marshal(r)
	if meta.ParentSession == "" || err != nil {
		return
	}
	kind := cmp.Or(meta.ParentKind, db.CustodyParentConversation)
	if meta.ParentKind == "" && meta.ParentMachine != "" {
		kind = db.CustodyParentAgent
	}
	s.noteCustody(ctx, db.CustodyRow{
		ChildMachine: machine, ChildSession: session, ParentKind: kind, ParentMachine: meta.ParentMachine,
		ParentSession: meta.ParentSession, Origin: meta.Origin, A2ATaskID: meta.A2ATaskID, TodoID: meta.TodoID, ResolvedLaunch: raw,
	})
}

func (s *Service) resolvedLaunchFor(ctx context.Context, machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
	if machine == "" || session == "" {
		return assistantwire.ResolvedLaunchWire{}, false
	}
	machine = s.canonical(machine)
	if st, ok := s.store().(custodyStore); ok && st != nil {
		if row, err := st.Custody(ctx, machine, session); err == nil && row != nil && len(row.ResolvedLaunch) > 0 {
			var out assistantwire.ResolvedLaunchWire
			if json.Unmarshal(row.ResolvedLaunch, &out) == nil && out.Runtime != "" {
				return out, true
			}
		}
	}
	s.fleet.subagentsMu.RLock()
	link, ok := s.fleet.subagents[[2]string{machine, session}]
	s.fleet.subagentsMu.RUnlock()
	if ok && link.ResolvedLaunch != nil && link.ResolvedLaunch.Runtime != "" {
		return *link.ResolvedLaunch, true
	}
	return assistantwire.ResolvedLaunchWire{}, false
}

func (s *Service) resolveA2ALaunch(ctx context.Context, cfg assistantwire.A2AConfig, caller, to a2aRef, contextID string, launch *a2aLaunch) error {
	dev, ok := s.machineByName(ctx, to.Machine)
	if launch == nil || to.Session != "" || contextID != "" || !ok || dev.ID != to.Machine || !s.a2aMachineAllowed(ctx, cfg, to.Machine) || !cfg.LaunchAllowed() {
		return nil
	}
	ceiling, reqPerm, reqCap := "readonly", strings.TrimSpace(launch.PermissionMode), strings.TrimSpace(launch.Capability)
	if reqPerm != "" {
		mode, err := s.a2aLaunchPermissionMode(ctx, caller, reqPerm)
		if err != nil {
			return err
		}
		launch.PermissionMode, reqPerm = mode, mode
	}
	if want := cmp.Or(reqCap, reqPerm); want != "" && want != "plan" && want != "readonly" {
		if _, err := s.a2aLaunchPermissionMode(ctx, caller, want); err == nil {
			ceiling = "full"
		}
	} else if _, err := s.a2aLaunchPermissionMode(ctx, caller, "bypassPermissions"); err == nil {
		ceiling = "full"
	} else if _, err := s.a2aLaunchPermissionMode(ctx, caller, "default"); err == nil {
		ceiling = "workspace"
	}
	callerSpace := ""
	if row, ok := s.a2aSessionRow(ctx, caller); ok {
		callerSpace = runSpace(row)
	}
	resolved, _, err := s.resolveLaunch(ctx, launchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine: to.Machine, Workdir: launch.CWD, Branch: launch.Branch, Preset: launch.Tier,
			Runtime: launch.Runtime, Channel: launch.Channel, Launcher: launch.Launcher, Model: launch.Model,
			Effort: launch.Effort, Speed: launch.Speed, Capability: launch.Capability, LegacyPermissionMode: launch.PermissionMode,
		},
		DraftFn: launchadapt.DraftFromA2ASend, Space: callerSpace, Target: &dev,
		IgnorePresetPermission: true, AllowUnlistedExplicitLauncher: true, AllowManagedAgyReadonly: true,
		Caller: assistantwire.LaunchCallerInput{Ceiling: ceiling, ParentMachine: caller.Machine, ParentSession: caller.Session, Outbound: "allowed"},
	})
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "readonly_unsupported" {
			return err
		}
		return fmt.Errorf("%w; nothing was started", err)
	}
	launch.Resolved = &resolved
	return nil
}

func (s *Service) resolvePlanTask(ctx context.Context, t *PlanTask, draftFn func(assistantwire.LaunchDraftInput) kitoutcome.Of[launch.LaunchDraft, launch.Fail], keep *tierKeep, target ...*Device) (assistantwire.ResolvedLaunchWire, *tierPick, startAgent, map[string]any, error) {
	if draftFn == nil {
		draftFn = launchadapt.DraftFromTaskPlan
	}
	space := ""
	if t.Supervisor != "" && s.settings(ctx).Main != t.Supervisor {
		space, _ = s.selfSpace(ctx, t.Supervisor)
	}
	launcher, model, perm := t.Launcher, t.Model, t.Permission
	if t.defaulted {
		launcher = ""
		if t.callerPick != nil && t.callerPick.model == "" {
			model = ""
		}
	}
	if t.CallerPermission != nil && !t.preservePermission {
		perm = *t.CallerPermission
	}
	var tgt *Device
	if len(target) > 0 {
		tgt = target[0]
	}
	var agent startAgent
	resolved, pick, err := s.resolveLaunch(ctx, launchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine: t.Machine, Pool: t.Pool, Workdir: t.Cwd, Host: t.Host, Preset: t.Tier, Runtime: t.Runtime, Channel: t.Channel,
			Launcher: launcher, Model: model, Effort: t.Effort, Speed: t.Speed, Capability: t.Capability,
			LegacyPermissionMode: perm, ReadonlyWork: t.Readonly, Todo: t.TodoID,
		},
		DraftFn: draftFn, Space: space, Keep: keep, Target: tgt, SkipModelDefaults: t.LauncherDefaultModel,
		RequireLauncher: t.Pool != "", OutAgent: &agent,
		Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
	if err != nil {
		return assistantwire.ResolvedLaunchWire{}, pick, startAgent{}, nil, err
	}
	if t.Resolved != nil && !t.Resolved.SameExplicitChoices(resolved) {
		return assistantwire.ResolvedLaunchWire{}, pick, startAgent{}, nil, errors.New("resolved launch drifted from explicit preflight choices")
	}
	cp, params := resolved, map[string]any{}
	t.Resolved = &cp
	s.applyResolvedToParams(ctx, resolved, params)
	return resolved, pick, agent, params, nil
}
