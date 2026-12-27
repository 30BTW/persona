package topicsnapshot

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// recentLimit caps how many recent handed_off/resolved topics may follow needs_action items.
	recentLimit = 3
	// Per-field UTF-8 byte caps prevent a single verbose topic from crowding out sibling topics.
	titleMaxBytes  = 140
	detailMaxBytes = 100
)

// Fit renders snap's live topics in at most maxBytes of valid UTF-8: needs_action newest first, then up to three recent
// handed_off/resolved ones, each clipped, with the count of those left out. "" when nothing live fits.
func Fit(snap *db.AssistantConversationTopicSnapshot, language string, maxBytes int) string {
	if snap == nil || maxBytes <= 0 || len(snap.Topics) == 0 {
		return ""
	}
	var pending, recent []db.AssistantConversationTopicRow
	for _, row := range snap.Topics {
		if row.DeletedAt != nil {
			continue
		}
		if cleanSnapshotText(row.Title) == "" {
			continue
		}
		switch row.Status {
		case "needs_action":
			pending = append(pending, row)
		case "handed_off", "resolved":
			recent = append(recent, row)
		}
	}
	totalLive := len(pending) + len(recent)
	if totalLive == 0 {
		return ""
	}
	slices.SortFunc(pending, func(a, b db.AssistantConversationTopicRow) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	slices.SortFunc(recent, func(a, b db.AssistantConversationTopicRow) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if a.Status != b.Status {
			if a.Status == "handed_off" {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if len(recent) > recentLimit {
		recent = recent[:recentLimit]
	}

	candidates := make([]prompts.ConversationTopicEntry, 0, len(pending)+len(recent))
	for _, row := range pending {
		candidates = append(candidates, entryOf(row))
	}
	for _, row := range recent {
		candidates = append(candidates, entryOf(row))
	}

	out := prompts.ConversationTopicsSnapshot{Language: language}
	for _, cand := range candidates {
		try := out
		try.Entries = append(slices.Clip(out.Entries), cand)
		try.Omitted = totalLive - len(try.Entries)
		if len(prompts.RenderConversationTopicsSnapshot(try)) <= maxBytes {
			out = try
			continue
		}
		if cand.Detail != "" {
			noDetail := cand
			noDetail.Detail = ""
			try.Entries = append(slices.Clip(out.Entries), noDetail)
			if len(prompts.RenderConversationTopicsSnapshot(try)) <= maxBytes {
				out = try
				continue
			}
		}
		if len(out.Entries) == 0 {
			base := cand
			base.Detail = ""
			if clipped, ok := fitFirst(language, base, totalLive-1, maxBytes); ok {
				out.Entries = []prompts.ConversationTopicEntry{clipped}
				out.Omitted = totalLive - 1
			}
		}
		break
	}
	if len(out.Entries) == 0 {
		return ""
	}
	out.Omitted = totalLive - len(out.Entries)
	rendered := prompts.RenderConversationTopicsSnapshot(out)
	if len(rendered) > maxBytes || !utf8.ValidString(rendered) {
		return ""
	}
	return rendered
}

func cleanSnapshotText(s string) string {
	return textfmt.OneLine(strings.ToValidUTF8(s, ""))
}

func entryOf(row db.AssistantConversationTopicRow) prompts.ConversationTopicEntry {
	title := textfmt.ClipBytes(cleanSnapshotText(row.Title), titleMaxBytes)
	detail := ""
	switch row.Status {
	case "resolved":
		if res := cleanSnapshotText(row.Resolution); res != "" {
			detail = textfmt.ClipBytes(res, detailMaxBytes)
		}
	case "handed_off":
		if res := cleanSnapshotText(row.Resolution); res != "" {
			detail = textfmt.ClipBytes(res, detailMaxBytes)
		} else if todoID := cleanSnapshotText(row.TodoID); todoID != "" {
			detail = textfmt.ClipBytes(todoID, detailMaxBytes)
		}
	}
	return prompts.ConversationTopicEntry{
		Status: row.Status,
		Title:  title,
		Detail: detail,
	}
}

func fitFirst(language string, entry prompts.ConversationTopicEntry, omitted, maxBytes int) (prompts.ConversationTopicEntry, bool) {
	if entry.Title == "" || maxBytes <= 0 {
		return prompts.ConversationTopicEntry{}, false
	}
	check := func(clipped string) bool {
		if clipped == "" || clipped == "…" {
			return false
		}
		try := prompts.ConversationTopicsSnapshot{
			Language: language,
			Entries:  []prompts.ConversationTopicEntry{{Status: entry.Status, Title: clipped}},
			Omitted:  omitted,
		}
		rendered := prompts.RenderConversationTopicsSnapshot(try)
		return len(rendered) <= maxBytes && utf8.ValidString(rendered)
	}
	if check(entry.Title) {
		return entry, true
	}
	// ContextBody escaping can make rendered length non-monotonic across clip boundaries
	// (for example, an appended ellipsis introducing a word boundary on a context tag).
	// entry.Title is already capped to titleMaxBytes, so scan downward to find the
	// largest valid clipped title without relying on binary-search monotonicity.
	lastClipped := ""
	for b := len(entry.Title) - 1; b > 0; b-- {
		clipped := textfmt.ClipBytes(entry.Title, b)
		if clipped == lastClipped {
			continue
		}
		lastClipped = clipped
		if check(clipped) {
			entry.Title = clipped
			return entry, true
		}
	}
	return prompts.ConversationTopicEntry{}, false
}
