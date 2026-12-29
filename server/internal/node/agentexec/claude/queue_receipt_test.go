package claude_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"pgregory.net/rapid"
)

func liveReceipt() peer.TranscriptObservation {
	return peer.TranscriptObservation{
		Candidate:  true,
		Seen:       true,
		Alive:      true,
		Consistent: true,
		SameFile:   true,
		Enqueued:   "needle",
		Raw:        "needle",
	}
}

func TestVerifyQueueReceiptsRequireLiveProof(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*peer.TranscriptObservation)
	}{
		{name: "no candidate", change: func(o *peer.TranscriptObservation) { o.Candidate = false }},
		{name: "not delivered", change: func(o *peer.TranscriptObservation) { o.Seen = false }},
		{name: "already consumed", change: func(o *peer.TranscriptObservation) { o.Alive = false }},
		{name: "queue reconstruction differs", change: func(o *peer.TranscriptObservation) { o.Consistent = false }},
		{name: "file identity changed", change: func(o *peer.TranscriptObservation) { o.SameFile = false }},
		{name: "turn already started", change: func(o *peer.TranscriptObservation) { o.Started = true }},
		{name: "same text is ambiguous", change: func(o *peer.TranscriptObservation) { o.Duplicate = true }},
		{name: "empty projection", change: func(o *peer.TranscriptObservation) { o.Enqueued = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := liveReceipt()
			tc.change(&o)
			if claude.VerifyPluginEnqueueLive(o) || claude.VerifyPeerEnqueueLive(o) || claude.VerifyTerminalEnqueueLive(o, "needle", "") {
				t.Fatalf("receipt accepted without complete proof: %+v", o)
			}
		})
	}
	o := liveReceipt()
	if !claude.VerifyPluginEnqueueLive(o) || !claude.VerifyPeerEnqueueLive(o) || !claude.VerifyTerminalEnqueueLive(o, "needle", "") {
		t.Fatal("a live, owned, surviving enqueue was not accepted")
	}
}

// Only text Claude may collapse into a paste placeholder takes one in the box
// for itself; another draft's placeholder must not earn a recovery Enter.
func TestLongPaste(t *testing.T) {
	for _, c := range []struct {
		text string
		want bool
	}{
		{"fix the flaky test", false},
		{"fix the flaky test\n\n<attached_images>\n/a.png\n/b.png\n</attached_images>", false},
		{"fix the flaky test\n\n<attached_images>\n/a.png\npath:/a.png\n</attached_images>", true},
		{"fix the flaky test\n\n<attached_images>\n/a.png\npath: /a.png\n</attached_images>", true},
		{"<attached_images>\n/a.png\npath:/a.png\n</attached_images>", false},
		{"one\ntwo\nthree", true},
		{strings.Repeat(string(rune(0x957f)), 800), true},
	} {
		if got := claude.LongPaste(c.text); got != c.want {
			t.Errorf("LongPaste(%q) = %v", c.text, got)
		}
	}
}

func TestFoldedDraftOwnerNeverRebinds(t *testing.T) {
	prompt := strings.Repeat("review the draft\n", 3)
	var owner claude.FoldedDraftOwner
	owner.Note("[Pasted text #7 +2 lines]", prompt)
	owner.Note("[Pasted text #7 +2 lines]", prompt)
	if got := owner.Box(); got != "[Pasted text #7 +2 lines]" {
		t.Fatalf("owned box = %q", got)
	}
	owner.Note("[Pasted text #8 +2 lines]", prompt)
	if got := owner.Box(); got != "" {
		t.Fatalf("replacement box remained owned: %q", got)
	}
	owner.Note("[Pasted text #7 +2 lines]", prompt)
	if got := owner.Box(); got != "" {
		t.Fatalf("revoked ownership was restored: %q", got)
	}
}

func TestStillPromptedIgnoresChips(t *testing.T) {
	for _, c := range []struct {
		box, prompted string
		want          bool
	}{
		{"[Image #1]What two colors <attached_images> </attached_images>", "What two colors are in this picture?\n\n<attached_images>\n/x.jpg\n</attached_images>", true},
		{"[Pasted text #1 +40 lines]", "a long paste", false},
		{"fix the flaky test", "fix the flaky test", true},
		{"[Image #1] fix the flaky test", "\n\nfix the flaky test\n\n<attached_images>\n/x.jpg\n</attached_images>", true},
		{"[Image #1]", "<attached_images>\n/x.jpg\n</attached_images>", false},
		{"fix", "fix the flaky test", false},
		{"", "anything", false},
	} {
		if got := claude.StillPrompted(c.box, c.prompted); got != c.want {
			t.Errorf("StillPrompted(%q, %q) = %v", c.box, c.prompted, got)
		}
	}
}

func TestFoldedDraftOwnerRejectsNonmatchingReplacement(t *testing.T) {
	prompt := strings.Repeat("review the draft\n", 3)
	var owner claude.FoldedDraftOwner
	owner.Note("[Pasted text #7 +2 lines]", prompt)
	owner.Note("[Pasted text #8 +2 lines] unrelated", prompt)
	if got := owner.Box(); got != "" {
		t.Fatalf("nonmatching replacement preserved ownership: %q", got)
	}
}

func TestVerifyTerminalEnqueueLiveFoldedDrafts(t *testing.T) {
	longPrompt := strings.Repeat("review the draft\n", 3)
	picturePrompt := "<attached_images>\n/tmp/first.png\npath:/tmp/first.png\n/tmp/second.png\npath:/tmp/second.png\n</attached_images>"
	pictureBox := "[Image #4] [Image #5]\n<attached_images>\npath:/tmp/first.png\npath:/tmp/second.png\n</attached_images>"
	for _, tc := range []struct {
		name, prompt, raw, box string
		want                   bool
	}{
		{name: "owned long paste", prompt: longPrompt, raw: "[Pasted text #7 +2 lines]", box: "[Pasted text #7 +2 lines]", want: true},
		{name: "placeholder belongs to another draft", prompt: longPrompt, raw: "[Pasted text #8 +2 lines]", box: "[Pasted text #7 +2 lines]"},
		{name: "shape without an owned box", prompt: longPrompt, raw: "[Pasted text #7 +2 lines]"},
		{name: "short text cannot own a paste", prompt: "short", raw: "[Pasted text #7 +2 lines]", box: "[Pasted text #7 +2 lines]"},
		{name: "all image paths and chips owned", prompt: picturePrompt, raw: "[Image #4] [Image #5]", box: pictureBox, want: true},
		{name: "one image path is missing", prompt: picturePrompt, raw: "[Image #4] [Image #5]", box: "[Image #4] [Image #5]\n<attached_images>\npath:/tmp/first.png\n</attached_images>"},
		{name: "same image count but another upload", prompt: picturePrompt, raw: "[Image #4] [Image #5]", box: "[Image #4] [Image #5]\n<attached_images>\npath:/tmp/other.png\npath:/tmp/second.png\n</attached_images>"},
		{name: "an image path prefix is not the upload", prompt: picturePrompt, raw: "[Image #4] [Image #5]", box: "[Image #4] [Image #5]\n<attached_images>\npath:/tmp/first.png.extra\npath:/tmp/second.png\n</attached_images>"},
		{name: "same paths but another chip number", prompt: picturePrompt, raw: "[Image #4] [Image #6]", box: pictureBox},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := liveReceipt()
			o.Enqueued, o.Raw = tc.raw, tc.raw
			if got := claude.VerifyTerminalEnqueueLive(o, tc.prompt, tc.box); got != tc.want {
				t.Fatalf("folded receipt = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVerifyTerminalEnqueueLivePlaceholderProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		owned := rapid.IntRange(1, 40).Draw(rt, "owned")
		observed := rapid.IntRange(1, 40).Draw(rt, "observed")
		prompt := strings.Repeat("property draft\n", 3)
		o := liveReceipt()
		o.Raw = fmt.Sprintf("[Pasted text #%d +2 lines]", observed)
		o.Enqueued = o.Raw
		box := fmt.Sprintf("[Pasted text #%d +2 lines]", owned)
		want := owned == observed
		if got := claude.VerifyTerminalEnqueueLive(o, prompt, box); got != want {
			t.Fatalf("owned=%d observed=%d receipt=%v, want %v", owned, observed, got, want)
		}
	})
}
