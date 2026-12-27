package turnread

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Whose prompt a hook told of: only the owner's own line since the hook makes it theirs, whoever wrote beside it. A
// line that names its sender in From is another session's (a Claude's message, another Agent's), whatever its words
// quote (#41246); a relay, a side conversation and a notice of Persona's are nobody's but their sender's (#12369).
func TestOwnerPrompted(t *testing.T) {
	at := time.Now()
	const other = "Release lead"
	line := func(seq int, at time.Time, from, text string) proto.Item {
		return proto.Item{ID: fmt.Sprintf("line-%d#0", seq), Seq: seq, Role: "user", Kind: proto.KindText, TS: at, From: from, Text: text}
	}
	pic := func(seq int, at time.Time, from string, src *proto.MessageSource) proto.Item {
		return proto.Item{ID: fmt.Sprintf("line-%d#0", seq), Seq: seq, Role: "user", Kind: proto.KindImage, TS: at, From: from, Source: src,
			Image: &proto.Image{Mime: "image/png", Lazy: true}}
	}
	sched := &proto.MessageSource{Kind: proto.SourceScheduledTask, Title: "Nightly"}
	orcaNote := &proto.MessageSource{Kind: proto.SourceNotice, Title: "Orca"}
	toolPic := proto.Item{ID: "tool-pic#0", Seq: 8, Role: "user", Kind: proto.KindImage, ToolUseID: "call-1", TS: at,
		Image: &proto.Image{Mime: "image/png", Lazy: true}}
	injectedPic := pic(1, at, "", nil)
	injectedPic.Injected = &proto.Injected{Kind: proto.InjectedFollowup}
	fileRef := `<persona-file path="/home/example/report.pdf"/>`
	midTurn := func(it proto.Item) proto.Item { it.Queued = true; return it } // it came into a turn already running
	beside := func(it proto.Item) proto.Item { it.ID = fmt.Sprintf("line-%d#1", it.Seq); return it }
	reply := proto.Item{ID: "reply#0", Seq: 9, Role: "assistant", Kind: proto.KindText, TS: at.Add(time.Second), Text: "On it."}
	earlier := at.Add(-time.Minute)
	relay := prompts.RenderRelay(prompts.Relay{FromID: "conv-other", FromTitle: "Direction", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: "take this follow-up"})
	side := prompts.RenderSideConversation("also check the flaky parser test")
	pasted := prompts.ProtectUserMessage(relay)
	if !prompts.UserAuthoredContext(pasted) {
		t.Fatal("the fixture is not the owner's own paste")
	}
	notice := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "English"}) + " please reply"
	if prompts.ItemSource(line(1, at, "", notice)) != nil {
		t.Fatal("the fixture notice gained a MessageSource kind; pick one without it")
	}
	for _, tc := range []struct {
		name        string
		items       []proto.Item
		owner, seen bool
	}{
		{"the owner's own", []proto.Item{line(1, at, "", "Go with the canary."), reply}, true, true},
		{"the owner's paste of a relay", []proto.Item{line(1, at, "", pasted+"\n"+side), reply}, true, true},
		{"another session's message", []proto.Item{line(1, at, other, "Go with the canary."), reply}, false, true},
		{"another session quoting the owner's paste", []proto.Item{line(1, at, other, pasted)}, false, true},
		{"a relay", []proto.Item{line(1, at, "", relay), reply}, false, true},
		{"a side conversation", []proto.Item{line(1, at, "", side), reply}, false, true},
		{"a notice with no source kind", []proto.Item{line(1, at, "", notice), reply}, false, true},
		{"a node recovery wake", []proto.Item{line(1, at, "", "[Node recovery] Host node devbox reconnected after 32m offline. Verify local state and continue."), reply}, false, true},
		{"the owner's after another session's", []proto.Item{line(1, at, other, "Report is up."), midTurn(line(2, at, "", "Go with the canary."))}, true, true},
		{"another session's after the owner's", []proto.Item{line(1, at, "", "Go with the canary."), midTurn(line(2, at, other, "Report is up."))}, true, true},
		{"both in one line", []proto.Item{line(1, at, other, "Report is up."), beside(line(1, at, "", "Go with the canary."))}, true, true},
		{"another session's in a turn the owner opened before", []proto.Item{line(1, earlier, "", "Start the rollout."), midTurn(line(2, at, other, "Report is up."))}, false, true},
		{"the owner's in a turn another session opened before", []proto.Item{line(1, earlier, other, "Report is up."), midTurn(line(2, at, "", "Go with the canary."))}, true, true},
		{"the owner's turn before the last", []proto.Item{line(1, at, "", "Go with the canary."), reply, line(10, at, other, "Report is up.")}, false, true},
		{"not synced: the owner's turn before", []proto.Item{line(1, earlier, "", "Start the rollout."), reply}, false, false},
		{"not synced: a side conversation before", []proto.Item{line(1, earlier, "", side), reply}, false, false},
		{"not synced: another session's turn before", []proto.Item{line(1, earlier, other, "Report is up.")}, false, false},
		{"stamped a little before the hook", []proto.Item{line(1, at.Add(-hookClockSkew+time.Second), "", "Go with the canary.")}, true, true},
		{"owner picture alone", []proto.Item{pic(1, at, "", nil), reply}, true, true},
		{"owner picture after another session's text", []proto.Item{line(1, earlier, other, "Report is up."), reply, pic(10, at, "", nil), reply}, true, true},
		{"another session's picture alone", []proto.Item{pic(1, at, other, nil), reply}, false, true},
		{"scheduled run picture alone", []proto.Item{pic(1, at, "", sched), reply}, false, true},
		{"orca notice picture alone", []proto.Item{pic(1, at, "", orcaNote), reply}, false, true},
		{"injected picture alone", []proto.Item{injectedPic, reply}, false, true},
		{"earlier owner text then another session's picture", []proto.Item{line(1, at, "", "Go with the canary."), reply, pic(10, at, other, nil), reply}, false, true},
		{"earlier owner text then scheduled picture", []proto.Item{line(1, at, "", "Go with the canary."), reply, pic(10, at, "", sched), reply}, false, true},
		{"owner mid-turn picture after another session's text", []proto.Item{line(1, earlier, other, "Report is up."), midTurn(pic(2, at, "", nil)), reply}, true, true},
		{"another session's mid-turn picture in an older owner turn", []proto.Item{line(1, earlier, "", "Start the rollout."), midTurn(pic(2, at, other, nil)), reply}, false, true},
		{"tool-result image alone is not a prompt", []proto.Item{toolPic, reply}, false, false},
		{"owner file alone", []proto.Item{line(1, at, "", fileRef), reply}, true, true},
		{"another session's file alone", []proto.Item{line(1, at, other, fileRef), reply}, false, true},
		{"nothing read", nil, false, false},
	} {
		if owner, seen := OwnerPrompted(tc.items, at); owner != tc.owner || seen != tc.seen {
			t.Errorf("%s: owner %v, seen %v; want %v, %v", tc.name, owner, seen, tc.owner, tc.seen)
		}
	}
}
