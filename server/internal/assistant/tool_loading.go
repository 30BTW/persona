package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// MCP tool folding adapter (#23568): policy in toolfold, proto/high-sensitivity edges in foldadapt, settings and their builders in toolscope; explicit tool_folding=false reproduces the legacy marks, and the default is on.

func (s *Service) withToolLoading(ctx context.Context, self string, tools []proto.Tool, deferring bool) []proto.Tool {
	out, _ := s.loadToolPlan(ctx, "", self, tools, deferring, false, toolfold.SceneMain)
	return out
}
func (s *Service) withToolFolding(ctx context.Context, machine, self string, scene toolfold.Scene, tools []proto.Tool, deferring bool) ([]proto.Tool, bool) {
	return s.loadToolPlan(ctx, machine, self, tools, deferring, true, scene)
}
func (s *Service) loadToolPlan(ctx context.Context, machine, self string, tools []proto.Tool, deferring, folding bool, scene toolfold.Scene) ([]proto.Tool, bool) {
	cfg := s.settings(ctx)
	guide := deferring && cfg.Prompt.WorkGuide() && toolSetOf(ctx) == ""
	cleanRound := guide && s.schedule().CleanRoundSession(self)
	loadAll := cfg.Tools.LoadsAll()
	deferring = deferring && !loadAll
	opts := []toolfold.Option{
		toolfold.WithDeferring(deferring), toolfold.WithLeader(deferring && s.supervisionRoleOf(ctx, self).IsLeader()),
		toolfold.WithPageRoutine(deferring && s.isPageRoutineSession(ctx, self)), toolfold.WithGuide(guide),
		toolfold.WithCleanRound(cleanRound), toolfold.WithTaskKernel(true),
	}
	if folding {
		peerComm := scene == toolfold.SceneAgent && foldadapt.HasTool(tools, toolfold.AgentCommunicationToolName) && (foldadapt.HasA2ATools(tools) || messageSendPortFor(s).Sender.HasDelegated(ctx, s.canonical(machine), self))
		opts = append(opts, toolfold.WithFolding(true), toolfold.WithLoadAll(loadAll), toolfold.WithPeerCommunication(peerComm), toolfold.WithSizes(foldadapt.BudgetSizes(tools, scene, folding, loadAll)),
			toolfold.WithSensitivity(s.capabilitySensitivity()), s.fleet.telemetry.PinOption(ctx, scene))
	}
	plan := toolfold.Decide(toolfold.NewInput(scene, foldadapt.Names(tools), opts...))
	return foldadapt.ApplyMarks(tools, plan), plan.Fold()
}

func (s *Service) capabilitySensitivity() func(string) toolfold.Sensitivity {
	return foldadapt.SensitivityCallback(s.ext)
}

func (s *Service) capabilityPinningChanged(ctx context.Context) {
	s.mcpChanges.Notify()
	s.settingsChanged(ctx)
}

func (s *Service) capabilityRoutes() {
	s.fleet.telemetry.Routes(s.handle, s.capabilityCatalog, s.capabilitySensitivity, s.capabilityPinningChanged, s.capabilityInventory())
	s.fleet.telemetry.MCPServerRoutes(s.handle, func(ctx context.Context) ([]proto.AssistantMCPServer, error) {
		var out []proto.AssistantMCPServer
		err := s.appCall(ctx, AppPlugins, assistantwire.PluginsMCPServers, nil, &out)
		return out, err
	}, s.models().SealKey, s.models().OpenKey)
}
func (s *Service) toolFoldingScene(ctx context.Context, machine, session string, assistant, guest bool, tools []proto.Tool) toolfold.Scene {
	role := ""
	if assistant && !guest {
		if r, known := s.toolVisibilityRole(ctx, machine, session); known {
			role = string(r)
		}
	}
	return toolfold.ResolveScene(guest, assistant, s.isAsideModelCall(ctx, machine, session, ""), toolSetOf(ctx), role, s.agentCallerSpace(ctx, machine, session), foldadapt.Names(tools))
}

// toolListingSource is the conversation an mcp.tools discovery for session lists, with the context its list was made
// in. A side chat lists its source's tools (sessionMCPToolsVisible), so it also takes its source's scene, loading pins
// and marks: its tools/list is then its source's byte for byte, and its first request reads the source's prompt cache
// (#33555). Only the listing moves: calls keep the side's own scene (toolVisibilityRefusal) and go through the aside
// policy as before. The compact surface stays off for a side, since its adapters' call check reads the side's scene.
// Any other caller, and a side whose source cannot be resolved (its list is empty then), lists as itself.
func (s *Service) toolListingSource(ctx context.Context, machine, session string, assistant bool) (context.Context, string, bool) {
	if !assistant {
		return ctx, session, false
	}
	parent, side, err := s.asideAuthority(ctx, machine, session, "")
	if err != nil || !side {
		return ctx, session, false
	}
	return context.WithValue(context.WithValue(ctx, toolSetKey{}, ""), asideCallerKey{}, asideCallerRef{session: session, source: parent}), parent, true
}

// ToolSettings and UpdateToolSettings are toolscope's own part of the saved settings (toolscope.SettingsHost).
func (s *Service) ToolSettings(ctx context.Context) toolscope.Settings { return s.settings(ctx).Tools }
func (s *Service) UpdateToolSettings(ctx context.Context, edit func(*toolscope.Settings) error) error {
	if s.store() == nil {
		return errors.New("no database on this hub")
	}
	_, err := s.updateSettings(ctx, func(v *Settings) error { return edit(&v.Tools) })
	if err == nil {
		s.settingsChanged(ctx)
	}
	return err
}
func adaptSettingsChange(summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) (*ownChange, error) {
	if err != nil {
		return nil, err
	}
	if cardText == nil {
		return &ownChange{summary: summary}, nil
	}
	return &ownChange{cardText: cardText, apply: apply}, nil
}
func (s *Service) setToolFolding(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	before := s.ToolSettings(ctx).Folds()
	ch, err := adaptSettingsChange(toolscope.SetToolFolding(ctx, v, s))
	if err == nil && ch != nil && ch.apply != nil {
		var on bool
		_ = json.Unmarshal(v, &on)
		ch.reversible = s.settingsReversible(ctx, before, on, func(v Settings) any { return v.Tools.FoldingImage() },
			func(v *Settings) error { v.Tools.Fold(on); return nil },
			fmt.Sprintf("assistant.tool_folding is %v: running conversations are sent their new tool list now.", on), nil)
	}
	return ch, err
}
func (s *Service) setLoadAllTools(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, func(ctx context.Context) bool { return s.ToolSettings(ctx).LoadsAll() }, "assistant.load_all_tools is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_load_all_tools", i18n.Args{"before": before, "after": after})
	}, func(v Settings) any { return v.Tools.LoadAllImage() }, func(v *Settings, on bool) { v.Tools.LoadAll(on) },
		"assistant.load_all_tools is %v: running conversations are sent their new tool list now, and new ones start with it "+
			"(a conversation on a computer whose Persona is older than tool refresh keeps its tools until its process restarts).")
}
