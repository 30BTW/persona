package codexask

import (
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Publishable filters held and dismissed cards and keys the snapshot by
// occurrence and answerability. The caller holds the card book lock.
func Publishable(cards []proto.Interaction, skippable map[string]bool, factWire []byte, now time.Time,
	dismissed map[string]DismissedCard, holds *HoldBook, outsidePrefix string) ([]proto.Interaction, []proto.CodexQuestionID, string, string, map[string]string) {
	var list []proto.Interaction
	var ids []string
	var skipIDs []proto.CodexQuestionID
	var occurrences []string
	var outsideAsks map[string]string
	for _, ix := range cards {
		if _, gone := dismissed[ix.ID]; gone {
			TouchDismissed(dismissed, ix.ID, now) // still asked: still the computer's
			continue
		}
		if holds.Active(ix.ID, now) {
			continue
		}
		list = append(list, ix)
		ids = append(ids, ix.ID)
		occurrence := ix.ID + "\x00" + ix.CreatedAt.UTC().Format(time.RFC3339Nano)
		if ix.QuestionSourceUnavailable {
			occurrence += ":unavailable"
		}
		if ix.TerminalOnly {
			occurrence += ":terminal"
		}
		if skippable[ix.ID] {
			skipIDs = append(skipIDs, proto.CodexQuestionID(ix.ID))
			occurrence += ":skippable"
		}
		occurrences = append(occurrences, occurrence)
		if strings.HasPrefix(ix.ID, outsidePrefix) {
			if outsideAsks == nil {
				outsideAsks = map[string]string{}
			}
			outsideAsks[ix.SessionID] = ix.ID
		}
	}
	sort.Strings(ids)
	sort.Strings(occurrences)
	key := strings.Join(occurrences, ",") + ":" + ShortHash(string(factWire))

	return list, skipIDs, strings.Join(ids, ","), key, outsideAsks
}

// OutsideTransition keeps removed sessions approvable until the new snapshot
// has withdrawn their cards, while new sessions need approval before publication.
func OutsideTransition(previous, outsideAsks map[string]string) (during map[string]string, added, removed, changed bool) {
	for sid := range outsideAsks {
		if previous[sid] == "" {
			added = true
			break
		}
	}
	for sid := range previous {
		if outsideAsks[sid] == "" {
			removed = true
			break
		}
	}
	changed = !maps.Equal(previous, outsideAsks)
	if added && removed {
		merged := maps.Clone(previous)
		maps.Copy(merged, outsideAsks)
		previous = merged
	} else if !removed {
		previous = outsideAsks
	}

	return previous, added, removed, changed
}
