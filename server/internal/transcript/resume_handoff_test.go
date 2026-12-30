package transcript_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func handoffPreview(text string) proto.Item {
	return transcript.LightItem(proto.Item{Role: "user", Kind: proto.KindText, Text: text})
}

func TestPossibleRepeatHandoffOnly(t *testing.T) {
	for _, lang := range []string{"zh-Hans", "en"} {
		t.Run(lang, func(t *testing.T) {
			body := strings.Repeat("x", 50000)
			summary := strings.Repeat("摘", 8000)
			full := segmentrotate.RenderBoundedHandoff(lang, "", "", summary, nil, "", false, body)
			clip := handoffPreview(full)
			if clip.FullSize == 0 || strings.TrimSpace(transcript.DisplayUserPrompt(clip)) != strings.TrimSpace(transcript.ClipNote(len(full))) {
				t.Fatal("expected only the clipping note after the handoff")
			}
			if !transcript.PossibleRepeatForTest(clip, body) {
				t.Fatal("a preview without visible user text cannot rule out a repeat")
			}
		})
	}
}

func TestRapidHandoffPreview(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		body := "A-visible-" + strings.Repeat("x", rapid.IntRange(25000, 50000).Draw(t, "body bytes"))
		full := body
		count := rapid.IntRange(0, 3).Draw(t, "handoffs")
		for range count {
			lang := rapid.SampledFrom([]string{"zh-Hans", "en"}).Draw(t, "language")
			n := rapid.OneOf(rapid.Just(24000), rapid.IntRange(1, 24576)).Draw(t, "summary bytes")
			full = segmentrotate.RenderBoundedHandoff(lang, "", "", strings.Repeat("s", n), nil, "", false, full)
		}
		clip := handoffPreview(full)
		if clip.FullSize == 0 {
			t.Fatal("expected a clipped prompt")
		}
		if !transcript.PossibleRepeatForTest(clip, body) || !transcript.PossibleRepeatForTest(clip, full) {
			t.Fatal("the same prompt must remain a possible repeat with or without handoffs")
		}
		if strings.Contains(clip.Text, "A-visible-") && transcript.PossibleRepeatForTest(clip, "B"+body[1:]) {
			t.Fatal("a visible difference must rule out a repeat")
		}
	})
}

func TestRapidPastedNotePreview(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		words := rapid.SampledFrom([]string{"", "A-visible", "日志"}).Draw(t, "words")
		body := words + transcript.ClipNote(rapid.IntRange(1, 2<<20).Draw(t, "pasted total"))
		full := body
		for range rapid.IntRange(1, 3).Draw(t, "handoffs") {
			lang := rapid.SampledFrom([]string{"zh-Hans", "English", "日本語"}).Draw(t, "language")
			n := rapid.IntRange(25000, 70000).Draw(t, "summary bytes")
			full = prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: lang, Summary: strings.Repeat("s", n)}) + full
		}
		clip := handoffPreview(full)
		if clip.FullSize != len(full) || !strings.HasSuffix(clip.Text, body) {
			t.Fatal("expected shortened handoffs and the whole message")
		}
		if strings.HasSuffix(body, transcript.ClipNote(len(full))) {
			t.Skip("the pasted total equals the real one")
		}
		if !transcript.PossibleRepeatForTest(clip, body) || !transcript.PossibleRepeatForTest(clip, full) {
			t.Fatal("the same message must remain a possible repeat")
		}
		if transcript.PossibleRepeatForTest(clip, "DIFFERENT-VISIBLE-"+strings.Repeat("x", 50000)) {
			t.Fatal("a pasted final note is visible and must rule out a repeat")
		}
	})
}

const sameTagOpen = `<persona-context kind="context" title="Conversation continuity" url="">` + "\n"

func sameTagQuote(body string) string { return sameTagOpen + body + "\n</persona-context>\n" }

// hidingRequest is as long as leaves n shortened blocks about room bytes of
// body each. A small room hides the instruction that identifies a handoff.
func hidingRequest(start string, n, room int) string {
	const pageLimit, noteRoom = 24 * 1024, 40
	return start + strings.Repeat("x", pageLimit-len(start)-n*(len(sameTagQuote(""))+noteRoom+room))
}

func TestPossibleRepeatSameTagBlocks(t *testing.T) {
	handoff := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: "English", Summary: strings.Repeat("s", 30000)})
	if !strings.HasPrefix(handoff, sameTagOpen) {
		t.Fatal("the handoff must share the attachment's tag")
	}
	doc := func(s string) string { return sameTagQuote(s + strings.Repeat("d", 30000)) }
	ask := hidingRequest("ask ", 2, 100)
	if clip := handoffPreview(handoff + doc("a") + ask); !strings.HasSuffix(clip.Text, ask) || strings.Contains(clip.Text, "continue with the current message") {
		t.Fatal("expected a whole request and a hidden handoff instruction")
	}
	many := strings.Repeat(sameTagQuote(strings.Repeat("d", 1000)), 100)
	for _, tc := range []struct {
		name, earlier, latest string
		want                  bool
	}{
		{"handoff and attachment, same", handoff + doc("a") + ask, doc("a") + ask, true},
		{"handoff and attachment, other request", handoff + doc("a") + ask, doc("a") + "other" + ask, false},
		{"handoff and attachment, other body", handoff + doc("a") + ask, doc("b") + ask, false},
		{"both blocks automatic, same", handoff + doc("a") + ask, ask, true}, // Both blocks may be automatic.
		{"handoff, words before", handoff + "one\n" + doc("a") + "ask", "two\n" + doc("a") + "ask", false},
		{"two attachments, same", doc("a") + doc("b") + "ask", doc("a") + doc("b") + "ask", true},
		{"two attachments, words between", doc("a") + "one\n" + doc("b") + "ask", doc("a") + "two\n" + doc("b") + "ask", false},
		{"many attachments, same", many + "ask", many + "ask", true},
		{"many attachments, other request", many + "ask", many + "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clip := handoffPreview(tc.earlier)
			if clip.FullSize == 0 {
				t.Fatal("expected a clipped prompt")
			}
			if got := transcript.PossibleRepeatForTest(clip, tc.latest); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRapidSameTagBlocks(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		size := rapid.IntRange(25000, 40000)
		handoffs, quotes := "", ""
		nHandoffs, nQuotes := rapid.IntRange(0, 3).Draw(t, "handoffs"), rapid.IntRange(1, 3).Draw(t, "attachments")
		for range nHandoffs {
			handoffs += prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: "English", Summary: strings.Repeat("s", size.Draw(t, "summary bytes"))})
		}
		for range nQuotes {
			quotes += sameTagQuote(rapid.SampledFrom([]string{"a", "b"}).Draw(t, "start") + strings.Repeat("d", size.Draw(t, "attachment bytes")))
		}
		before := rapid.SampledFrom([]string{"", "A-before\n"}).Draw(t, "before")
		after := "A-after"
		if rapid.Bool().Draw(t, "long request") {
			after = hidingRequest(after, nHandoffs+nQuotes, rapid.IntRange(80, 400).Draw(t, "room"))
		}
		body := before + quotes + after
		clip := handoffPreview(handoffs + body)
		if clip.FullSize == 0 {
			t.Fatal("expected a clipped prompt")
		}
		for _, latest := range []string{body, handoffs + body} {
			if !transcript.PossibleRepeatForTest(clip, latest) {
				t.Fatal("the same message must remain a possible repeat")
			}
		}
		if !strings.HasSuffix(clip.Text, after) {
			return // The whole page was cut and hides the request.
		}
		for _, other := range []string{"B-before\n" + quotes + after, before + quotes + "B" + after[1:]} {
			if transcript.PossibleRepeatForTest(clip, other) || transcript.PossibleRepeatForTest(clip, handoffs+other) {
				t.Fatal("different words around the same attachments must rule out a repeat")
			}
		}
	})
}
