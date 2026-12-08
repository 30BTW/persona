package memorydream

import (
	"cmp"
	"context"
	"html"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	StyleMaxPages      = 10
	StyleMaxWatermarks = 1024
)

type StyleSentStore interface {
	SentAsUsers(ctx context.Context, before int64, limit int, connector string) ([]db.SentAsUser, int64, error)
}

var _ StyleSentStore = (*db.DB)(nil)

type StyleEntityProgress = assistantwire.MemoryDreamStyleEntityCheckpoint
type StyleProgress = assistantwire.MemoryDreamStyleCheckpoint

func ScanStyleSentRows(ctx context.Context, ledger StyleSentStore, cutoff time.Time) ([]db.SentAsUser, bool) {
	var (
		before int64
		out    []db.SentAsUser
	)
	for range StyleMaxPages {
		if ctx.Err() != nil {
			return nil, false
		}
		page, next, err := ledger.SentAsUsers(ctx, before, db.SentAsUserMost, "")
		if err != nil {
			return nil, false
		}
		reachedCutoff := false
		for _, row := range page {
			if !row.At.IsZero() && row.At.Before(cutoff) {
				reachedCutoff = true
				break
			}
			out = append(out, row)
		}
		if reachedCutoff || next <= 0 || next == before {
			break
		}
		before = next
	}
	return out, true
}

func NodeSentConversationMessagePath(p string) (string, bool) {
	segs := strings.Split(strings.Trim(strings.TrimSpace(p), "/"), "/")
	if len(segs) == 3 &&
		segs[0] == "conversations" && segs[1] != "" && segs[1] != "*" &&
		segs[2] == "messages" {
		return segs[1], true
	}
	if len(segs) == 5 &&
		segs[0] == "conversations" && segs[1] != "" && segs[1] != "*" &&
		segs[2] == "messages" && segs[3] != "" && segs[3] != "*" &&
		segs[4] == "replies" {
		return segs[1], true
	}
	return "", false
}

func NormalizeStylePrivacyText(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '！' && r <= '～' { // i18n-ignore: ASCII fullwidth normalization for PII screening
			return r - '！' + '!' // i18n-ignore: ASCII fullwidth normalization for PII screening
		}
		return r
	}, html.UnescapeString(s))
}

func stripDreamStyleExplicitTruncationMarker(s string) (trimmed string, hadMarker bool) {
	trimmed = strings.TrimSpace(s)
	for _, suffix := range []string{"[Message truncated]", "[message truncated]", "[truncated]"} {
		if before, ok := strings.CutSuffix(trimmed, suffix); ok {
			return strings.TrimSpace(before), true
		}
	}
	return trimmed, false
}

func stripDreamStyleEllipsis(s string) (trimmed string, hadEllipsis bool) {
	trimmed = strings.TrimSpace(s)
	for _, suffix := range []string{"...", "…"} {
		if before, ok := strings.CutSuffix(trimmed, suffix); ok {
			return strings.TrimSpace(before), true
		}
	}
	return trimmed, false
}

func IsStyleTruncationPseudoDiff(rawBefore, rawAfter, normBefore, normAfter string, clippedMinRunes int) bool {
	bTrim, bExplicit := stripDreamStyleExplicitTruncationMarker(normBefore)
	aTrim, aExplicit := stripDreamStyleExplicitTruncationMarker(normAfter)
	if bExplicit || aExplicit {
		if bTrim == "" || aTrim == "" || bTrim == aTrim {
			return true
		}
		if bExplicit && strings.HasPrefix(aTrim, bTrim) {
			return true
		}
		if aExplicit && strings.HasPrefix(bTrim, aTrim) {
			return true
		}
	}

	rawBeforeRunes := utf8.RuneCountInString(rawBefore)
	rawAfterRunes := utf8.RuneCountInString(rawAfter)
	bEllipTrim, bHasEllip := stripDreamStyleEllipsis(normBefore)
	aEllipTrim, aHasEllip := stripDreamStyleEllipsis(normAfter)
	bClippedEllip := bHasEllip && rawBeforeRunes >= clippedMinRunes
	aClippedEllip := aHasEllip && rawAfterRunes >= clippedMinRunes
	if bClippedEllip && (bEllipTrim == "" || bEllipTrim == aEllipTrim || strings.HasPrefix(aEllipTrim, bEllipTrim)) {
		return true
	}
	if aClippedEllip && (aEllipTrim == "" || aEllipTrim == bEllipTrim || strings.HasPrefix(bEllipTrim, aEllipTrim)) {
		return true
	}

	if rawBeforeRunes >= connector.SentTextMost || rawAfterRunes >= connector.SentTextMost {
		if strings.HasPrefix(normBefore, normAfter) || strings.HasPrefix(normAfter, normBefore) {
			return true
		}
		if bHasEllip && bEllipTrim != "" && strings.HasPrefix(normAfter, bEllipTrim) {
			return true
		}
		if aHasEllip && aEllipTrim != "" && strings.HasPrefix(normBefore, aEllipTrim) {
			return true
		}
	}
	return false
}

func ClipStyleDiffPair(before, after string, maxRunes, maxBytes int, clip func(string, int, int) string) (string, string) {
	if utf8.RuneCountInString(before) <= maxRunes && len(before) <= maxBytes &&
		utf8.RuneCountInString(after) <= maxRunes && len(after) <= maxBytes {
		return before, after
	}
	br := []rune(before)
	ar := []rune(after)
	pre := 0
	for pre < len(br) && pre < len(ar) && br[pre] == ar[pre] {
		pre++
	}
	suf := 0
	for suf < len(br)-pre && suf < len(ar)-pre && br[len(br)-1-suf] == ar[len(ar)-1-suf] {
		suf++
	}
	bClip := clipDreamStyleRunesAround(br, pre, len(br)-suf, maxRunes, maxBytes, clip)
	aClip := clipDreamStyleRunesAround(ar, pre, len(ar)-suf, maxRunes, maxBytes, clip)
	return bClip, aClip
}

func clipDreamStyleRunesAround(runes []rune, diffStart, diffEnd, maxRunes, maxBytes int, clip func(string, int, int) string) string {
	s := string(runes)
	if len(runes) <= maxRunes && len(s) <= maxBytes {
		return s
	}
	if diffStart < 0 {
		diffStart = 0
	}
	if diffEnd < diffStart {
		diffEnd = diffStart
	}
	if diffEnd > len(runes) {
		diffEnd = len(runes)
	}
	// Reserve room for up to two ellipsis markers ("…").
	budgetRunes := max(maxRunes-2, 16)
	start := 0
	end := len(runes)
	if len(runes) > budgetRunes {
		diffLen := diffEnd - diffStart
		if diffLen >= budgetRunes {
			start = diffStart
			end = min(diffStart+budgetRunes, len(runes))
		} else {
			pad := (budgetRunes - diffLen) / 2
			start = max(diffStart-pad, 0)
			end = start + budgetRunes
			if end > len(runes) {
				end = len(runes)
				start = max(end-budgetRunes, 0)
			}
		}
	}
	var b strings.Builder
	if start > 0 {
		b.WriteString("…")
	}
	b.WriteString(strings.TrimSpace(string(runes[start:end])))
	if end < len(runes) {
		b.WriteString("…")
	}
	res := b.String()
	if utf8.RuneCountInString(res) > maxRunes || len(res) > maxBytes {
		return clip(res, maxRunes, maxBytes)
	}
	return res
}

func MaxStyleWatermark(progress StyleProgress, keys []string) int64 {
	var best int64
	for _, k := range keys {
		if st, ok := progress.Entities[k]; ok && st.LastProcessedID > best {
			best = st.LastProcessedID
		}
	}
	return best
}

func SetStyleWatermark(progress *StyleProgress, key string, id int64, now time.Time, oldestScannedID int64, cutoff time.Time) {
	if progress == nil || key == "" || id <= 0 {
		return
	}
	if progress.Entities == nil {
		progress.Entities = map[string]StyleEntityProgress{}
	}
	cur := progress.Entities[key]
	if id < cur.LastProcessedID {
		id = cur.LastProcessedID
	}
	progress.Entities[key] = StyleEntityProgress{
		LastProcessedID: id,
		UpdatedAt:       now,
	}
	pruneDreamStyleWatermarks(progress, oldestScannedID, cutoff)
}

func dreamStyleWatermarkExpired(st StyleEntityProgress, oldestScannedID int64, cutoff time.Time) bool {
	if oldestScannedID > 0 && st.LastProcessedID < oldestScannedID {
		return true
	}
	if !cutoff.IsZero() && !st.UpdatedAt.IsZero() && st.UpdatedAt.Before(cutoff) {
		return true
	}
	return false
}

func pruneDreamStyleWatermarks(progress *StyleProgress, oldestScannedID int64, cutoff time.Time) {
	if progress == nil || len(progress.Entities) <= StyleMaxWatermarks {
		return
	}
	type entry struct {
		key     string
		st      StyleEntityProgress
		expired bool
	}
	entries := make([]entry, 0, len(progress.Entities))
	for k, v := range progress.Entities {
		entries = append(entries, entry{
			key:     k,
			st:      v,
			expired: dreamStyleWatermarkExpired(v, oldestScannedID, cutoff),
		})
	}
	// Evict out-of-window expired watermarks first so active entities within the current
	// scan window (at most floor(MaxPages*SentAsUserMost/MinEdits) = 666 < 1024) are never
	// prematurely dropped and re-distilled in a daily loop.
	slices.SortFunc(entries, func(a, b entry) int {
		if a.expired != b.expired {
			if a.expired {
				return -1
			}
			return 1
		}
		if !a.st.UpdatedAt.Equal(b.st.UpdatedAt) {
			if a.st.UpdatedAt.Before(b.st.UpdatedAt) {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.st.LastProcessedID, b.st.LastProcessedID); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	drop := len(entries) - StyleMaxWatermarks
	for i := range drop {
		delete(progress.Entities, entries[i].key)
	}
}
