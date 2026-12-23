package botcard

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ChannelSelector is the short name a channel goes by in /model.
func ChannelSelector(id string) string {
	if id == "" {
		return "–"
	}
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("@%x", sum[:4])
}

func modelErrorKey(err error) string {
	var m *i18n.Message
	if errors.As(err, &m) && strings.HasPrefix(m.Key, "assistant-feishu_cards.model_") {
		return m.Key
	}
	return "assistant-feishu_cards.model_refused"
}

// ModelSpecText is a setup on one line: runtime, channel, model, effort.
func ModelSpecText(s proto.ExecutionSpec) string {
	part := func(v string) string {
		if v == "" {
			return "–"
		}
		return v
	}
	return strings.Join([]string{part(s.Runtime), ChannelSelector(s.Channel), part(s.Model), part(s.Effort)}, " · ")
}

// ModelReceipt says how a model switch went, for the owner.
func ModelReceipt(l i18n.Lang, r assistantwire.ChatModelSwitchResult, err error) string {
	if err != nil {
		r = assistantwire.ChatModelSwitchResult{ReasonKey: modelErrorKey(err)}
	}
	switch r.Outcome {
	case assistantwire.ChatSwitched:
		return i18n.T(l, "assistant-feishu_cards.model_applied")
	case assistantwire.ChatSwitching:
		return i18n.T(l, "assistant-feishu_cards.model_switching")
	case assistantwire.ChatQueued:
		return i18n.T(l, "assistant-feishu_cards.model_queued")
	}
	key := r.ReasonKey
	if !strings.HasPrefix(key, "assistant-feishu_cards.model_") {
		key = "assistant-feishu_cards.model_refused"
	}
	return i18n.T(l, key) + ModelAlternatives(r.Alternatives)
}

// ModelAlternatives lists up to three setups to pick instead.
func ModelAlternatives(alts []proto.ExecutionSpec) string {
	var out string
	for _, a := range alts[:min(3, len(alts))] {
		out += "\n→ " + ModelSpecText(a)
	}
	return out
}
