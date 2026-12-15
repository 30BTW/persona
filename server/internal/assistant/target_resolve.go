package assistant

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Which conversation a chat message resolves to (moved out of feishu_route.go, #13404).

// botAllowed says, in l, why the chat may not send to t now (nil: it may).
func botAllowed(l i18n.Lang, f FeishuFeatures, t botTarget) error {
	switch {
	case t.Agent() && !f.Agents:
		return errors.New(i18n.T(l, "assistant-feishu.agents_off"))
	case !t.Agent() && !f.Main:
		if f.Agents {
			return errors.New(i18n.T(l, "assistant-feishu.main_off_agents_on"))
		}
		return errors.New(i18n.T(l, "assistant-feishu.chat_off"))
	}
	return nil
}

// resolvedTarget is a target as it is now: the machine and conversation, and what to call it.
type resolvedTarget struct {
	machine     string
	machineName string
	session     proto.Session
	label       string
	secondary   string
	main        bool
	isNew       bool // no conversation yet: the message starts one
}

func (s *Service) newChannelTarget(ctx context.Context, channelID string, m channel.Message) (resolvedTarget, error) {
	target := botTarget{Kind: targetPersona}
	if m.MachineID != "" || len(m.CandidateMachines) > 0 {
		target.MachineID = s.channelStartMachine(ctx, m)
		if target.MachineID == "" {
			s.logf("channels: %s: no requested computer is available; using the default computer", channelID)
		}
	}
	return s.resolveBotTarget(ctx, target)
}

func (s *Service) channelStartMachine(ctx context.Context, m channel.Message) string {
	devices := s.devices(ctx)
	if id := strings.TrimSpace(m.MachineID); id != "" {
		if machine, found := machineNamed(devices, id); found && machine.Reachable {
			return machine.ID
		}
	}
	admCfg := s.admissionSettings(ctx)
	candidates := make(map[string]bool, len(m.CandidateMachines))
	var unmeasured string
	for _, raw := range m.CandidateMachines {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		machine, found := machineNamed(devices, id)
		if !found || !machine.Reachable || len(admissionline.DedicatedCapabilitiesFor(admCfg, machine.ID, s.canonical)) > 0 {
			continue
		}
		candidates[machine.ID] = true
		if _, managed, _ := s.machineFacts(machine.ID); !managed && unmeasured == "" {
			unmeasured = machine.ID
		}
	}
	if len(candidates) > 0 {
		if machine, found := s.recommendMachine(ctx, "", func(d Device) bool { return candidates[d.ID] }); found {
			return machine.ID
		}
	}
	return unmeasured
}

func (s *Service) resolveBotTarget(ctx context.Context, t botTarget) (resolvedTarget, error) {
	l := s.botLang(ctx)
	switch t.Kind {
	case targetAgent:
		d, sess, err := s.findAgent(ctx, t.MachineID, t.SessionID)
		if err != nil {
			if errors.Is(err, errAgentStateUnknown) {
				return resolvedTarget{}, errors.New(i18n.Localize(err, l))
			}
			return resolvedTarget{}, errors.New(i18n.T(l, "assistant-feishu.agent_not_found", i18n.Args{"id": short(t.SessionID)}))
		}
		if sess.SourceKind != "" && (sess.Capabilities == nil || !sess.Capabilities.Send) {
			return resolvedTarget{}, errors.New(i18n.T(l, "assistant-feishu.agent_read_only", i18n.Args{"reason": sess.ReadOnlyReason}))
		}
		if stoppedAgent(sess) { // read-only (#4754)
			return resolvedTarget{}, errors.New(i18n.T(l, "assistant-feishu.agent_stopped"))
		}
		label, secondary := feishuSessionNames(sess, s.useHerdrTabName(ctx))
		return resolvedTarget{machine: d.ID, machineName: d.Name, session: sess, label: label + " · " + d.Name, secondary: secondary}, nil
	default:
		cfg := s.settings(ctx)
		sid := t.SessionID
		if t.Kind == targetMain {
			sid = cfg.Main
		}
		machineID := t.MachineID
		if machineID == "" && sid != "" {
			machineID = s.directionMachine(ctx, cfg, sid)
		}
		if machineID == "" {
			machineID = cfg.MachineID
		}
		d, ok := s.device(ctx, machineID)
		if !ok {
			return resolvedTarget{}, errors.New(i18n.T(l, "assistant-feishu.no_assistant_machine"))
		}
		r := resolvedTarget{machine: d.ID, machineName: d.Name, main: sid != "" && sid == cfg.Main}
		if sid == "" {
			if t.Kind == targetPersona && t.Space != "" && !s.schedule().TaskSpaceAllowed(ctx, t.Space) {
				return resolvedTarget{}, errors.New(i18n.T(l, "assistant-schedule.unknown_space"))
			}
			r.isNew, r.main, r.label = true, t.Kind == targetMain, i18n.T(l, "assistant-feishu.new_chat")
			if r.main {
				r.label = i18n.T(l, "assistant-feishu.main_chat")
			} else if t.Space != "" {
				r.label = t.Space
			}
			return r, nil
		}
		sess, _ := s.session(ctx, d.ID, sid)
		sess.SessionID, sess.MachineID = sid, d.ID
		r.session = sess
		r.label = conversationName(sess, cfg.Main)
		return r, nil
	}
}

func (s *Service) targetLabel(ctx context.Context, t botTarget) string {
	r, err := s.resolveBotTarget(ctx, t)
	if err != nil {
		return i18n.T(s.botLang(ctx), "assistant-feishu.not_found")
	}
	if t.Kind == targetPersona && r.isNew {
		return i18n.T(s.botLang(ctx), "assistant-feishu.new_chat_next")
	}
	return r.label
}
