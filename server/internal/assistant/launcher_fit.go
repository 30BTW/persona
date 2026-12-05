package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- a new Agent's launcher on the computer it starts on (#2640) ----
//
// Model configuration › Agents (agent.new) is the one launcher purpose with no computer, and a model profile's tiers
// have none either: their launcher may be a ~/.zshrc function or a wrapper script only some computers have. Every new
// Agent (a task, agent_start, New Agent in the apps, a message resuming an Agent started outside Persona) is held to
// what its computer can run before the start goes out, rather than the terminal answering "command not found"
// (docs/server/launcher-health.md, "A launcher the computer doesn't have").

// startPick is what a start's caller named itself, before a tier and Model configuration › Agents fill in the rest.
// ultracode is the tri-state the caller gave (nil: it said nothing, false: it explicitly asked for it off). agyMode is
// the same for Antigravity execution modes (nil: caller omitted it, "": caller explicitly opted out). permission
// is a task's permission mode as it stood before the launcher that runs set it (launchPick only; pickOf leaves it "").
type startPick struct {
	launcher, effort, model, speed, tier, permission string
	ultracode                                        *bool
	agyMode                                          *string
	// The caller or preset selected omp with no model before Model Settings were applied.
	ompModelDefault bool
}

// explicitLauncher says whether the start's launcher is a choice the caller made that fitLauncher must refuse rather
// than quietly replace: the caller named the launcher itself, or an explicit tier resolved to it. A tier a
// start-defaults policy selected for this start counts too (#12032). A launcher only the agent.new default gave has
// neither field and still gives way to one the computer has.
func (p startPick) explicitLauncher() bool { return p.launcher != "" || p.tier != "" }

// launchPick is what task t holds of its launch now, as pickOf reads it from a start's params, with its ultracode and agy_mode.
func (t *PlanTask) launchPick() startPick {
	return startPick{launcher: strings.TrimSpace(t.Launcher), effort: strings.TrimSpace(t.Effort),
		model: strings.TrimSpace(t.Model), speed: strings.TrimSpace(t.Speed), tier: strings.TrimSpace(t.Tier), permission: strings.TrimSpace(t.Permission),
		ultracode: copyBool(t.Ultracode), agyMode: copyString(t.AgyMode)}
}

// startFill is what a start-defaults policy filled in on one start try: a preset (which then decided the launcher,
// model, effort, tier, and with the agent it runs the permission mode its launcher sets), the policy's effort, its
// ultracode, or its agy_mode. A rule that fits but fills nothing leaves it empty, and the start is the one without the feature.
type startFill struct{ preset, effort, ultracode, agyMode bool }

func (f startFill) any() bool { return f.preset || f.effort || f.ultracode || f.agyMode }

// startNamed is what a start try put in place of the launch resolved for its task, which the task names from then on
// (storedLaunch): launcher, the launcher (its tier goes with it) the computer has for a default it lacks (#2661) or an
// engine runs in place of the one asked (#8140); noModel, that launcher runs its own default model, not the one asked;
// effort, the effort an engine ran in place of the one asked (#8140).
type startNamed struct{ launcher, noModel, effort bool }

// storedLaunch is the launch task t keeps in its plan: the task's own launcher, model, effort, speed and tier
// (callerPick), not what this try resolved for it from a tier, Model configuration › Agents or a start-defaults
// policy. Those are for that one start (the Agent's session shows what it runs with, a failed start's error args its
// launcher): kept with the task, a retry (task_retry, the card's Retry), a remedy or a queued start, which read the
// task back from the store, would take them for the task's own choice and stay on them after the default changed
// (#12618). The candidate a tier gave the start is recorded apart, as the hub's Dispatch: the next Agent of the task
// keeps it while the tier still lists it (candidate_keep.go, #14701), without it ever becoming the task's own launch,
// so a changed tier or profile still decides once the candidate is gone. What this try put in place of the resolved launch (startNamed) is kept, as the card
// shows it, unless a policy's preset (or, for the effort, the policy's effort) decided it. The permission mode is the
// one this try settled, except one a policy's preset brought. CallerPermission separately drives the next start.
func (t PlanTask) storedLaunch() startPick {
	kept := t.launchPick()
	if t.callerPick == nil {
		return kept
	}
	own := *t.callerPick
	ran := kept
	kept.launcher, kept.model, kept.effort, kept.speed, kept.tier = own.launcher, own.model, own.effort, own.speed, own.tier
	if t.startFilled.preset {
		kept.permission = own.permission
		if t.CallerPermission != nil && *t.CallerPermission == "" {
			kept.permission = ran.permission
		}
	}
	if named := t.startNamed; !t.startFilled.preset {
		if named.launcher {
			kept.launcher, kept.tier = ran.launcher, ""
		}
		if named.noModel {
			kept.model = ""
		}
		if named.effort && !t.startFilled.effort {
			kept.effort = ran.effort
		}
	}
	if t.startFilled.ultracode {
		kept.ultracode = copyBool(own.ultracode)
	}
	if t.startFilled.agyMode {
		kept.agyMode = copyString(own.agyMode)
	}
	return kept
}

// copyBool is a copy of an optional switch, so the copy and the original never change together.
func copyBool(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

// copyString is a copy of an optional string override, so the copy and the original never change together.
func copyString(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}

// pickOf is the caller's own pick in a start's params.
func pickOf(params map[string]any) startPick {
	l, _ := params["launcher"].(string)
	e, _ := params["effort"].(string)
	m, _ := params["model"].(string)
	t, _ := params["tier"].(string)
	v, _ := params["speed"].(string)
	pm, _ := params["permission_mode"].(string)
	u, _ := params["ultracode"].(*bool)
	return startPick{launcher: strings.TrimSpace(l), effort: strings.TrimSpace(e),
		model: strings.TrimSpace(m), speed: strings.TrimSpace(v), tier: strings.TrimSpace(t), permission: strings.TrimSpace(pm), ultracode: u}
}

// startAgent is what a start's launcher runs on the computer it starts on (fitLauncher): the agent type (claude, codex,
// a runtime's own such as paseo; "" when the computer's list does not say), and whether that agent asks for approval
// unless its runtime's switch is on, which a start in bypassPermissions turns on (proto.Launcher.AutoAccept: Paseo's
// Auto Accept).
type startAgent struct {
	agent           string
	snapshot        string // the explicitly known kind for a to-do link; agent's compatibility defaults are not evidence
	source          string // the selected launcher's provenance, retained through fitting and health detours
	autoAccept      bool
	permissionModes proto.PermissionModeSet
}

// launcherStartAgent is what launcher l runs.
func launcherStartAgent(l ConfiguredLauncher) startAgent {
	return startAgent{agent: l.AgentType, source: l.Source, autoAccept: l.AutoAccept, permissionModes: l.PermissionModes}
}

func (a startAgent) supportsPermissionMode(mode string) bool {
	return permissionModeSupported(a.agent, a.permissionModes, mode)
}

// launcherKindSnapshot is the kind the launcher metadata actually names, before sessionLaunchers applies its Claude
// compatibility default to an arbitrary wrapper. Explicit hub configuration wins over the node's answer, as it does
// for the start itself. Recognized built-in names are evidence; a guessed wrapper type is not.
func launcherKindSnapshot(discovered, overrides []ConfiguredLauncher, name string) string {
	kind := ""
	for _, l := range discovered {
		if l.Name == name {
			kind = cmp.Or(l.AgentType, l.Agent)
			break
		}
	}
	for _, l := range overrides {
		if l.Name == name && l.AgentType != "" && l.Source != proto.ExternalLauncherSource && !proto.IsExternalLauncher(l.Name) {
			kind = l.AgentType
		}
	}
	if kind == "" {
		switch name {
		case "claude", "codex", "traex", "agy":
			kind = name
		}
	}
	return kind
}

// configuredStartAgentLookup applies hub overrides and compatibility defaults once for an inventory, then resolves
// names without another machine read. Both the real fit and candidate previews use this same metadata.
func configuredStartAgentLookup(discovered, overrides []ConfiguredLauncher) func(string) startAgent {
	configured := sessionLaunchers(discovered, overrides)
	return func(name string) startAgent {
		for _, l := range configured {
			if l.Name == name {
				a := launcherStartAgent(l)
				a.snapshot = launcherKindSnapshot(discovered, overrides, name)
				return a
			}
		}
		return startAgent{}
	}
}

// allowAll: the Agents Persona itself starts on the launcher (agent_start, a planned task, a read-only one too) run with
// Allow all, bypassPermissions: Claude Code's, and, by the owner's decision (#8141), those whose approval is a switch
// Allow all turns on (Paseo's providers with Auto Accept: Grok and its other ACP providers, OpenCode), which otherwise
// ask for every tool and leave a card the assistant never answers, and the Antigravity CLI (agy), whose worker would
// otherwise stop at its own approval prompt in the pane (--dangerously-skip-permissions, node/workagent.go). Codex keeps
// its sandbox, on Paseo as in a terminal: its tasks take the settled mode (tasks_permission.go). A start a person makes
// (New Agent) keeps the mode they chose.
func (a startAgent) allowAll() bool { return a.agent == "claude" || a.agent == "agy" || a.autoAccept }

// allowAllOver: a task's mode gives way to Allow all, always on Claude Code and an Auto Accept provider (their planned
// tasks run in it), only when it has none on agy, whose start runs in the mode it names (node/workagent.go).
func (a startAgent) allowAllOver(mode string) bool {
	return a.allowAll() && (a.agent != "agy" || mode == "")
}

// fitLauncher delegates to the single unified launch.Resolve pipeline (resolveLaunch).
func (s *Service) fitLauncher(ctx context.Context, m Device, own startPick, params map[string]any) (note string, agent startAgent, err error) {
	ctx = withLauncherStartRead(ctx)
	if !m.Online && !m.Reachable {
		m.Online = true
	}
	str := func(k string) string { v, _ := params[k].(string); return strings.TrimSpace(v) }
	draft := assistantwire.LaunchDraftInput{
		Machine: m.ID, Host: str("host"), Preset: own.tier, Launcher: own.launcher,
		Model: own.model, Effort: own.effort, Speed: own.speed, LegacyPermissionMode: own.permission,
	}
	var defs *assistantwire.LaunchDefaultsInput
	if !own.explicitLauncher() && str("launcher") != "" {
		defs = &assistantwire.LaunchDefaultsInput{
			Launcher: str("launcher"), Model: str("model"), Effort: str("effort"), Speed: str("speed"), Capability: str("permission_mode"),
		}
	}
	req := launchResolveReq{
		Draft: draft, DraftFn: launchadapt.DraftFromAgentStart, Target: &m, OutAgent: &agent,
		SpaceDefaults: defs, SkipModelDefaults: defs != nil, RequireLauncher: params["require_launcher"] == true,
		AllowUnlistedMachine: true, Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	resolved, _, err := s.resolveLaunch(ctx, req)
	if err != nil {
		return "", startAgent{}, err
	}
	s.applyResolvedToParams(ctx, resolved, params)
	return formatLaunchNotices(resolved, s.lang(ctx)), agent, nil
}

// lastSeenAgent is what launcher name runs on machine by the last launcher list the hub saw there (the persisted
// snapshot, zshrcLaunchersLastSeen), with hub.json's launchers applied, for a start whose live list could not be read
// (a slow or busy computer). Without it a Claude wrapper such as a relay script counted as an unknown agent: its task
// fell back to the computer's Claude default mode, and when that read timed out too, to "default", so the Agent
// stopped on its first Bash approval. Nothing when the snapshot does not name it: nothing is guessed.
func (s *Service) lastSeenAgent(ctx context.Context, machine, name string) startAgent {
	if name == "" {
		return startAgent{}
	}
	seen, _ := s.zshrcLaunchersLastSeen(ctx)
	overrides := s.hello(ctx).Models.Launchers[machine]
	for _, z := range seen {
		if z.MachineID != machine {
			continue
		}
		var configured []ConfiguredLauncher
		for _, l := range z.Launchers {
			if l.Name == name {
				configured = append(configured, ConfiguredLauncher{Launcher: l})
			}
		}
		if len(configured) == 0 {
			break
		}
		for _, l := range sessionLaunchers(configured, overrides) {
			if l.Name == name {
				a := launcherStartAgent(l)
				a.snapshot = launcherKindSnapshot(configured, overrides, name)
				return a
			}
		}
	}
	if name == "agy" {
		return startAgent{agent: "agy", snapshot: "agy"}
	}
	return startAgent{}
}

// launchersHere is what machine can start: machineLaunchers (its own launchers but the hidden ones, and the managed
// ones) and those hub.json names for it (a wrapper the node may not list, configuredLauncher). known false when its
// list can't be read, or the answer names none of its own: a node that read its shell lists plain claude at least
// (node mergeLaunchers), so such an answer is no list. The hub-added built-in is not evidence of a readable list.
func (s *Service) launchersHere(ctx context.Context, machine string) (list []proto.Launcher, known bool) {
	if memo := taskViewMemoFrom(ctx); memo != nil && ctx.Value(launcherRefreshKey{}) != true {
		list = memo.here.read(taskViewCatalogKeyFor(ctx, machine, ""), func() []proto.Launcher {
			found, _ := s.readLaunchersHere(ctx, machine)
			return found
		})
		return list, list != nil
	}
	return s.readLaunchersHere(ctx, machine)
}

func (s *Service) readLaunchersHere(ctx context.Context, machine string) (list []proto.Launcher, known bool) {
	cctx, cancel := launcherlist.WithBudget(ctx, 10*time.Second, launcherSyncTimeout)
	defer cancel()
	list, err := s.machineLaunchers(cctx, machine)
	if err != nil || !slices.ContainsFunc(list, func(l proto.Launcher) bool {
		source := compat.Source(l.Source)
		return source != "persona" && source != "builtin"
	}) {
		return nil, false
	}
	for _, c := range s.hello(ctx).Models.Launchers[machine] {
		if c.Name != "" && !proto.IsExternalLauncher(c.Name) && c.Source != proto.ExternalLauncherSource &&
			!slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == c.Name }) {
			list = append(list, c.Launcher)
		}
	}
	return list, true
}

// launcherWithoutInventory recognizes built-ins and managed launchers whose scope permits the destination.
// Other launchers need the destination's inventory to establish what they run.
func (s *Service) launcherWithoutInventory(ctx context.Context, machine, name string) (startAgent, error) {
	if name == "" || name == "claude" {
		return startAgent{agent: "claude", snapshot: "claude"}, nil
	}
	if proto.IsExternalLauncher(name) {
		return startAgent{}, nil
	}
	l, ok := s.managedNamed(ctx, name)
	if !ok {
		return startAgent{}, nil
	}
	if err := s.managedLauncherScopeErr(ctx, machine, l); err != nil {
		return startAgent{}, err
	}
	agent := l.AgentType()
	return startAgent{agent: agent, snapshot: agent, source: "persona"}, nil
}

// launchersWithinScope removes stale or colliding inventory names that a start would refuse.
func (s *Service) launchersWithinScope(ctx context.Context, machine string, list []proto.Launcher) []proto.Launcher {
	ctx = withManagedSnapshot(ctx, s.storedLaunchers(ctx))
	return slices.DeleteFunc(list, func(l proto.Launcher) bool {
		return s.launcherScopeErr(ctx, machine, l.Name) != nil
	})
}

// preferredReplacementKind resolves the explicit agent family ("claude", "agy", "codex", ...) of a default launcher
// from managed metadata, hub launcher overrides, persisted last-seen launcher snapshots, or canonical built-in names.
// Unknown custom wrappers without agent metadata return "" so launcherInsteadForFamily keeps generic replacement order
// instead of assuming Claude.
func (s *Service) preferredReplacementKind(ctx context.Context, machine, name string) string {
	if name == "" {
		return ""
	}
	if name == claudeDesktopLauncher {
		return "claude"
	}
	if managed, ok := s.managedNamed(ctx, name); ok {
		return replacementAgentKind(name, managed.AgentType())
	}
	for _, l := range s.hello(ctx).Models.Launchers[machine] {
		if l.Name == name && l.AgentType != "" && l.Source != proto.ExternalLauncherSource && !proto.IsExternalLauncher(l.Name) {
			return replacementAgentKind(name, l.AgentType)
		}
	}
	if last := s.lastSeenAgent(ctx, machine, name); last.snapshot != "" {
		return replacementAgentKind(name, last.snapshot)
	}
	if seen, _ := s.zshrcLaunchersLastSeen(ctx); len(seen) > 0 {
		for _, z := range seen {
			for _, l := range z.Launchers {
				if l.Name == name && l.Agent != "" {
					return replacementAgentKind(name, l.Agent)
				}
			}
		}
	}
	return replacementAgentKind(name, "")
}

// launcherInstead is the launcher a default m does not have gives way to:
// Antigravity (agy) first when m offers it, then Claude Code (plain claude first
// when m has it), then other non-Codex startable launchers, with Codex as a last-resort
// fallback, and plain claude when none is listed.
func launcherInstead(m Device, list []proto.Launcher) string {
	return launcherInsteadForFamily(m, list, "")
}

// launcherInsteadForFamily prefers a startable launcher of preferredKind (when known and present on m) before falling
// back to the generic launcherInstead order (agy > Claude family > other non-Codex > Codex).
func launcherInsteadForFamily(m Device, list []proto.Launcher, preferredKind string) string {
	var candidates []proto.Launcher
	hasPlainClaude := m.ClaudeVersion != "" || slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == "claude" })
	if hasPlainClaude {
		candidates = append(candidates, proto.Launcher{Name: "claude", Agent: "claude"})
	}
	for _, l := range list {
		if !startableLauncher(l) || l.RemoteAgent { // agy on remote agents runs only when someone picks it
			continue
		}
		if l.Name == "claude" && hasPlainClaude {
			continue
		}
		candidates = append(candidates, l)
	}
	if len(candidates) == 0 {
		return "claude"
	}
	if preferredKind != "" {
		for _, c := range candidates {
			if replacementAgentKind(c.Name, c.Agent) == preferredKind {
				return c.Name
			}
		}
	}
	ordered := selectReplacementCandidates(candidates, func(l proto.Launcher) (string, string) {
		return l.Name, l.Agent
	}, false)
	return ordered[0].Name
}

// startableLauncher: l starts an agent with a prompt: one of the machine's own, a managed one, or the Antigravity
// companion (healthLaunchers). Desktop apps and external adapters stay explicit picks only.
func startableLauncher(l proto.Launcher) bool {
	src := compat.Source(l.Source)
	return l.Name != "" && !proto.IsExternalLauncher(l.Name) && l.Source != proto.ExternalLauncherSource &&
		(l.Source == "" || machineSource(l.Source) || src == "persona" || src == proto.HostAgy)
}

// launcherNamesOn are the names a refusal lists: plain claude first when m has Claude Code, then its list's.
func launcherNamesOn(m Device, list []proto.Launcher) []string {
	var names []string
	if m.ClaudeVersion != "" {
		names = append(names, "claude")
	}
	for _, l := range list {
		if l.Name != "" && !slices.Contains(names, l.Name) {
			names = append(names, l.Name)
		}
	}
	if len(names) == 0 {
		names = append(names, "claude")
	}
	return names
}
