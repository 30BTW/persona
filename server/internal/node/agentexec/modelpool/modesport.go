package modelpool

// modesport.go holds the narrow dependency-inversion ports, DTOs and
// port-driven mode engines extracted from internal/node/modes.go (W9-B3b Part 3).
// Node adapters implement these over *Node; this package never imports internal/node.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// PartialModesErr preserves an error's code and details while marking
// delivered="unknown", partial=true and retryable=false (with a partial-change
// summary) when an earlier change in the same request (model, launcher
// cancellation or permission mode) already took effect. Clients reconcile
// current settings while client_ops records the partial request as "unknown"
// instead of "failed". The delivered/not-delivered markers are node-owned
// delivery vocabulary passed in by the adapter.
func PartialModesErr(err error, deliveredUnknown, notDelivered string) error {
	if err == nil {
		return nil
	}
	var re *rpc.Error
	code := ""
	origMsg := err.Error()
	var data map[string]json.RawMessage
	if errors.As(err, &re) {
		code = re.Code
		origMsg = re.Message
		if len(re.Data) > 0 {
			_ = json.Unmarshal(re.Data, &data)
		}
	}
	if data == nil {
		data = map[string]json.RawMessage{}
	}
	partialKey, appendOrig := applyPartialMode(data, code, origMsg, deliveredUnknown, notDelivered)
	msg := i18n.T(i18n.Default, partialKey)
	if appendOrig {
		msg += "：" + origMsg
	}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: msg, Data: b}
}

// traexAgent is the canonical TRAE CLI agent family name (node's traex.Agent).
const traexAgent = "traex"

// assistantEffortLevels is the closed Claude effort vocabulary including
// EffortAuto, matching the node package var effortLevels.
var assistantEffortLevels = append([]string{EffortAuto}, proto.EffortLevels...)

// AssistantValidationPort supplies the node-owned validation facts the
// assistant mode/effort gates need. Node implements it over its process and
// session state and its coded refusal projection.
type AssistantValidationPort interface {
	// ValidModes projects a mode/effort vocabulary failure into the node's
	// coded bad_request refusal (it is the node validModes helper).
	ValidModes(mode, effort string) error
	// AssistantAgent resolves a launcher name to its agent family.
	AssistantAgent(ctx context.Context, launcher string) (string, error)
	// LauncherAgentType maps a launcher/agent name to its canonical agent type.
	LauncherAgentType(name string) string
	// SessionProc reports the registered process agent and liveness for id.
	SessionProc(id string) (agent string, alive, found bool)
	// StateLauncher returns the persisted launcher for id ("" when absent).
	StateLauncher(id string) string
	// ConversationAgent returns the agent the conversation is bound to.
	ConversationAgent(id string) string
}

// ValidateAssistantModes validates a start's mode/effort against the launcher
// it runs on: a Codex start takes Codex's own effort list (ultra included),
// TRAE CLI uses the same vocabulary without auto. Ordinary Claude levels stay
// a cheap check; unknown levels never become valid through a probe.
func ValidateAssistantModes(ctx context.Context, launcher, mode, effort string, p AssistantValidationPort) error {
	if err := p.ValidModes(mode, ""); err != nil {
		return err
	}
	if effort == "" || slices.Contains(assistantEffortLevels, effort) {
		return nil
	}
	if !slices.Contains(proto.CodexEffortLevels, effort) {
		return p.ValidModes(mode, effort)
	}
	if launcher == "" {
		launcher = "claude"
	}
	agent, err := p.AssistantAgent(ctx, launcher)
	if err != nil {
		return err
	}
	return ValidateModesForAgent(p.LauncherAgentType(agent), mode, effort)
}

// ValidateAssistantSessionModes validates a mode/effort change for a live or
// persisted assistant session. A live Codex/TRAE process accepts its own
// vocabulary; an unknown effort on a non-Codex launcher falls back to the
// strict Claude check, preserving the historical tolerance.
func ValidateAssistantSessionModes(ctx context.Context, id, mode, effort string, p AssistantValidationPort) error {
	if err := p.ValidModes(mode, ""); err != nil {
		return err
	}
	if effort == "" || slices.Contains(assistantEffortLevels, effort) {
		return nil
	}
	if !slices.Contains(proto.CodexEffortLevels, effort) {
		return p.ValidModes(mode, effort)
	}
	if agent, alive, found := p.SessionProc(id); found && alive {
		if agent == "codex" || agent == traexAgent {
			return nil
		}
		return p.ValidModes(mode, effort)
	}
	launcher := p.StateLauncher(id)
	if launcher == "" {
		if agent := p.ConversationAgent(id); agent == "codex" || agent == traexAgent {
			return nil
		}
	}
	if err := ValidateAssistantModes(ctx, launcher, mode, effort, p); err != nil {
		if strings.Contains(err.Error(), "unknown effort level") {
			return p.ValidModes(mode, effort)
		}
		return err
	}
	return nil
}

// AutoModeServerEnv is the environment variable naming a configured
// auto-mode classifier server. A gateway start that already has one must not
// downgrade the default permission mode.
const AutoModeServerEnv = "CLAUDE_CODE_AUTO_MODE_SERVER"

// GatewayDefaultMode returns proto.ModeDefault when a fresh Claude Code start
// talks to a non-Anthropic gateway without a configured auto-mode classifier
// server and without an explicit non-auto permissions.defaultMode.
func GatewayDefaultMode(anthropic bool, classifier, settingsMode string) string {
	if anthropic || strings.TrimSpace(classifier) != "" || (settingsMode != "" && settingsMode != "auto") {
		return ""
	}
	return proto.ModeDefault
}
