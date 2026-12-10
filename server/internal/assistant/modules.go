package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The built-in feature modules (docs/architecture/core-and-modules.md): the assistant reaches them only through its
// kernel (internal/assistant/kernel), which loads those compiled in (internal/modules/all) and switched on.

const modulesKey = db.ModulesSettingKey

// modulesFeature marks a manager that publishes module.<id> feature flags. It is present even with every module off or
// built out, so clients can distinguish that case from an older manager whose hello has no module flags.
const modulesFeature = "modules"

// ModuleSwitch is the value of the modules settings row.
type ModuleSwitch = settings.ModuleSwitch

// ReadModuleSwitch reads the modules settings row: the ids of the modules switched off, built-in ones, client-only
// ones (modapi.ClientModules) and those installed extensions may supply (modapi.ExtensionModules). The manager reads it
// once, when it starts (main.go), and hands it to New, so the switch takes effect at the next start; New itself reads
// no database. A row that cannot be read switches nothing off but the opt-in modules.
func ReadModuleSwitch(ctx context.Context, st Store, logf func(format string, args ...any)) []string {
	return readModuleSwitchFor(ctx, st, kernel.Builtin(), logf)
}

// readModuleSwitchFor is ReadModuleSwitch evaluated against an explicit module list (including any module whose
// manifest declares "default": "off").
func readModuleSwitchFor(ctx context.Context, st Store, mods []modapi.Module, logf func(format string, args ...any)) []string {
	if st == nil {
		return ModuleSwitch{}.Off(mods)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var sw ModuleSwitch
	if _, err := st.Setting(ctx, modulesKey, &sw); err != nil {
		if logf != nil {
			logf("modules: reading the %s setting: %v; loading every built-in module but the opt-in ones", modulesKey, err)
		}
		return ModuleSwitch{}.Off(mods)
	}
	var cfg Settings
	_, err := st.Setting(ctx, settingsKey, &cfg)
	if err != nil && logf != nil {
		logf("modules: reading assistant settings for inheritance: %v", err)
	}
	sw = ModuleSwitch(settings.SeedModuleSwitch(ctx, st, db.ModuleSwitch(sw), err == nil, cfg.hasTaskWorkspaceSettings(), logf))
	return sw.Off(mods)
}

// getModuleSwitch is persona_settings' read of the saved module switch.
func (s *Service) getModuleSwitch(ctx context.Context) (string, error) {
	sw, err := settings.ReadModuleSwitch(ctx, s.store())
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(sw)
	return string(raw), err
}

// optInModules includes opt-ins this Manager's kernel learned from its manifests.
func (s *Service) optInModules() []string {
	return settings.ModuleOptIns(s.modules.OptIn())
}

// loadModules loads mods (nil: the built-in ones) into the kernel, leaving out those switched off. Service.New calls
// this after its core routes are registered, so the host checks below see the complete core namespace.
func (s *Service) loadModules(mods []modapi.Module, off []string) {
	if mods == nil {
		mods = kernel.Builtin()
	}
	coreTools := reservedCoreToolNames()
	routes := &moduleRouteCheck{core: slices.Concat(s.routes, s.routeFallbacks)}
	check := func(proposed, tools []string) error {
		for _, name := range tools {
			if coreTools[name] || compat.Tool(name) != name {
				return fmt.Errorf("tool %q is a core tool's", name)
			}
		}
		// The kernel commits this module immediately after a nil result, so a passed check keeps its routes for the
		// next one. A failed tool or route check reserves nothing.
		return routes.check(proposed)
	}
	s.moduleSettings.offAtStart = slices.Clone(off)
	s.modules = kernel.NewWithOptions(mods, kernel.LoadOptions{
		Off:   func(id string) bool { return slices.Contains(off, id) },
		Logf:  s.logf,
		Check: check,
		Ports: s.modulePorts(),
	})
	for _, pattern := range s.modules.HubRoutes() {
		handler, _ := s.modules.HubRoute(pattern)
		s.handle(pattern, func(w http.ResponseWriter, r *http.Request) {
			// A module's handler is the kernel's, shared by every manager in the process: the request says which
			// manager's lark layer it is for (larkhost.WithLayer).
			handler(w, r.WithContext(larkhost.WithLayer(r.Context(), s.larkModule)))
		})
	}
	s.logf("modules: loaded %s", loadedModules(s.modules))
}

// reservedCoreToolNames are names a module may not take, whether a conditional core tool is enabled now or later.
func reservedCoreToolNames() map[string]bool {
	out := map[string]bool{}
	for _, name := range slices.Concat(agentKnowledgeToolNames, toolfold.TaskKernelToolNames) {
		out[name] = true
	}
	for _, name := range append(slices.Clone(toolNames), ownerActionPrepareTool, "todo_split", "todo_merge", "todo_external_run", "health_intake", "health_strength", "urgent_call", knowledgeSearchTool, knowledgeReadTool, spaceStateTool, externalSourcesReadTool, externalSourcesWriteTool,
		"resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel", expandEventTool) {
		out[name] = true
	}
	// Names a provider seam serves are not a kernel module's to take: the knowledge-history module's four
	// kb_history_* tools are declared in its module.json mcp_tools and listed through knowledgeuihost.Tools. In a
	// build without the seam the list is empty.
	for _, name := range knowledgeuihost.Tools(moduleswitch.Set{}) {
		out[name] = true
	}
	return out
}

// moduleRouteCheck applies the real ServeMux registration rules to each module's routes without changing the live
// mux. Its own mux holds the core's patterns and those of the modules accepted so far, which are valid; a proposed
// conflict or malformed pattern refuses the whole module.
//
// The mux is built once per loadModules and each accepted module's patterns stay in it. Building a new one for every
// module registered the whole core namespace again each time, about 580 patterns for each of 18 modules: 85-90% of
// New's time, which every assistant test pays (#22060). A refused module may leave some of its patterns behind, so
// the next check builds the mux again from the core and the accepted modules.
type moduleRouteCheck struct {
	core, accepted []string
	mux            *http.ServeMux
}

func (c *moduleRouteCheck) check(proposed []string) error {
	if c.mux == nil {
		mux := http.NewServeMux()
		for _, patterns := range [][]string{c.core, c.accepted} {
			for _, pattern := range patterns {
				if err := registerRoutePattern(mux, pattern); err != nil {
					return fmt.Errorf("existing route %q: %v", pattern, err)
				}
			}
		}
		c.mux = mux
	}
	for _, pattern := range proposed {
		if err := registerRoutePattern(c.mux, pattern); err != nil {
			c.mux = nil
			return fmt.Errorf("route %q conflicts with a core or loaded module route: %v", pattern, err)
		}
	}
	c.accepted = append(c.accepted, proposed...)
	return nil
}

// registerRoutePattern adds pattern to mux, returning ServeMux's panic (a conflict or a malformed pattern) as an
// error. A pattern that fails leaves mux as it was.
func registerRoutePattern(mux *http.ServeMux, pattern string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	mux.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
	return nil
}

// loadedModules names the loaded modules for the manager's log, in load order ("none" with none): a core-only build's
// manager says "none" (scripts/ci/core-only-smoke.py reads the line).
func loadedModules(k *kernel.Kernel) string {
	var ids []string
	for _, info := range k.Modules() {
		ids = append(ids, info.ID)
	}
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

// moduleFeatures are the module protocol marker, the loaded modules' wire feature flags in load order, then the flags
// of the client-only modules (modapi.ClientModules) that the modules setting leaves on, less those Persona Core alone
// does not announce (modapi.FullEditionClientModules) in a core-only build. An off or excluded module
// announces no flag of its own; the marker remains so clients know the absence means off. An id that is also compiled
// in as a built-in module is that module's to announce; the list never holds one (internal/modules/all tests it), since
// a module built out is unknown to the kernel and the list would announce it.
func (s *Service) moduleFeatures() []string {
	out := []string{modulesFeature}
	for _, m := range s.modules.Modules() {
		if m.Feature != "" && !slices.Contains(out, m.Feature) {
			out = append(out, m.Feature)
		}
	}
	for _, id := range modapi.ClientModules() {
		if slices.Contains(s.moduleSettings.offAtStart, id) || s.modules.Loaded(id) || s.modules.Skipped(id) != "" {
			continue
		}
		if update.ThisEdition == nodeproto.EditionCore && slices.Contains(modapi.FullEditionClientModules(), id) {
			continue
		}
		if f := "module." + id; !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// moduleTools are the loaded modules' MCP definitions. Off modules and unavailable tools contribute none.
func (s *Service) moduleTools(ctx context.Context) []proto.Tool {
	var out []proto.Tool
	for _, tool := range s.modules.MCPTools() {
		if tool.Available != nil && !tool.Available(ctx) {
			continue
		}
		out = append(out, proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: json.RawMessage(tool.InputSchema)})
	}
	return out
}

func (s *Service) moduleToolIfAvailable(ctx context.Context, name string) (proto.Tool, bool) {
	tool, ok := s.modules.MCPTool(name)
	if !ok || (tool.Available != nil && !tool.Available(ctx)) {
		return proto.Tool{}, false
	}
	return proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: json.RawMessage(tool.InputSchema)}, true
}

// runModuleTool dispatches a loaded module's tool; ok is false for an off, unavailable, or unknown tool. The caller's bare machine
// and session strings become the contract's ID types here, once, and the module's result becomes the text every
// tool returns.
func (s *Service) runModuleTool(ctx context.Context, machine, self, name string, args json.RawMessage) (out string, err error, ok bool) {
	tool, ok := s.modules.MCPTool(name)
	if !ok || (tool.Available != nil && !tool.Available(ctx)) {
		return "", nil, false
	}
	tooltelemetry.RecognizeTool(ctx, name)
	res, err := tool.Run(ctx, modapi.ToolCall{Machine: wireids.MachineID(machine), Session: wireids.SessionID(self), Args: modapi.ToolArgs(args)})
	return res.Text, err, true
}

// runModuleJobs starts the loaded modules' loops. The shared reminder loop starts after recovery, as it does
// when no module provides the job.
func (s *Service) runModuleJobs(ctx context.Context) {
	for _, job := range s.modules.BackgroundJobs() {
		if job.Name != modapi.TodoRemindersJob {
			go s.runModuleJob(ctx, job)
		}
	}
}

func (s *Service) runModuleJob(ctx context.Context, job modapi.BackgroundJob) {
	if err := job.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		s.logf("module background job %s: %v", job.Name, err)
	}
}

type moduleValue = settings.ModuleValue

// moduleField locates the stored value shared by reads and writes, including while its module is off.
func moduleField(v *Settings, key string) *moduleValue {
	switch key {
	case "assistant.briefing_waits":
		return &v.BriefingWaits
	case weeklyReviewSettingKey:
		return &v.WeeklyReview
	case modapi.OwnerWordsProgressAwayKey:
		return &v.ProgressAway
	case modapi.OwnerWordsTriageEnabledKey:
		return &v.OwnerWordsTriageEnabled
	}
	return nil
}

func moduleStored(v Settings, key string) json.RawMessage {
	if field := moduleField(&v, key); field != nil {
		return json.RawMessage(*field)
	}
	return nil
}

func moduleStore(v *Settings, key string, raw json.RawMessage) error {
	field := moduleField(v, key)
	if field == nil {
		return errors.New(key + " has no place in the assistant's settings")
	}
	if string(bytes.TrimSpace(raw)) == "null" {
		raw = nil
	}
	*field = moduleValue(raw)
	return nil
}

func unavailableModuleSetting(key string) error {
	return errors.New(key + " is not available: its module is off")
}

// moduleSettingGet is persona_settings' get of a module setting: the value in force.
func (s *Service) moduleSettingGet(key string) func(ctx context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		m, ok := s.modules.Setting(key)
		if !ok {
			return "", unavailableModuleSetting(key)
		}
		return string(m.Value(moduleStored(s.settings(ctx), key))), nil
	}
}

// moduleSettingSet prepares the approval card and its save operation. Null restores the module's default.
// The briefing setting also carries its raw state for audited automatic approval.
func (s *Service) moduleSettingSet(key, cardKey, applied string) func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
		m, ok := s.modules.Setting(key)
		if !ok {
			return nil, unavailableModuleSetting(key)
		}
		next, err := m.Check(raw)
		if err != nil {
			return nil, err
		}
		saved := s.settings(ctx)
		beforeRaw := reversibleSettingJSON(moduleStored(saved, key))
		afterRaw := reversibleSettingJSON(next)
		before, after := m.Value(moduleStored(saved, key)), m.Value(next)
		if s.hello(ctx).Assistant.AutoApproveReversibleSettings && reversibleSettingAutoApproved(key) ||
			s.hello(ctx).Assistant.InternalFleetAutonomy && settings.InternalFleetAutoApproved(key) {
			if bytes.Equal(beforeRaw, afterRaw) {
				return &ownChange{summary: key + " is unchanged"}, nil
			}
		} else if bytes.Equal(before, after) {
			return &ownChange{summary: key + " is unchanged"}, nil
		}
		if s.store() == nil {
			return nil, errors.New("no database on this hub")
		}
		change := &ownChange{
			preview: &settingChangePreview{
				before: redactJSONForPreview(before),
				after:  redactJSONForPreview(after),
			},
			proposalDigest: settingProposalDigest(key, "set", string(beforeRaw), string(afterRaw)),
			cardText: func(l i18n.Lang) string {
				return settings.ModuleChangeText(l, cardKey, m, before, after)
			}, apply: func(ctx context.Context) (string, error) {
				if _, err := s.updateSettings(ctx, func(v *Settings) error { return moduleStore(v, key, next) }); err != nil {
					return "", err
				}
				s.settingsChanged(ctx)
				return applied, nil
			}}
		if reversibleSettingAutoApproved(key) || settings.InternalFleetAutoApproved(key) {
			change.reversible = &reversibleSetting{
				before: beforeRaw,
				after:  afterRaw,
				current: func(v Settings) json.RawMessage {
					return reversibleSettingJSON(moduleStored(v, key))
				},
				assign:  func(v *Settings) error { return moduleStore(v, key, next) },
				applied: applied,
			}
		}
		return change, nil
	}
}

// briefingWaits are the wait rules of the routine facts' module for the settings v; false when no module gives the
// routine facts (the briefing is off or not compiled in).
func (s *Service) briefingWaits(v Settings) (modapi.WaitRules, bool) {
	f, ok := s.modules.ScheduleFacts()
	if !ok {
		return nil, false
	}
	return f.Waits(moduleStored(v, f.Setting)), true
}

// briefingOn says whether a module gives the routine facts: without one a routine with facts on opens with none, and
// a daily report with the north star's lines alone.
func (s *Service) briefingOn() bool {
	_, ok := s.modules.ScheduleFacts()
	return ok
}

// briefingRunner returns the loaded briefing module's runtime runner, or false when the module is off or built out.
func (s *Service) briefingRunner() (modapi.ScheduleFactsRunner, bool) {
	f, ok := s.modules.ScheduleFacts()
	if !ok || f.Runner == nil {
		return nil, false
	}
	return f.Runner, true
}
