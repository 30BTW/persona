package scheduledrun

import (
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// SilentRun reports whether the latest, already-delimited turn is the scheduled run's silent terminal turn.
func SilentRun(items []proto.Item, promptRunID, prompt string, ran bool) bool {
	if !silentTurn(items) {
		return false
	}
	if promptRunID != "" {
		item := items[0]
		source := prompts.ItemSource(item)
		if item.Role != "user" || item.Kind != proto.KindText || item.Queued || item.ClientMsgID != "" || item.From != "" ||
			source == nil || source.ScheduleRunID != promptRunID || (source.Kind != proto.SourcePatrol && source.Kind != proto.SourceFollowup) {
			return false
		}
	} else {
		ask := ""
		for _, it := range items {
			if it.Kind == proto.KindText && it.Role == "user" && strings.TrimSpace(it.Text) != "" {
				ask = strings.TrimSpace(it.Text)
				break
			}
		}
		if !RunAsk(ask, prompt) {
			return false
		}
	}
	if ran {
		return true
	}
	for _, it := range items {
		if it.TurnDuration != nil || it.Kind == "turn_duration" {
			return true
		}
	}
	return false
}

func silentTurn(items []proto.Item) bool {
	if len(items) == 0 {
		return false
	}
	stopped := false
	for _, it := range items {
		if it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice {
			stopped = true
		}
		if it.Role != "assistant" {
			continue
		}
		switch it.Kind {
		case proto.KindToolUse, proto.KindImage:
			return false
		case proto.KindText:
			if strings.TrimSpace(it.Text) != "" {
				return false
			}
		}
	}
	return !stopped
}

// RunAsk reports whether ask is the exact scheduled prompt, optionally following its rendered header.
func RunAsk(ask, prompt string) bool {
	ask, prompt = strings.TrimSpace(ask), strings.TrimSpace(prompt)
	if prompt == "" {
		return false
	}
	if ask == prompt {
		return true
	}
	_, rest, ok := strings.Cut(ask, "\n\n"+prompt)
	return ok && (rest == "" || strings.HasPrefix(rest, "\n"))
}
