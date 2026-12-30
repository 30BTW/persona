package history

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// MinHistoryBodyRunes is the minimum cumulative trimmed visible message body
// length (in runes) required for a history-lane day to enter extraction. Days
// containing only empty/whitespace text or trivial 1-4 rune acknowledgements
// (for example "ok", "+1", or "hi") are skipped structurally before ranking or
// model calls.
const MinHistoryBodyRunes = 5

func isBotKind(kind string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), "bot")
}

func isGroupKind(kind string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), "group")
}

// visibleBodyRunes returns the sum of trimmed rune lengths across parsed
// message bodies.
func visibleBodyRunes(messages []KBMessage) int {
	total := 0
	for _, m := range messages {
		body := strings.TrimSpace(norm.Parse(m.N, m.Text).Body)
		if body == "" {
			continue
		}
		total += utf8.RuneCountInString(body)
	}
	return total
}

// groupHasOwnerOrUnknownTurn reports whether a group-chat day should be
// admitted under owner participation rules: it returns true if any message
// resolves to entry.WhoSelf, or if attribution is unknown/unverifiable for any
// line (unsupported source such as WeChat groups, ambiguous speaker match, or
// empty/"?"/unverified speaker label). It returns false only when every line's
// attribution is resolved/known and none belongs to the owner.
func groupHasOwnerOrUnknownTurn(it QueueItem, meta KBMeta, members []speaker.Person, messages []KBMessage, owner speaker.Owner) bool {
	if len(messages) == 0 {
		return false
	}
	parsed := make([]norm.Line, 0, len(messages))
	for _, m := range messages {
		l := norm.Parse(m.N, m.Text)
		l.AutomatedAuthor = m.AutomatedAuthor
		parsed = append(parsed, l)
	}
	entityKind, chatID, _ := provenance.SplitRef(it.Chat)
	if entityKind == "" {
		entityKind = "chats"
	}
	if chatID == "" {
		chatID = it.Chat
	}
	src := strings.TrimSpace(meta.Source)
	if src == "" {
		src = strings.TrimSpace(it.Source)
	}
	if src == "" && entityKind == "chats" {
		s, _, _ := strings.Cut(chatID, "-")
		src = s
	}
	resolved := speaker.Resolve(speaker.Unit{
		Entity:       entityKind,
		Source:       src,
		Kind:         strings.TrimSpace(meta.Kind),
		ID:           chatID,
		MailSourceID: strings.TrimSpace(meta.SourceID),
		Tags:         meta.Tags,
		Members:      members,
		Lines:        parsed,
	}, owner)
	for _, l := range parsed {
		if resolved.Who[l.N] == entry.WhoSelf {
			return true
		}
	}
	for _, l := range parsed {
		why := resolved.Why[l.N]
		sp := strings.TrimSpace(l.Speaker)
		if why == speaker.WhyUnsupported || why == speaker.WhyAmbiguous || sp == "" || sp == "?" || sp == voice.UnverifiedSpeaker {
			return true
		}
	}
	return false
}

// checkChatStructuralAdmission applies chat-metadata structural checks right
// before a fresh model call (reusing the lazily resolved meta so the planning
// scan and zero-model archive replay perform zero extra metadata RPCs).
//
// Group-chat owner filtering fails open whenever chat metadata cannot be read,
// owner identity attribution is unavailable/unconfigured, or any line has
// unsupported/ambiguous/anonymous/unverified attribution.
func checkChatStructuralAdmission(ctx context.Context, it QueueItem, messages []KBMessage, meta KBMeta, metaOK bool, members []speaker.Person, speakerCtx *speakerContextCache) string {
	if !metaOK {
		return ""
	}
	if isBotKind(meta.Kind) {
		return SkipReasonBotChat
	}
	if isGroupKind(meta.Kind) && speakerCtx != nil {
		if owner, known := speakerCtx.resolveOwnerWithStatus(ctx); known {
			if !groupHasOwnerOrUnknownTurn(it, meta, members, messages, owner) {
				return SkipReasonNoOwnerGroup
			}
		}
	}
	return ""
}
