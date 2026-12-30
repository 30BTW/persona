package transcript

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const rapidTROwnerID = "owner-1"

func rapidTRText(rt *rapid.T, name string) string {
	words := rapid.SliceOfN(rapid.SampledFrom([]string{"check", "the", "results", "now", "task", "summary", "please", "show"}), 1, 4).Draw(rt, name)
	return strings.Join(words, " ")
}

// rapidTRSequencedItems generates chronologically increasing items covering turn inputs,
// queued/wake rows, tool items, durations, notices, compactions and retired segments.
func rapidTRSequencedItems(rt *rapid.T) []proto.Item {
	n := rapid.IntRange(0, 14).Draw(rt, "n")
	items := make([]proto.Item, 0, n)
	seq := 0
	var inputIDs []string
	for i := range n {
		// Most steps advance Seq; a minority share the previous Seq to form one multi-item record.
		if i == 0 || rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("advance%d", i)) != 0 {
			seq++
		}
		id := fmt.Sprintf("item%d#%d", i, i)
		item := proto.Item{ID: id, Seq: seq, TS: time.Unix(int64(100+i), 0).UTC()}
		switch kind := rapid.IntRange(0, 13).Draw(rt, fmt.Sprintf("kind%d", i)); kind {
		case 0, 1, 2: // turn-starting user text
			item.Role = "user"
			item.Kind = proto.KindText
			item.Text = rapidTRText(rt, fmt.Sprintf("text%d", i))
			inputIDs = append(inputIDs, id)
		case 3: // turn-starting user image
			item.Role = "user"
			item.Kind = proto.KindImage
			inputIDs = append(inputIDs, id)
		case 4: // queued user interjection
			item.Role = "user"
			item.Kind = proto.KindText
			item.Queued = true
			item.Text = rapidTRText(rt, fmt.Sprintf("steer%d", i))
		case 5: // wake input
			item.Role = "user"
			item.Kind = proto.KindText
			item.Wake = true
			item.Text = rapidTRText(rt, fmt.Sprintf("wake%d", i))
			inputIDs = append(inputIDs, id)
		case 6: // assistant text
			item.Role = "assistant"
			item.Kind = proto.KindText
			item.Text = rapidTRText(rt, fmt.Sprintf("reply%d", i))
		case 7: // tool use
			item.Role = "assistant"
			item.Kind = proto.KindToolUse
			item.ToolUseID = fmt.Sprintf("tool-%d", i)
			item.ToolName = "Bash"
		case 8: // tool result
			item.Role = "user"
			item.Kind = proto.KindToolResult
			item.ToolUseID = fmt.Sprintf("tool-%d", i)
		case 9: // task note
			item.Role = "user"
			item.Kind = proto.KindText
			item.Task = &proto.TaskNote{TaskID: "bg-1"}
			item.Text = rapidTRText(rt, fmt.Sprintf("task%d", i))
		case 10: // turn_duration naming an earlier input or none
			item.Role = "system"
			item.Kind = "turn_duration"
			userID := ""
			if len(inputIDs) > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("nameInput%d", i)) {
				userID = inputIDs[rapid.IntRange(0, len(inputIDs)-1).Draw(rt, fmt.Sprintf("whichInput%d", i))]
			}
			item.TurnDuration = &proto.TurnDuration{UserItemID: userID}
		case 11: // interrupted notice
			item.Role = "system"
			item.Kind = proto.KindNotice
			item.Text = InterruptedNotice
		case 12: // compact boundary notice
			item.Role = "system"
			item.Kind = proto.KindNotice
			item.Compact = &proto.Compact{}
		default: // retired assistant text
			item.Role = "assistant"
			item.Kind = proto.KindText
			item.Text = rapidTRText(rt, fmt.Sprintf("old%d", i))
			item.RetiredSegment = true
		}
		items = append(items, item)
	}
	return items
}

// TestRapidTranscriptSettledTurnMask checks mask invariants, append transitions and the
// ActiveTurnStartSeq boundary contract against generated transcript sequences.
func TestRapidTranscriptSettledTurnMask(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		items := rapidTRSequencedItems(rt)
		mask := SettledTurnMask(items)
		if len(mask) != len(items) {
			rt.Fatalf("mask length = %d, want %d", len(mask), len(items))
		}
		for i, it := range items {
			if it.RetiredSegment && !mask[i] {
				rt.Fatalf("retired item %d is not settled", i)
			}
		}
		// SettledTurnItems is exactly the mask-filtered subsequence.
		settled := SettledTurnItems(items)
		var want []proto.Item
		for i, it := range items {
			if mask[i] {
				want = append(want, it)
			}
		}
		if len(settled) != len(want) {
			rt.Fatalf("SettledTurnItems len = %d, want %d", len(settled), len(want))
		}
		for i := range want {
			if settled[i].ID != want[i].ID || settled[i].Seq != want[i].Seq {
				rt.Fatalf("SettledTurnItems[%d] = (%s,%d), want (%s,%d)", i, settled[i].ID, settled[i].Seq, want[i].ID, want[i].Seq)
			}
		}
		// Appending items can only settle more of the earlier ones.
		for k := range len(items) + 1 {
			prefix := SettledTurnMask(items[:k])
			for i := range prefix {
				if prefix[i] && !mask[i] {
					rt.Fatalf("mask for prefix %d marks item %d settled but full mask does not", k, i)
				}
			}
		}
		// ActiveTurnStartSeq agrees with the mask on the settled prefix.
		beforeSeq, throughSeq, ok := ActiveTurnStartSeq(items)
		if !ok {
			if beforeSeq != 0 || throughSeq != 0 {
				rt.Fatalf("ActiveTurnStartSeq !ok = (%d, %d)", beforeSeq, throughSeq)
			}
			for _, it := range items {
				if isSettledTurnInputForTest(it) && it.Seq > 0 {
					rt.Fatalf("ActiveTurnStartSeq !ok although input %q has Seq %d", it.ID, it.Seq)
				}
			}
		} else {
			if (beforeSeq > 0) == (throughSeq > 0) {
				rt.Fatalf("ActiveTurnStartSeq = (%d, %d, true), want exactly one boundary", beforeSeq, throughSeq)
			}
			for i, it := range items {
				if it.Seq <= 0 || it.RetiredSegment {
					continue
				}
				if throughSeq > 0 {
					if it.Seq < throughSeq && !mask[i] {
						rt.Fatalf("item %d seq %d before throughSeq %d is not settled", i, it.Seq, throughSeq)
					}
					if it.Seq > throughSeq && mask[i] {
						rt.Fatalf("item %d seq %d after throughSeq %d is settled", i, it.Seq, throughSeq)
					}
				}
				if beforeSeq > 0 && it.Seq < beforeSeq && !mask[i] {
					rt.Fatalf("item %d seq %d before beforeSeq %d is not settled", i, it.Seq, beforeSeq)
				}
			}
		}
	})
}

// isSettledTurnInputForTest restates the documented turn-starting input contract as a test
// oracle for the mask and boundary invariants below.
func isSettledTurnInputForTest(it proto.Item) bool {
	if it.Queued {
		return false
	}
	if it.Wake {
		return true
	}
	if it.Role != "user" || it.ToolUseID != "" || it.Task != nil {
		return false
	}
	return it.Kind == proto.KindText || it.Kind == proto.KindImage
}

// TestRapidTranscriptSettledTurnAppends checks the two documented transition rules: a newer
// turn-starting input settles everything before it, and a valid closing marker does too.
func TestRapidTranscriptSettledTurnAppends(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		items := rapidTRSequencedItems(rt)
		maxSeq := 0
		for _, it := range items {
			if it.Seq > maxSeq {
				maxSeq = it.Seq
			}
		}
		newSeq := maxSeq + 1

		withInput := append(slices.Clone(items), proto.Item{
			ID: "appended-input#0", Seq: newSeq, Role: "user", Kind: proto.KindText, Text: "new owner turn",
		})
		mask := SettledTurnMask(withInput)
		for i := range items {
			if !mask[i] {
				rt.Fatalf("append input seq %d did not settle prior item %d (%s seq=%d)", newSeq, i, items[i].ID, items[i].Seq)
			}
		}
		if mask[len(items)] {
			rt.Fatal("appended turn input is settled by itself")
		}

		withClose := append(slices.Clone(items), proto.Item{
			ID: "appended-compact#0", Seq: newSeq, Role: "system", Kind: proto.KindNotice, Compact: &proto.Compact{},
		})
		closeMask := SettledTurnMask(withClose)
		for i := range items {
			if !closeMask[i] {
				rt.Fatalf("append compact seq %d did not settle prior item %d (%s seq=%d)", newSeq, i, items[i].ID, items[i].Seq)
			}
		}
		if closeMask[len(items)] {
			rt.Fatal("appended closing marker is settled by itself")
		}

		// A turn_duration naming the trailing input group closes the appended turn.
		tailSeq := newSeq + 1
		tail := append(slices.Clone(items), proto.Item{
			ID: "tail-input#0", Seq: tailSeq, Role: "user", Kind: proto.KindText, Text: "tail prompt",
		})
		closedTail := append(tail, proto.Item{
			ID: "tail-close#0", Seq: tailSeq + 1, Role: "system", Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{UserItemID: "tail-input#0"},
		})
		tailMask := SettledTurnMask(closedTail)
		for i := range tail {
			if !tailMask[i] {
				rt.Fatalf("matching turn_duration did not settle prior item %d (%s)", i, tail[i].ID)
			}
		}
		if tailMask[len(tail)] {
			rt.Fatal("closing turn_duration is settled by itself")
		}
	})
}

// TestRapidTranscriptWithoutEarlierTurnEnds checks that only turn_duration records naming an
// older input group are removed, against a small group-tracking comparison model, and that the transform is
// idempotent.
func TestRapidTranscriptWithoutEarlierTurnEnds(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 12).Draw(rt, "n")
		items := make([]proto.Item, 0, n)
		var groupIDs map[string]bool
		opened := false
		seq := 0
		wantDropped := make([]bool, 0, n)
		for i := range n {
			seq++
			item := proto.Item{ID: fmt.Sprintf("item%d#0", i), Seq: seq}
			drop := false
			switch kind := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("kind%d", i)); kind {
			case 0, 1: // new turn-starting input resets the current group
				item.Role = "user"
				item.Kind = proto.KindText
				item.Text = rapidTRText(rt, fmt.Sprintf("input%d", i))
				inputID := item.ID
				items = append(items, item)
				wantDropped = append(wantDropped, false)
				groupIDs = map[string]bool{inputID: true}
				opened = true
				continue
			case 2: // queued interjection joins the current group without opening one
				item.Role = "user"
				item.Kind = proto.KindText
				item.Queued = true
				item.Text = rapidTRText(rt, fmt.Sprintf("queued%d", i))
				items = append(items, item)
				wantDropped = append(wantDropped, false)
				if groupIDs != nil {
					groupIDs[item.ID] = true
				}
				continue
			case 3: // assistant reply ends the active opening but keeps the group IDs
				item.Role = "assistant"
				item.Kind = proto.KindText
				item.Text = rapidTRText(rt, fmt.Sprintf("reply%d", i))
				items = append(items, item)
				wantDropped = append(wantDropped, false)
				continue
			case 4: // turn_duration naming a current, old, queued or unknown ID
				item.Role = "system"
				item.Kind = "turn_duration"
				var userID string
				switch pick := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("pick%d", i)); {
				case pick == 0:
					userID = ""
				case pick == 1 && len(groupIDs) > 0:
					ids := make([]string, 0, len(groupIDs))
					for id := range groupIDs {
						ids = append(ids, id)
					}
					sort.Strings(ids)
					userID = ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("idPick%d", i))]
				case pick == 2:
					userID = fmt.Sprintf("old-%d#0", rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("oldPick%d", i)))
				default:
					userID = "missing#0"
				}
				item.TurnDuration = &proto.TurnDuration{UserItemID: userID}
				if opened && userID != "" && !groupIDs[userID] {
					drop = true
				}
			default: // other notice/content resets active opening
				item.Role = "system"
				item.Kind = proto.KindNotice
				item.Text = "other notice"
			}
			items = append(items, item)
			wantDropped = append(wantDropped, drop)
		}
		out := WithoutEarlierTurnEnds(items)
		var want []proto.Item
		for i, it := range items {
			if !wantDropped[i] {
				want = append(want, it)
			}
		}
		if len(out) != len(want) {
			rt.Fatalf("WithoutEarlierTurnEnds kept %d items, want %d (dropped %v)", len(out), len(want), wantDropped)
		}
		for i := range want {
			if out[i].ID != want[i].ID {
				rt.Fatalf("kept item %d = %q, want %q", i, out[i].ID, want[i].ID)
			}
			if out[i].Kind != "turn_duration" && out[i].ID != want[i].ID {
				rt.Fatalf("non-duration item %d changed", i)
			}
		}
		again := WithoutEarlierTurnEnds(out)
		if len(again) != len(out) {
			rt.Fatalf("WithoutEarlierTurnEnds is not idempotent: %d then %d", len(out), len(again))
		}
		for i := range again {
			if again[i].ID != out[i].ID {
				rt.Fatalf("idempotent pass changed item %d: %q vs %q", i, again[i].ID, out[i].ID)
			}
		}
	})
}

// TestRapidTranscriptTurnsBegunByMonotonic checks that TurnsBegunBy returns an exact prefix
// whose length never decreases as the cutoff moves later.
func TestRapidTranscriptTurnsBegunByMonotonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		items := rapidTRSequencedItems(rt)
		t1 := time.Unix(int64(rapid.IntRange(95, 110).Draw(rt, "t1")), 0).UTC()
		t2 := time.Unix(int64(rapid.IntRange(int(t1.Unix()), 115).Draw(rt, "t2")), 0).UTC()
		begun1, later1 := TurnsBegunBy(items, t1)
		begun2, later2 := TurnsBegunBy(items, t2)
		if len(begun1) > len(begun2) {
			rt.Fatalf("TurnsBegunBy(t1=%v) = %d items, TurnsBegunBy(t2=%v) = %d; moving the cutoff later shortened the prefix",
				t1, len(begun1), t2, len(begun2))
		}
		for name, got := range map[string]struct {
			begun []proto.Item
			later bool
		}{"t1": {begun1, later1}, "t2": {begun2, later2}} {
			if got.later != (len(got.begun) < len(items)) {
				rt.Fatalf("%s later = %v with begun %d of %d", name, got.later, len(got.begun), len(items))
			}
			for i := range got.begun {
				if got.begun[i].ID != items[i].ID {
					rt.Fatalf("%s begun is not a prefix at index %d: %q vs %q", name, i, got.begun[i].ID, items[i].ID)
				}
			}
		}
		if len(begun1) != len(begun2) {
			for i := range begun1 {
				if begun1[i].ID != begun2[i].ID {
					rt.Fatalf("prefixes of different lengths disagree at %d", i)
				}
			}
		}
	})
}

// rapidTROwnerItems builds the owner prompt plus a random prefix of unrelated items.
func rapidTROwnerItems(rt *rapid.T, ownerText string) []proto.Item {
	items := []proto.Item{
		{ID: "earlier#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "earlier reply"},
		{ID: "earlier-u#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "earlier message", ClientMsgID: "owner-0"},
	}
	if !rapid.Bool().Draw(rt, "withPrefix") {
		items = nil
	}
	items = append(items, proto.Item{
		ID: "owner#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: ownerText, ClientMsgID: rapidTROwnerID,
	})
	return items
}

// TestRapidTranscriptTurnResumeOwnerMatching checks owner selection, exclusion flags and
// non-resumable commands with randomized payloads.
func TestRapidTranscriptTurnResumeOwnerMatching(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		text := rapidTRText(rt, "ownerText")
		style := rapid.SampledFrom([]string{"normal", "hash", "hashTrimmed", "hashWrong", "mismatch", "emptyID"}).Draw(rt, "style")
		items := rapidTROwnerItems(rt, text)
		ownerIdx := len(items) - 1
		ownerID := rapidTROwnerID
		var hash []byte
		switch style {
		case "normal":
		case "hash":
			items[ownerIdx].ClientMsgID = ""
			sum := sha256.Sum256([]byte(text))
			hash = sum[:]
			ownerID = "app-owner"
		case "hashTrimmed":
			items[ownerIdx].ClientMsgID = ""
			items[ownerIdx].Text = "  " + text + "  "
			sum := sha256.Sum256([]byte(text))
			hash = sum[:]
			ownerID = "app-owner"
		case "hashWrong":
			items[ownerIdx].ClientMsgID = ""
			sum := sha256.Sum256([]byte(text + " other"))
			hash = sum[:]
			ownerID = "app-owner"
		case "mismatch":
			items[ownerIdx].ClientMsgID = "different-id"
		case "emptyID":
			items[ownerIdx].ClientMsgID = ""
			ownerID = ""
		}
		want := TurnResumeEligible
		if style == "hashWrong" || style == "mismatch" {
			want = TurnResumeNoOwner
		}
		if style == "emptyID" {
			want = TurnResumeTruncated
		}
		exclusion := rapid.SampledFrom([]string{"none", "withdrawn", "from", "injected", "source", "queued", "fullsize"}).Draw(rt, "exclusion")
		switch exclusion {
		case "withdrawn":
			items[ownerIdx].Withdrawn = true
			if want == TurnResumeEligible { // found, and taken back by the owner
				want = TurnResumeStopped
			}
		case "from":
			items[ownerIdx].From = "peer-session"
			want = TurnResumeNoOwner
		case "injected":
			items[ownerIdx].Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "wake"}
			want = TurnResumeNoOwner
		case "source":
			items[ownerIdx].Source = &proto.MessageSource{Kind: proto.SourceConversation}
			want = TurnResumeNoOwner
		case "queued":
			items[ownerIdx].Queued = true
		case "fullsize":
			items[ownerIdx].FullSize = 4096
			if style == "hash" || style == "hashTrimmed" {
				want = TurnResumeNoOwner
			}
		}
		ownerMatchedByStyle := style == "normal" || style == "hash" || style == "hashTrimmed"
		if ownerMatchedByStyle && exclusion == "none" {
			switch command := rapid.SampledFrom([]string{"hello", " /compact", "/CLEAR now", "/exit", "/quit", "/rename item"}).Draw(rt, "command"); command {
			case " /compact", "/CLEAR now", "/exit", "/quit":
				items[ownerIdx].Text = command
				if hash != nil {
					sum := sha256.Sum256([]byte(command))
					hash = sum[:]
				}
				want = TurnResumeAlreadyAnswered
			}
		}
		// An empty page or empty owner ID is always truncated.
		if rapid.Bool().Draw(rt, "emptyPage") {
			items = nil
		}
		if rapid.Bool().Draw(rt, "emptyOwnerID") {
			ownerID = ""
		}
		if len(items) == 0 || ownerID == "" {
			want = TurnResumeTruncated
		}
		boundary, reason := AssessTurnResume(items, rapid.Bool().Draw(rt, "hasMore"), ownerID, hash)
		if reason != want {
			rt.Fatalf("AssessTurnResume(style=%s) reason = %q, want %q", style, reason, want)
		}
		switch reason {
		case TurnResumeEligible:
			if boundary.HasFinalAnswer() || boundary.OwnerItemID() != "owner#0" || boundary.OwnerSeq() != 10 || boundary.LastItemID() != "owner#0" {
				rt.Fatalf("eligible boundary = owner=%q/%d last=%q hasFinal=%v", boundary.OwnerItemID(), boundary.OwnerSeq(), boundary.LastItemID(), boundary.HasFinalAnswer())
			}
		case TurnResumeAlreadyAnswered:
			if !boundary.HasFinalAnswer() {
				rt.Fatal("AlreadyAnswered without HasFinalAnswer")
			}
		default:
			if boundary.HasFinalAnswer() || boundary.OwnerItemID() != "" || boundary.ToolCalls() != 0 || len(boundary.DanglingCalls()) != 0 {
				rt.Fatalf("reason %q carries boundary state: %+v", reason, boundary)
			}
		}
	})
}

// TestRapidTranscriptTurnResumeStopAndAnswer checks interrupted notices, answer classification
// and system-turn distinctions.
func TestRapidTranscriptTurnResumeStopAndAnswer(t *testing.T) {
	noAnswerHits := 0
	rapid.Check(t, func(rt *rapid.T) {
		ownerText := rapidTRText(rt, "ownerText")
		systemTurn := rapid.Bool().Draw(rt, "systemTurn")
		ownerID := rapidTROwnerID
		if systemTurn {
			ownerID = SystemTurnClientIDPrefix + rapidTROwnerID
		}
		items := []proto.Item{
			{ID: "owner#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: ownerText, ClientMsgID: rapidTROwnerID},
		}
		if systemTurn && rapid.Bool().Draw(rt, "queuedOwner") {
			items[0].Queued = true
			if _, reason := AssessTurnResume(items, false, ownerID); reason != TurnResumeNoOwner {
				rt.Fatalf("queued system owner reason = %q, want NoOwner", reason)
			}
			return
		}
		if systemTurn && rapid.Bool().Draw(rt, "answerAgainInjected") {
			items[0].Text = "<persona-answer-again />\ncontinue"
			items[0].Injected = &proto.Injected{State: "answer_again"}
			if _, reason := AssessTurnResume(items, false, ownerID); reason != TurnResumeNoOwner {
				rt.Fatalf("answer_again system owner reason = %q, want NoOwner", reason)
			}
			return
		}
		answerKind := rapid.SampledFrom([]string{
			"none", "final", "clipped", "placeholder", "empty", "narration", "error", "refusal", "quiet", "wrongRole", "toolKind",
		}).Draw(rt, "answerKind")
		if answerKind != "none" {
			answer := proto.Item{ID: "reply#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: rapidTRText(rt, "answer")}
			validFinal := true
			switch answerKind {
			case "final":
			case "clipped":
				answer.FullSize = 65536
				answer.Text = "..."
			case "placeholder":
				answer.Text = rapid.SampledFrom([]string{"", "   ", "...", "No response requested."}).Draw(rt, "placeholder")
				validFinal = false
			case "empty":
				answer.Text = ""
				validFinal = false
			case "narration":
				answer.Narration = true
				validFinal = false
			case "error":
				answer.IsError = true
				validFinal = false
			case "refusal":
				answer.ModelRefusal = &proto.ModelRefusal{Subtype: "refusal"}
				validFinal = false
			case "quiet":
				answer.CodexHeartbeatQuiet = true
				validFinal = false
			case "wrongRole":
				answer.Role = "user"
				validFinal = false
			case "toolKind":
				answer.Kind = "thinking"
				validFinal = false
			}
			items = append(items, answer)
			want := TurnResumeEligible
			if validFinal {
				want = TurnResumeAlreadyAnswered
			}
			if answerKind == "wrongRole" && systemTurn {
				want = TurnResumeNewInput
			}
			tail := rapid.IntRange(0, 5).Draw(rt, "tail")
			stopped := false
			// A user line without a delivery id opens a round Persona inserted; a stop notice behind it is that
			// round's, not the owner's.
			inserted := answerKind == "wrongRole"
			for i := range tail {
				switch rapid.IntRange(0, 8).Draw(rt, fmt.Sprintf("tailKind%d", i)) {
				case 0: // exact stop notice
					items = append(items, proto.Item{ID: fmt.Sprintf("stop#%d", i), Seq: 12 + i, Role: "system", Kind: proto.KindNotice, Text: InterruptedNotice})
					stopped = true
					if !inserted && want == TurnResumeEligible {
						want = TurnResumeStopped
					}
				case 1: // API error notice quoting interrupted is not the normalized stop; it leaves the words before it unfinished
					items = append(items, proto.Item{ID: fmt.Sprintf("api#%d", i), Seq: 12 + i, Role: "system", Kind: proto.KindNotice, Text: "API Error: interrupted by upstream"})
					if !inserted && want == TurnResumeAlreadyAnswered {
						want = TurnResumeEligible
					}
				case 2, 6: // the end of a round
					items = append(items, proto.Item{ID: fmt.Sprintf("end#%d", i), Seq: 12 + i, Role: "system", Kind: "turn_duration"})
				case 3: // a background task's notice
					items = append(items, proto.Item{ID: fmt.Sprintf("note#%d", i), Seq: 12 + i, Role: "system", Kind: proto.KindNotice, Text: "Background command completed"})
				case 4: // more work of the same turn
					items = append(items, proto.Item{ID: fmt.Sprintf("work#%d", i), Seq: 12 + i, Role: "assistant", Kind: proto.KindThinking, Text: "looking further"})
					if !inserted && want == TurnResumeAlreadyAnswered {
						want = TurnResumeEligible
					}
				case 5: // another reply
					items = append(items, proto.Item{ID: fmt.Sprintf("again#%d", i), Seq: 12 + i, Role: "assistant", Kind: proto.KindText, Text: "one more thing"})
					if !inserted && want == TurnResumeEligible {
						want = TurnResumeAlreadyAnswered
					}
				default: // inserted persona text round
					items = append(items, proto.Item{ID: fmt.Sprintf("ins#%d", i), Seq: 12 + i, Role: "user", Kind: proto.KindText, Text: "inserted note"})
					inserted = true
					if systemTurn && want != TurnResumeNewInput && !(stopped && want == TurnResumeStopped) {
						want = TurnResumeNewInput
					}
				}
			}
			boundary, reason := AssessTurnResume(items, false, ownerID)
			if reason != want {
				rt.Fatalf("answerKind=%s systemTurn=%v reason = %q, want %q", answerKind, systemTurn, reason, want)
			}
			if want == TurnResumeAlreadyAnswered && !boundary.HasFinalAnswer() {
				rt.Fatal("AlreadyAnswered must report HasFinalAnswer")
			}
			if want == TurnResumeEligible && boundary.HasFinalAnswer() {
				rt.Fatal("Eligible must not report HasFinalAnswer")
			}
			if failed := rapidTRFailedAfterAnswer(items[1:]); want == TurnResumeEligible && boundary.FailedAfterAnswer() != failed {
				rt.Fatalf("answerKind=%s FailedAfterAnswer = %v, want %v", answerKind, !failed, failed)
			}
			return
		}
		// No answer: optional exact stop vs API error vs inserted note.
		noAnswerHits++
		tail := rapid.SampledFrom([]string{"none", "stop", "apiError", "inserted"}).Draw(rt, "noAnswerTail")
		want := TurnResumeEligible
		switch tail {
		case "stop":
			items = append(items, proto.Item{ID: "stop#0", Seq: 11, Role: "system", Kind: proto.KindNotice, Text: InterruptedNotice})
			want = TurnResumeStopped
		case "apiError":
			items = append(items, proto.Item{ID: "api#0", Seq: 11, Role: "system", Kind: proto.KindNotice, Text: "API Error: interrupted by upstream"})
		case "inserted":
			items = append(items, proto.Item{ID: "ins#0", Seq: 11, Role: "user", Kind: proto.KindText, Text: "inserted note"})
			if systemTurn {
				want = TurnResumeNewInput
			}
		}
		if _, reason := AssessTurnResume(items, false, ownerID); reason != want {
			rt.Fatalf("tail=%s systemTurn=%v reason = %q, want %q", tail, systemTurn, reason, want)
		}
	})
	if noAnswerHits == 0 {
		t.Fatal("no-answer branch was not exercised by generated cases")
	}
}

// rapidTRFailedAfterAnswer reads the rule off the owner's own lines, from the end: errors and notices
// down to a whole reply, with the end of its round before the first error.
func rapidTRFailedAfterAnswer(items []proto.Item) bool {
	if i := slices.IndexFunc(items, func(it proto.Item) bool { return it.Role == "user" }); i >= 0 {
		items = items[:i] // an inserted round
	}
	failed, ended := false, false
	for _, it := range slices.Backward(items) {
		switch {
		case it.IsError || strings.HasPrefix(it.Text, "API Error"):
			failed, ended = true, false
		case it.Kind == "turn_duration":
			ended = true
		case it.Kind == proto.KindNotice:
		default:
			reply := it.Kind == proto.KindText && !it.Narration && it.ModelRefusal == nil && !it.CodexHeartbeatQuiet &&
				(it.FullSize > 0 || !slices.Contains([]string{"", "...", "No response requested."}, strings.TrimSpace(it.Text)))
			return reply && failed && ended
		}
	}
	return false
}

// TestRapidTranscriptTurnResumeToolsAndBoundaries checks tool completeness, dangling calls,
// boundary errors, multipart prompts and continuation handling.
func TestRapidTranscriptTurnResumeToolsAndBoundaries(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ownerID := rapidTROwnerID
		items := []proto.Item{
			{ID: "owner#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "do the work", ClientMsgID: ownerID},
		}
		toolN := rapid.IntRange(0, 4).Draw(rt, "toolN")
		seq := 11
		type toolSpec struct {
			id     string
			hasRes bool
		}
		tools := make([]toolSpec, 0, toolN)
		badBoundary := false
		for i := range toolN {
			id := fmt.Sprintf("tool-%d", i)
			if rapid.Bool().Draw(rt, fmt.Sprintf("emptyUseID%d", i)) {
				id = ""
				badBoundary = true
			}
			if i > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("dupUse%d", i)) {
				id = tools[0].id
				badBoundary = true
			}
			name := rapid.SampledFrom([]string{"Bash", "mcp__persona__kb_list", "mcp__other__kb_list", "mcp__other_persona_x__kb", ""}).Draw(rt, fmt.Sprintf("toolName%d", i))
			input := json.RawMessage(rapid.SampledFrom([]string{`{"cmd":"ls"}`, `null`, `{"a":1,"b":2}`, `{"long":"` + strings.Repeat("x", 200) + `"}`}).Draw(rt, fmt.Sprintf("toolInput%d", i)))
			useSeq := seq
			items = append(items, proto.Item{ID: fmt.Sprintf("use%d#0", i), Seq: useSeq, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: name, ToolInput: input})
			seq++
			hasRes := rapid.Bool().Draw(rt, fmt.Sprintf("hasRes%d", i))
			if rapid.Bool().Draw(rt, fmt.Sprintf("emptyResID%d", i)) {
				items = append(items, proto.Item{ID: fmt.Sprintf("emptyres%d#0", i), Seq: seq, Role: "user", Kind: proto.KindToolResult, ToolUseID: ""})
				seq++
				hasRes = false
				badBoundary = true
			}
			if hasRes {
				resSeq := seq
				if rapid.Bool().Draw(rt, fmt.Sprintf("earlyRes%d", i)) {
					resSeq = useSeq - 1
				}
				items = append(items, proto.Item{ID: fmt.Sprintf("res%d#0", i), Seq: resSeq, Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: "ok"})
				seq++
				if i > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("dupRes%d", i)) && tools[0].hasRes {
					// A second result for tools[0].id is an actual duplicate result boundary.
					items = append(items, proto.Item{ID: fmt.Sprintf("dupres%d#0", i), Seq: seq, Role: "user", Kind: proto.KindToolResult, ToolUseID: tools[0].id, Text: "ok"})
					seq++
					badBoundary = true
				}
			}
			tools = append(tools, toolSpec{id: id, hasRes: hasRes})
		}
		if rapid.Bool().Draw(rt, "emptyUseBoundary") {
			items = append(items, proto.Item{ID: "baduse#0", Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "", ToolName: "Bash"})
			seq++
			badBoundary = true
		}
		if rapid.Bool().Draw(rt, "emptyResBoundary") {
			items = append(items, proto.Item{ID: "badres#0", Seq: seq, Role: "user", Kind: proto.KindToolResult, ToolUseID: ""})
			seq++
			badBoundary = true
		}
		if rapid.Bool().Draw(rt, "dupResBoundary") && len(tools) > 0 && tools[0].hasRes {
			items = append(items, proto.Item{ID: "dupres#0", Seq: seq, Role: "user", Kind: proto.KindToolResult, ToolUseID: tools[0].id})
			seq++
			badBoundary = true
		}

		boundary, reason := AssessTurnResume(items, false, ownerID)
		if badBoundary {
			if reason != TurnResumeBadBoundary {
				rt.Fatalf("tool boundary reason = %q, want BadBoundary", reason)
			}
			return
		}
		if reason != TurnResumeEligible {
			rt.Fatalf("tool batch reason = %q, want Eligible", reason)
		}
		if boundary.OwnerItemID() != "owner#0" || boundary.OwnerSeq() != 10 {
			rt.Fatalf("owner boundary = %q/%d", boundary.OwnerItemID(), boundary.OwnerSeq())
		}
		// Every distinct use counts once; dangling are those without a later-or-same-seq result.
		seenID := map[string]bool{}
		uses := map[string]proto.Item{}
		results := map[string]int{}
		for _, it := range items {
			switch it.Kind {
			case proto.KindToolUse:
				if !seenID[it.ToolUseID] {
					seenID[it.ToolUseID] = true
					uses[it.ToolUseID] = it
				}
			case proto.KindToolResult:
				results[it.ToolUseID] = it.Seq
			}
		}
		if boundary.ToolCalls() != len(uses) {
			rt.Fatalf("ToolCalls = %d, want %d", boundary.ToolCalls(), len(uses))
		}
		var wantDangling []TurnResumeDanglingCall
		for id, use := range uses {
			resSeq, ok := results[id]
			if !ok || resSeq < use.Seq {
				name := strings.TrimSpace(use.ToolName)
				if i := strings.LastIndex(name, "__"); i >= 0 && strings.HasPrefix(name, "mcp__") && strings.Contains(name, "persona") {
					name = "mcp__persona__" + name[i+2:]
				}
				compact := strings.TrimSpace(string(use.ToolInput))
				if compact == "" || compact == "null" {
					compact = ""
				} else {
					var v any
					if json.Unmarshal(use.ToolInput, &v) == nil {
						if b, err := json.Marshal(v); err == nil {
							compact = string(b)
						}
					}
					compact = strings.Join(strings.Fields(compact), " ")
					r := []rune(compact)
					if len(r) > 160 {
						compact = string(r[:160]) + "…"
					}
				}
				wantDangling = append(wantDangling, TurnResumeDanglingCall{name: name, summary: compact})
			}
		}
		sort.Slice(wantDangling, func(i, j int) bool {
			if wantDangling[i].name != wantDangling[j].name {
				return wantDangling[i].name < wantDangling[j].name
			}
			return wantDangling[i].summary < wantDangling[j].summary
		})
		gotDangling := boundary.DanglingCalls()
		if len(gotDangling) != len(wantDangling) {
			rt.Fatalf("DanglingCalls len = %d, want %d", len(gotDangling), len(wantDangling))
		}
		for i := range wantDangling {
			if gotDangling[i].Name() != wantDangling[i].Name() || gotDangling[i].Summary() != wantDangling[i].Summary() {
				rt.Fatalf("dangling[%d] = (%q, %q), want (%q, %q)", i,
					gotDangling[i].Name(), gotDangling[i].Summary(), wantDangling[i].Name(), wantDangling[i].Summary())
			}
			if len([]rune(gotDangling[i].Summary())) > 161 {
				rt.Fatalf("dangling summary exceeds cap: %d runes", len([]rune(gotDangling[i].Summary())))
			}
		}
		// DanglingCalls returns an owned copy.
		if len(gotDangling) > 0 {
			orig := gotDangling[0]
			gotDangling[0] = TurnResumeDanglingCall{name: "rapid-mutated", summary: "rapid-mutated"}
			if again := boundary.DanglingCalls(); again[0] != orig {
				rt.Fatalf("DanglingCalls exposed its backing slice: %+v, want %+v", again[0], orig)
			}
		}
	})
}

// TestRapidTranscriptTurnResumeMultipartAndContinuation checks multipart owner groups, new owner
// deliveries, continuation fencing and system-turn distinguishing.
func TestRapidTranscriptTurnResumeMultipartAndContinuation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ownerText := rapidTRText(rt, "ownerText")
		owner := proto.Item{ID: "owner#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: ownerText, ClientMsgID: rapidTROwnerID}
		partKind := rapid.SampledFrom([]string{"image", "text", "queued", "otherOwner"}).Draw(rt, "partKind")
		part := proto.Item{ID: "owner#1", Seq: 10, Role: "user", Kind: proto.KindImage, ClientMsgID: ""}
		wantReason := TurnResumeEligible
		wantLast := "owner#0"
		switch partKind {
		case "image":
			wantLast = "owner#1"
		case "text":
			part.Kind = proto.KindText
			part.Text = rapidTRText(rt, "partText")
			part.ClientMsgID = rapidTROwnerID
			wantLast = "owner#1"
		case "queued":
			part.Kind = proto.KindText
			part.Text = "queued part"
			part.Queued = true
			part.ClientMsgID = ""
		case "otherOwner":
			part.Kind = proto.KindText
			part.Text = "new owner delivery"
			part.ClientMsgID = "owner-2"
			wantReason = TurnResumeNewInput
		}
		items := []proto.Item{owner, part}
		boundary, reason := AssessTurnResume(items, false, rapidTROwnerID)
		if reason != wantReason {
			rt.Fatalf("partKind=%s reason = %q, want %q", partKind, reason, wantReason)
		}
		if wantReason == TurnResumeEligible && boundary.LastItemID() != wantLast {
			rt.Fatalf("partKind=%s last item = %q, want %q", partKind, boundary.LastItemID(), wantLast)
		}

		// System turn: a plain unattested human follow-up blocks, injected/queue rows do not.
		sysOwner := proto.Item{ID: "so#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: ownerText, ClientMsgID: "raw-1"}
		follow := proto.Item{ID: "f#0", Seq: 11, Role: "user", Kind: proto.KindText, Text: "follow up"}
		sysReason := TurnResumeEligible
		if rapid.Bool().Draw(rt, "humanFollowup") {
			sysReason = TurnResumeNewInput
		} else if rapid.Bool().Draw(rt, "followImage") {
			follow.Kind = proto.KindImage
			sysReason = TurnResumeNewInput
		} else {
			switch rapid.SampledFrom([]string{"queued", "injected", "source", "emptyText", "wake", "from"}).Draw(rt, "nonHuman") {
			case "queued":
				follow.Queued = true
			case "injected":
				follow.Injected = &proto.Injected{State: "wake"}
			case "source":
				follow.Source = &proto.MessageSource{Kind: proto.SourceSupervision}
			case "emptyText":
				follow.Text = "   "
			case "wake":
				follow.Wake = true
			case "from":
				follow.From = "peer"
			}
			// isPlainHumanFollowup ignores queued/withdrawn/wake/from/injected/source/injected-text; empty text is not human.
		}
		if _, reason := AssessTurnResume([]proto.Item{sysOwner, follow}, false, SystemTurnClientIDPrefix+"raw-1"); reason != sysReason {
			rt.Fatalf("system follow-up reason = %q, want %q (follow=%+v)", reason, sysReason, follow)
		}

		// Continuation prompts: pre-dispatch is NewInput, settled accepts one, a second is NewInput.
		checkpoint := 12
		contID := AutoResumeClientIDPrefix + "tok"
		cont := func(seq int, id, text string) proto.Item {
			return proto.Item{ID: id, Seq: seq, Role: "user", Kind: proto.KindText, Text: text, ClientMsgID: contID}
		}
		promptText := "<persona-answer-again />\nPlease continue the interrupted work."
		if !IsAutoResumeContinuationID(contID) || IsAutoResumeContinuationID("plain-id") {
			rt.Fatal("IsAutoResumeContinuationID prefix predicate disagrees")
		}
		if !IsSystemTurnID(SystemTurnClientIDPrefix+"x") || IsSystemTurnID("sys-other") {
			rt.Fatal("IsSystemTurnID prefix predicate disagrees")
		}
		base := []proto.Item{
			owner,
			{ID: "use#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-1", ToolName: "Bash"},
			{ID: "res#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-1", Text: "ok"},
		}
		if _, reason := AssessTurnResume(append(slices.Clone(base), cont(13, "cont#0", promptText)), false, rapidTROwnerID); reason != TurnResumeNewInput {
			rt.Fatalf("pre-dispatch continuation reason = %q, want NewInput", reason)
		}
		settledItems := append(slices.Clone(base), cont(13, "cont#0", promptText))
		if _, reason := AssessTurnResumeSettled(settledItems, rapidTROwnerID, checkpoint, nil, contID); reason != TurnResumeEligible {
			rt.Fatalf("settled continuation without answer reason = %q, want Eligible", reason)
		}
		double := append(slices.Clone(settledItems), cont(14, "cont#1", promptText))
		if _, reason := AssessTurnResumeSettled(double, rapidTROwnerID, checkpoint, nil, contID); reason != TurnResumeNewInput {
			rt.Fatalf("double continuation reason = %q, want NewInput", reason)
		}
		answered := append(slices.Clone(settledItems), proto.Item{ID: "ans#0", Seq: 14, Role: "assistant", Kind: proto.KindText, Text: "finished answer"})
		boundary, reason = AssessTurnResumeSettled(answered, rapidTROwnerID, checkpoint, nil, contID)
		if reason != TurnResumeAlreadyAnswered || !boundary.HasFinalAnswer() {
			rt.Fatalf("answered continuation = (%q, hasFinal=%v), want AlreadyAnswered/true", reason, boundary.HasFinalAnswer())
		}
		// A continuation with queued set is not the fenced continuation.
		queuedCont := cont(13, "cont#0", promptText)
		queuedCont.Queued = true
		if _, reason := AssessTurnResumeSettled(append(slices.Clone(base), queuedCont), rapidTROwnerID, checkpoint, nil, contID); reason != TurnResumeNewInput {
			rt.Fatalf("queued continuation reason = %q, want NewInput", reason)
		}
		// A continuation at or before the checkpoint does not qualify.
		earlyCont := cont(checkpoint, "cont#0", promptText)
		if _, reason := AssessTurnResumeSettled(append(slices.Clone(base), earlyCont), rapidTROwnerID, checkpoint, nil, contID); reason != TurnResumeNewInput {
			rt.Fatalf("checkpoint continuation reason = %q, want NewInput", reason)
		}
	})
}

// TestRapidTranscriptTurnResumeInvariants fuzzes mixed transcripts and asserts outcome-shape
// invariants that hold for every outcome.
func TestRapidTranscriptTurnResumeInvariants(t *testing.T) {
	reasons := []TurnResumeReason{
		TurnResumeEligible, TurnResumeNoOwner, TurnResumeTruncated, TurnResumeStopped,
		TurnResumeNewInput, TurnResumeDanglingTool, TurnResumeUnsafeTool,
		TurnResumeAlreadyAnswered, TurnResumeBadBoundary,
	}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 10).Draw(rt, "n")
		items := make([]proto.Item, 0, n+1)
		seq := 1
		for i := range n {
			seq++
			item := proto.Item{ID: fmt.Sprintf("x%d#0", i), Seq: seq, Role: rapid.SampledFrom([]string{"user", "assistant", "system"}).Draw(rt, "role"),
				Kind: rapid.SampledFrom([]string{proto.KindText, proto.KindImage, proto.KindToolUse, proto.KindToolResult, proto.KindNotice, "turn_duration"}).Draw(rt, "kind")}
			if rapid.Bool().Draw(rt, "queued") {
				item.Queued = true
			}
			if rapid.Bool().Draw(rt, "withdrawn") {
				item.Withdrawn = true
			}
			switch item.Kind {
			case proto.KindToolUse:
				item.ToolUseID = rapid.SampledFrom([]string{"", "t1", "t2", "t1"}).Draw(rt, "useID")
				item.ToolName = rapid.SampledFrom([]string{"", "Bash", "mcp__persona__kb_list"}).Draw(rt, "toolName")
				item.ToolInput = json.RawMessage(`{"k":1}`)
			case proto.KindToolResult:
				item.ToolUseID = rapid.SampledFrom([]string{"", "t1", "t2", "t3"}).Draw(rt, "resID")
			case proto.KindNotice:
				item.Text = rapid.SampledFrom([]string{"notice", InterruptedNotice}).Draw(rt, "noticeText")
			case "turn_duration":
				item.TurnDuration = &proto.TurnDuration{UserItemID: rapid.SampledFrom([]string{"", "x0#0", "owner#0"}).Draw(rt, "durationID")}
			default:
				item.Text = rapid.SampledFrom([]string{"words", "", "...", "<persona-answer-again />\ncontinue"}).Draw(rt, "text")
			}
			items = append(items, item)
		}
		ownerID := rapid.SampledFrom([]string{"", rapidTROwnerID, SystemTurnClientIDPrefix + rapidTROwnerID, "missing"}).Draw(rt, "ownerID")
		if rapid.Bool().Draw(rt, "withOwner") {
			owner := proto.Item{ID: "owner#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "owner words", ClientMsgID: rapidTROwnerID}
			items = append([]proto.Item{owner}, items...)
		}
		checkpoint := rapid.IntRange(0, 12).Draw(rt, "checkpoint")
		boundary, reason := AssessTurnResume(items, rapid.Bool().Draw(rt, "hasMore"), ownerID)
		// The claimed continuation's id, or none: a turn whose continuation was not claimed.
		continuationID := rapid.SampledFrom([]string{"", AutoResumeClientIDPrefix + "tok"}).Draw(rt, "continuationID")
		settledBoundary, settledReason := AssessTurnResumeSettled(items, ownerID, checkpoint, nil, continuationID)
		if !slices.Contains(reasons, reason) {
			rt.Fatalf("unknown reason %q", reason)
		}
		if !slices.Contains(reasons, settledReason) {
			rt.Fatalf("unknown settled reason %q", settledReason)
		}
		if len(items) == 0 || ownerID == "" {
			if reason != TurnResumeTruncated {
				rt.Fatalf("empty items or ownerID: reason = %q, want Truncated", reason)
			}
		} else if reason == TurnResumeTruncated {
			rt.Fatal("Truncated with non-empty items and ownerID")
		}
		for name, pair := range map[string]struct {
			b TurnResumeBoundary
			r TurnResumeReason
		}{"pre": {boundary, reason}, "settled": {settledBoundary, settledReason}} {
			if pair.r == TurnResumeAlreadyAnswered && !pair.b.HasFinalAnswer() {
				rt.Fatalf("%s: AlreadyAnswered without HasFinalAnswer", name)
			}
			if pair.r != TurnResumeEligible && pair.r != TurnResumeAlreadyAnswered && pair.b.HasFinalAnswer() {
				rt.Fatalf("%s: reason %q reported HasFinalAnswer", name, pair.r)
			}
			if pair.r != TurnResumeEligible && len(pair.b.DanglingCalls()) != 0 {
				rt.Fatalf("%s: reason %q reported dangling calls", name, pair.r)
			}
			if pair.r == TurnResumeEligible {
				if pair.b.OwnerItemID() == "" || pair.b.OwnerSeq() <= 0 {
					rt.Fatalf("%s: eligible boundary missing owner: %q/%d", name, pair.b.OwnerItemID(), pair.b.OwnerSeq())
				}
				if pair.b.LastSeq() < pair.b.OwnerSeq() {
					rt.Fatalf("%s: last seq %d < owner seq %d", name, pair.b.LastSeq(), pair.b.OwnerSeq())
				}
				dangling := pair.b.DanglingCalls()
				if !sort.SliceIsSorted(dangling, func(i, j int) bool {
					if dangling[i].Name() != dangling[j].Name() {
						return dangling[i].Name() < dangling[j].Name()
					}
					return dangling[i].Summary() < dangling[j].Summary()
				}) {
					rt.Fatalf("%s: dangling calls not sorted: %+v", name, dangling)
				}
				for _, d := range dangling {
					if len([]rune(d.Summary())) > 161 {
						rt.Fatalf("%s: dangling summary too long: %d", name, len([]rune(d.Summary())))
					}
				}
				if len(dangling) > 0 {
					orig := dangling[0]
					dangling[0] = TurnResumeDanglingCall{name: "rapid-mutated", summary: "rapid-mutated"}
					if again := pair.b.DanglingCalls(); again[0] != orig {
						rt.Fatalf("%s: DanglingCalls backing slice shared: %+v, want %+v", name, again[0], orig)
					}
				}
			}
		}
	})
}

// A delivery ID overrides text ambiguity. Without one, only a unique
// admissible prompt can own an answer or a withdrawal.
func TestRapidResumeAdmissionAndRewording(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		at := time.Unix(1700000000, 0)
		text := rapidTRText(rt, "prompt")
		hash := sha256.Sum256([]byte(text))
		offset := time.Duration(rapid.IntRange(-8, 8).Draw(rt, "seconds")) * time.Second
		input := proto.Item{ID: "input", Seq: 2, Role: "user", Kind: proto.KindText, Text: text, TS: at.Add(offset)}
		if rapid.Bool().Draw(rt, "undated") {
			input.TS = time.Time{}
		}
		answer := proto.Item{ID: "answer", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "Finished.", TS: at.Add(time.Minute)}
		check := func(items []proto.Item, want TurnResumeReason) {
			_, got := AssessTurnResumeWithCause(items, rapidTROwnerID, hash[:], proto.StopRestart, true, at)
			if got != want {
				rt.Fatalf("admission offset %v: got %s, want %s", offset, got, want)
			}
		}
		want := TurnResumeEligible
		if !input.TS.IsZero() && offset < -5*time.Second {
			want = TurnResumeNoOwner
		}
		check([]proto.Item{input}, want)
		repeat := input
		repeat.ID, repeat.Seq = "repeat", 1
		check([]proto.Item{repeat, input}, TurnResumeNoOwner)
		answered, withdrawn := TurnResumeAlreadyAnswered, TurnResumeStopped
		if input.TS.Before(at) {
			answered, withdrawn = TurnResumeNoOwner, TurnResumeNoOwner
		}
		check([]proto.Item{input, answer}, answered)
		input.Withdrawn = true
		check([]proto.Item{input}, withdrawn)
		input.Withdrawn, input.ClientMsgID = false, rapidTROwnerID
		check([]proto.Item{repeat, input, answer}, TurnResumeAlreadyAnswered)

		input.ClientMsgID, input.Text = "", "edited "+text
		items := []proto.Item{input, answer}
		if got := AnsweredRewordedInput(items, at, hash[:]); got != input.TS.After(at) {
			rt.Fatalf("unexpected reworded answer %v for %v", got, input.TS)
		}
		input.TS = at.Add(time.Second)
		repeat.TS = at.Add(time.Nanosecond)
		if rapid.Bool().Draw(rt, "second edit") {
			repeat.Text = "another edit"
		}
		if AnsweredRewordedInput([]proto.Item{repeat, input, answer}, at, hash[:]) {
			rt.Fatal("ambiguous answer suppressed the notice")
		}
	})
}
