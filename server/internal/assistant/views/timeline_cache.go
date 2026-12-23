package views

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Only summaries from the same model, prompt and source window can enter prev.
func timelineCacheRows(turns []timelineTurnMaterial, cached map[proto.UserInputItemID]db.TimelineTurnJudgment, modelFP string) map[proto.UserInputItemID]db.TimelineTurnJudgment {
	valid := make(map[proto.UserInputItemID]db.TimelineTurnJudgment)
	for _, t := range turns {
		r, ok := cached[t.item]
		if ok && r.PromptVersion == TimelineImportancePromptVer && r.ModelFP == modelFP &&
			modelFP != "" && strings.HasPrefix(r.ContentHash, t.hash+":") {
			valid[t.item] = r
		} else if ok {
			// Preserve the dependency if this stale row becomes valid again.
			valid[t.item] = db.TimelineTurnJudgment{}
		}
	}
	return valid
}

// takeOverTimelineJudgments gives the job's turns (turns[from:]) that have no judgment under history the one they have
// under an earlier token of the conversation: the token can change with no turn changed (an Antigravity wake notice, a
// segment's source observed again), and all of them would be judged again (#39845). It adds what it takes over to cached
// and valid.
//
// A judgment is taken over for the same item, source window, prompt version and model, and only when the summaries that
// went into its prev are those of judgments valid now. Turns are taken in order, so from the first one that has to be
// judged again on, those that read its summary are too: its new words are not known yet. The two turns before from only
// lend their summaries.
//
// A backfill can begin in the middle of a conversation (cut: a read is bounded, and a busy turn is long). Its first two
// turns then lack part of their window, and judging them without it would change the summaries the next turns were judged
// with, at every step the window moves. A judgment they have, under history or an earlier token, counts when it was made
// of the words the read does show, their own and the turn's between them (timelineContextKey keeps those hashes too);
// what cannot be compared is what no read reaches, and the summaries sent with it. Such turns are not judged: lent holds
// them.
//
// Nothing is taken over from a store that cannot (a test's) or fails, and the turns are then judged as before. failed:
// a judgment there is may have been missed, so no turn is to be given up for having none.
func (c *Component) takeOverTimelineJudgments(ctx context.Context, jst timelineTurnJudgmentStore, job timelineImportanceJob, history, modelFP string, turns []timelineTurnMaterial, from int, cut bool, cached, valid map[proto.UserInputItemID]db.TimelineTurnJudgment) (lent map[proto.UserInputItemID]bool, failed bool) {
	store, ok := jst.(timelineJudgmentMover)
	if !ok || modelFP == "" { // an unknown model's judgments are never valid (timelineCacheRows)
		return nil, false
	}
	partial := func(i int) bool { return cut && i < 2 }
	lent = map[proto.UserInputItemID]bool{}
	fail := func(what string, err error) {
		c.host.Logf("timeline importance: %s judgments of %s: %v", what, textfmt.Short(string(job.session)), err)
		c.timelineImportanceWorkers.noteFailure(job.machine, job.session, time.Now()) // a later read tries again
		failed = true
	}
	var want []db.TimelineTurnJudgment
	for i := max(0, from-2); i < len(turns); i++ {
		t := turns[i]
		if _, ok := cached[t.item]; !ok {
			want = append(want, db.TimelineTurnJudgment{MachineID: job.machine, SessionID: job.session, History: history,
				ItemID: t.item, ContentHash: t.hash, PromptVersion: TimelineImportancePromptVer, ModelFP: modelFP})
		}
	}
	var earlier map[proto.UserInputItemID]db.TimelineTurnJudgment
	if len(want) > 0 {
		var err error
		if earlier, err = store.EarlierTimelineTurnJudgments(ctx, want); err != nil {
			fail("look up earlier", err)
		}
	}
	var taken []db.TimelineTurnJudgment
	for i, t := range turns {
		if r, ok := cached[t.item]; ok {
			if partial(i) && r.PromptVersion == TimelineImportancePromptVer && r.ModelFP == modelFP && timelineJudgedOn(r, t) {
				valid[t.item], lent[t.item] = r, true
			}
			continue
		}
		r, ok := earlier[t.item]
		switch {
		case !ok || !partial(i) && !strings.HasPrefix(r.ContentHash, t.hash+":"):
		case i < from:
			valid[t.item] = r
		case partial(i) || timelineContextMatches(turns, i, valid, r.ContentHash):
			r.Seq = t.seq
			valid[t.item] = r
			taken = append(taken, r)
			if partial(i) {
				lent[t.item] = true
			}
		}
	}
	if len(taken) == 0 {
		return lent, failed
	}
	if err := store.MoveTimelineTurnJudgments(ctx, history, taken); err != nil {
		fail("take over", err)
		for _, r := range taken {
			if !lent[r.ItemID] {
				delete(valid, r.ItemID)
			}
		}
		return lent, failed
	}
	for _, r := range taken {
		r.History = history
		cached[r.ItemID], valid[r.ItemID] = r, r
	}
	c.timelineHighlightsChanged(string(job.session)) // their marks show again, also when no turn is left to judge
	return lent, failed
}

// timelineJudgedOn reports whether r was made of t's words and those of the turns before it that t's hash covers: all of
// its window, or the part a read that begins there shows.
func timelineJudgedOn(r db.TimelineTurnJudgment, t timelineTurnMaterial) bool {
	return slices.Contains(strings.Split(r.ContentHash, ":"), t.hash)
}

// Store source:input[:peers]:source1:source0. The input represents exactly the prev sent
// to the model. A separate field watches summaries first created in the
// same transaction. Those cannot be inputs, but later edits invalidate
// their dependents. Filling other holes leaves the snapshot unchanged.
// source1 and source0 are the source with one and with no turn before it: what a read that begins
// there can compare (timelineJudgedOn). Rows from before they were kept lack them.
func timelineContextKey(turns []timelineTurnMaterial, idx int, sent, peers map[proto.UserInputItemID]db.TimelineTurnJudgment) string {
	t := turns[idx]
	key := t.hash + ":" + timelinePrevKey(turns, idx, sent, 3)
	if len(peers) > 0 {
		if edits := timelinePrevKey(turns, idx, peers, 3); edits[0] != '0' {
			key += ":" + edits
		}
	}
	return key + ":" + timelineTurnContentHash(t.ask, t.answer, t.card, turns[max(0, idx-1):idx]...) + ":" + timelineTurnContentHash(t.ask, t.answer, t.card)
}

func timelineContextMatches(turns []timelineTurnMaterial, idx int, valid map[proto.UserInputItemID]db.TimelineTurnJudgment, key string) bool {
	fields := strings.Split(key, ":")
	if len(fields) > 3 { // source1 and source0
		fields = fields[:len(fields)-2]
	}
	if (len(fields) != 2 && len(fields) != 3) || fields[0] != turns[idx].hash {
		return false
	}
	for _, field := range fields[1:] {
		if len(field) != 33 || field[0] < '0' || field[0] > '3' || timelinePrevKey(turns, idx, valid, field[0]-'0') != field {
			return false
		}
	}
	return true
}

// The low bit selects the immediate predecessor, the next bit the older one.
func timelinePrevKey(turns []timelineTurnMaterial, idx int, rows map[proto.UserInputItemID]db.TimelineTurnJudgment, include byte) string {
	mask := byte(0)
	deps := make(map[proto.UserInputItemID]db.TimelineTurnJudgment, 2)
	for i := max(0, idx-2); i < idx; i++ {
		bit := byte(1 << (idx - 1 - i))
		id := turns[i].item
		if row, ok := rows[id]; ok && include&bit != 0 {
			mask |= bit
			deps[id] = row
		}
	}
	raw, _ := json.Marshal(buildTimelinePrevSummary(turns, idx, deps))
	sum := sha256.Sum256(raw)
	return string('0'+mask) + hex.EncodeToString(sum[:16])
}

func buildTimelinePrevSummary(turns []timelineTurnMaterial, idx int, cached map[proto.UserInputItemID]db.TimelineTurnJudgment) []string {
	start := max(0, idx-2)
	if start >= idx {
		return nil
	}
	var out []string
	used := 0
	for i := start; i < idx; i++ {
		t := turns[i]
		askBit := firstSentenceRunes(t.ask, timelinePrevAskRunes)
		ansBit := firstSentenceRunes(t.answer, timelinePrevAnsRunes)
		if j, ok := cached[t.item]; ok && len(j.Marks) > 0 && strings.TrimSpace(j.Reason) != "" {
			ansBit = "[" + strings.Join(j.Marks, ",") + "] " + clipRunes(j.Reason, timelinePrevAnsRunes)
		}
		line := strings.TrimSpace("U: " + askBit + " | A: " + ansBit)
		if line == "U:  | A:" {
			continue
		}
		n := utf8.RuneCountInString(line)
		if used+n > timelinePrevMaxRunes {
			line = clipRunes(line, max(0, timelinePrevMaxRunes-used))
			if line != "" {
				out = append(out, line)
			}
			break
		}
		used += n
		out = append(out, line)
	}
	return out
}
