package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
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
// when it starts (main.go) and hands it to New, which reads
// no database. The running manager can also apply hot choices when the row changes.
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
	return s.moduleChanges.JSON(ctx, s.store())
}

// loadModules seals the Core route bindings and supplies the ports once per Manager.
func (s *Service) loadModules(mods []modapi.Module, off []string) {
	s.moduleRuntime.Load(mods, off, s.modulePorts(), reservedCoreToolNames(), s.moduleRoute, s.logf)
	s.moduleChanges = settings.NewModuleChanges(func(_ context.Context, sw ModuleSwitch) error {
		return s.moduleRuntime.Publish(sw, func(toolsChanged bool) {
			if ext, ok := s.ext.(interface{ SyncModules(moduleswitch.Set) }); ok {
				ext.SyncModules(s.moduleRuntime.Current().Switch())
			}
			if toolsChanged {
				s.mcpChanges.Notify()
			}
			if hub, ok := s.hub.(interface{ PublishManagerStatus() }); ok {
				hub.PublishManagerStatus()
			}
		})
	})
	s.moduleChanges.BindAliases(s.projectModuleAliases, func(ctx context.Context, change assistantwire.ModuleSwitchUpdate, actor string) error {
		host, _ := s.ext.(*extmgr.Manager)
		return host.SwitchModuleAlias(ctx, change, actor)
	})
}

func (s *Service) moduleRoute(pattern string, handler http.HandlerFunc) http.HandlerFunc {
	return s.scopeRoute(pattern, func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(larkhost.WithLayer(r.Context(), s.larkModule)))
	})
}

func (s *Service) moduleKernel(ctx context.Context) *kernel.Kernel {
	return s.moduleRuntime.For(ctx).Kernel()
}

// reservedCoreToolNames are names a module may not take, whether a conditional core tool is enabled now or later.
func reservedCoreToolNames() map[string]bool {
	out := map[string]bool{}
	for _, name := range slices.Concat(agentKnowledgeToolNames, toolfold.TaskKernelToolNames) {
		out[name] = true
	}
	for _, name := range append(slices.Clone(toolNames), ownerActionPrepareTool, "todo_split", "todo_merge", "todo_external_run", "todo_evidence_add", "health_intake", "health_strength", "urgent_call", knowledge.FolderSearchTool, knowledge.FolderReadTool, spaceStateTool, externalSourcesReadTool, externalSourcesWriteTool,
		"resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel", expandEventTool, channelroute.ReplyTool) {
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

func (s *Service) weeklyReviews() reviews.WeeklyCompat {
	host, _ := s.ext.(*extmgr.Manager)
	return reviews.NewWeeklyCompat(host)
}

func (s *Service) projectModuleAliases(ctx context.Context, view *assistantwire.ModuleSwitchView) error {
	host, _ := s.ext.(*extmgr.Manager)
	return host.ProjectModuleAliases(ctx, view)
}

func (s *Service) moduleFeatures() []string {
	features := s.moduleRuntime.Current().Features()
	var view assistantwire.ModuleSwitchView
	if s.projectModuleAliases(s.runCtx(), &view) == nil {
		for _, id := range view.Loaded {
			features = append(features, "module."+id)
		}
	}
	return features
}

// moduleTools are the loaded modules' MCP definitions. Off modules and unavailable tools contribute none.
func (s *Service) moduleTools(ctx context.Context) []proto.Tool {
	var out []proto.Tool
	for _, tool := range s.moduleKernel(ctx).MCPTools() {
		if tool.Available != nil && !tool.Available(ctx) {
			continue
		}
		out = append(out, proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: json.RawMessage(tool.InputSchema)})
	}
	return out
}

func (s *Service) moduleToolIfAvailable(ctx context.Context, name string) (proto.Tool, bool) {
	tool, ok := s.moduleKernel(ctx).MCPTool(name)
	if !ok || (tool.Available != nil && !tool.Available(ctx)) {
		return proto.Tool{}, false
	}
	return proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: json.RawMessage(tool.InputSchema)}, true
}

// runModuleTool dispatches a loaded module's tool; ok is false for an off, unavailable, or unknown tool. The caller's bare machine
// and session strings become the contract's ID types here, once, and the module's result becomes the text every
// tool returns.
func (s *Service) runModuleTool(ctx context.Context, machine, self, name string, args json.RawMessage) (out string, err error, ok bool) {
	tool, ok := s.moduleKernel(ctx).MCPTool(name)
	if !ok || (tool.Available != nil && !tool.Available(ctx)) {
		return "", nil, false
	}
	tooltelemetry.RecognizeTool(ctx, name)
	res, err := tool.Run(ctx, modapi.ToolCall{Machine: wireids.MachineID(machine), Session: wireids.SessionID(self), Args: modapi.ToolArgs(args)})
	return res.Text, err, true
}

type moduleValue = settings.ModuleValue

func (s *Service) weeklyReviewSetting() ownSetting {
	return ownSetting{Setting: settings.ManagerEntry(reviews.WeeklySetting, []string{"get", "set"}),
		get: func(ctx context.Context) (string, error) {
			value, err := s.weeklyReviews().Setting(ctx)
			if err != nil {
				return "", err
			}
			raw, err := json.Marshal(value)
			return string(raw), err
		},
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			proposal, err := s.weeklyReviews().PrepareSetting(ctx, raw)
			if err != nil {
				return nil, err
			}
			before, after := reversibleSettingJSON(proposal.Before), reversibleSettingJSON(proposal.After)
			if proposal.Before == proposal.After {
				return &ownChange{summary: string(before)}, nil
			}
			return &ownChange{cardText: proposal.CardText, apply: proposal.Apply, applyChecksProposal: true,
				preview:        &settingChangePreview{before: redactJSONForPreview(before), after: redactJSONForPreview(after)},
				proposalDigest: settingProposalDigest(reviews.WeeklySetting, "set", string(before), string(after)),
				reversible:     &reversibleSetting{before: before, after: after, customSave: proposal.Apply}}, nil
		}}
}

// moduleField locates the stored value shared by reads and writes, including while its module is off.
func moduleField(v *Settings, key string) *moduleValue {
	switch key {
	case "assistant.briefing_waits":
		return &v.BriefingWaits
	case modapi.OwnerWordsProgressAwayKey:
		return &v.ProgressAway
	case modapi.OwnerWordsTriageEnabledKey:
		return &v.OwnerWordsTriageEnabled
	case modapi.OwnerWordsTriageEveryKey:
		return &v.OwnerWordsTriageEvery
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
		m, ok := s.moduleKernel(ctx).Setting(key)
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
		m, ok := s.moduleKernel(ctx).Setting(key)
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
			preview:        &settingChangePreview{before: redactJSONForPreview(before), after: redactJSONForPreview(after)},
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
				before:  beforeRaw,
				after:   afterRaw,
				current: func(v Settings) json.RawMessage { return reversibleSettingJSON(moduleStored(v, key)) },
				assign:  func(v *Settings) error { return moduleStore(v, key, next) },
				applied: applied,
			}
		}
		return change, nil
	}
}

// briefingWaits are the wait rules of the routine facts' module for the settings v; false when no module gives the
// routine facts (the briefing is off or not compiled in).
func (s *Service) briefingWaits(ctx context.Context, v Settings) (modapi.WaitRules, bool) {
	f, ok := s.moduleKernel(ctx).ScheduleFacts()
	if !ok {
		return nil, false
	}
	return f.Waits(moduleStored(v, f.Setting)), true
}

// briefingOn says whether a module gives the routine facts: without one a routine with facts on opens with none, and
// a daily report with the north star's lines alone.
func (s *Service) briefingOn() bool {
	_, ok := s.moduleRuntime.Current().Kernel().ScheduleFacts()
	return ok
}

// briefingRunner returns the loaded briefing module's runtime runner, or false when the module is off or built out.
func (s *Service) briefingRunner(ctx context.Context) (modapi.ScheduleFactsRunner, bool) {
	f, ok := s.moduleKernel(ctx).ScheduleFacts()
	if !ok || f.Runner == nil {
		return nil, false
	}
	return f.Runner, true
}
