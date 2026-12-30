package turnend_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/node/assistant/turnend"
)

var began = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

func block(kind, name, text, input string) string {
	b, _ := json.Marshal(map[string]any{"type": kind, "name": name, "text": text, "input": json.RawMessage(input)})
	return string(b)
}

func said(text string) string         { return block("text", "", text, "{}") }
func called(name, args string) string { return block("tool_use", name, "", args) }

func message(blocks ...string) []byte {
	return []byte(`{"type":"assistant","message":{"content":[` + strings.Join(blocks, ",") + `]}}`)
}

// ended is a "result" line: how the process says a turn ended, and the reply it reports.
func ended(subtype, terminal, reply string) []byte {
	b, _ := json.Marshal(map[string]any{"type": "result", "subtype": subtype, "terminal_reason": terminal, "result": reply})
	return b
}

func well(reply string) []byte { return ended("success", "completed", reply) }

// turn is the line of a turn whose process printed blocks, one line each, stopped with stop and ended with result.
func turn(result []byte, stop string, blocks ...string) string {
	var w turnend.Work
	for _, b := range blocks {
		w.Stopped("")
		w.Message(message(b), began)
	}
	w.Stopped(stop)
	return w.End(result, false, false, "work-claude", "claude-sonnet-5-6", "claude-sonnet-5-6-gateway", began.Add(64*time.Second))
}

const work = "Bash"

func TestATurnThatEndsWithoutAReplySaysWhy(t *testing.T) {
	for _, c := range []struct {
		name, line, want string
	}{
		{"worked, then nothing", turn(well(""), "end_turn", said("Looking."), called(work, "{}"), said("Next."), called(work, "{}")),
			"stop=end_turn tools=2 last_step=tool_use runtime_text_chars=0"},
		{"reached the output limit", turn(well(""), "max_tokens", called(work, "{}"), block("thinking", "", "", "{}")),
			"stop=max_tokens tools=1 last_step=thinking runtime_text_chars=0"},
		{"the message was cut off", turn(well(""), "", called(work, "{}")),
			"stop=none tools=1 last_step=tool_use runtime_text_chars=0"},
		{"the process had a reply that did not come", turn(well(" 好的。 "), "end_turn", called(work, "{}")),
			"stop=end_turn tools=1 last_step=tool_use runtime_text_chars=3"},
		{"only thought", turn(well(""), "end_turn", block("thinking", "", "", "{}")),
			"stop=end_turn tools=0 last_step=thinking runtime_text_chars=0"},
		{"blank words are no reply", turn(well(""), "a reason of a gateway", called(work, "{}"), said(" \n")),
			"stop=other tools=1 last_step=text runtime_text_chars=0"},
		{"nor are the words in place of one", turn(well("No response requested."), "end_turn", called(work, "{}"), said("No response requested.")),
			"stop=end_turn tools=1 last_step=text runtime_text_chars=0"},
		{"failed without a word", turn(ended("error_during_execution", "completed", ""), "max_tokens", called(work, "{}")),
			"stop=max_tokens tools=1 last_step=tool_use runtime_text_chars=0"},
		{"a Claude Code that gives no reason", turn(ended("success", "", ""), "end_turn", called(work, "{}")),
			"stop=end_turn tools=1 last_step=tool_use runtime_text_chars=0"},
	} {
		want := "turn_end_without_text runtime=claude launcher=work-claude asked_model=claude-sonnet-5-6 " +
			"reported_model=claude-sonnet-5-6-gateway " + c.want + " background=false elapsed_ms=64000"
		if c.line != want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, c.line, want)
		}
	}
}

func TestATurnWithAReplyOrNoneByDesignSaysNothing(t *testing.T) {
	bash := called(work, "{}")
	for name, line := range map[string]string{
		"replied":                             turn(well("Done."), "end_turn", bash, said("Done.")),
		"replied, then closed the round":      turn(well(""), "end_turn", said("Done."), called("mcp__persona__supervision_finish", `{"visibility":"user"}`)),
		"the user stopped it":                 turn(ended("error_during_execution", "aborted_streaming", ""), "tool_use", bash),
		"a message sent at once took over":    turn(ended("success", "aborted_tools", ""), "tool_use", bash),
		"stopped, in words":                   turn(ended("success", "", "[Request interrupted by user]"), "tool_use", bash),
		"stopped, by a Claude Code of before": turn(ended("error_during_execution", "", ""), "tool_use", bash),
		"stopped, with the time of it":        turn([]byte(`{"subtype":"success","result":"","interrupt_at":"2026-12-01T08:00:09Z"}`), "tool_use", bash),
		"a silent finish":                     turn(well(""), "end_turn", bash, called("mcp__persona__supervision_finish", `{"visibility":"silent"}`)),
		"a scheduled run with no news":        turn(well(""), "end_turn", called("mcp__persona__schedule_run_quiet", "{}")),
		"a local command":                     turn(well(""), ""),
	} {
		if line != "" {
			t.Errorf("%s: %q", name, line)
		}
	}
	var w turnend.Work
	w.Message(message(bash), began)
	if line := w.End(well(""), true, false, "claude", "", "", began); line != "" {
		t.Errorf("a turn whose end is accounted for: %q", line)
	}
}

func TestOnlyTheTurnsOwnMessagesCount(t *testing.T) {
	var w turnend.Work
	w.Message(message(called(work, "{}")), began)
	w.Message([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"content":[{"type":"text","text":"a subagent"}]}}`), began)
	if line := w.End(well(""), false, true, "claude", "", "", began); !strings.Contains(line, "tools=1") || !strings.Contains(line, "asked_model=- reported_model=-") || !strings.Contains(line, "background=true") {
		t.Fatalf("a subagent's words were taken as the reply: %q", line)
	}
	if line := w.End(well(""), false, true, "claude", "", "", began); line != "" {
		t.Fatalf("the turn after it carried its work: %q", line)
	}
}

// The line has no words of the conversation, whatever is in it, and it stays one line of bare key=value words, so
// that a log service gets the launcher and the models too (it takes out what is in quotes).
func TestTheLineHasNoWordsOfTheConversation(t *testing.T) {
	scrub := errreport.NewScrubber()
	rapid.Check(t, func(r *rapid.T) {
		const secret = "Zqx"
		words := rapid.StringMatching(secret + `[ a-z"\n]{0,20}`)
		var blocks []string
		for range rapid.IntRange(0, 5).Draw(r, "blocks") {
			switch rapid.IntRange(0, 2).Draw(r, "kind") {
			case 0:
				blocks = append(blocks, said(words.Draw(r, "text")))
			case 1:
				blocks = append(blocks, block(words.Draw(r, "type"), "", "", "{}"))
			default:
				in, _ := json.Marshal(map[string]string{"command": words.Draw(r, "command")})
				blocks = append(blocks, called(words.Draw(r, "tool"), string(in)))
			}
		}
		line := turn(well(words.Draw(r, "result")), words.Draw(r, "stop"), blocks...)
		if strings.Contains(line, secret) {
			r.Fatalf("words of the conversation are in %q", line)
		}
		if line == "" {
			return
		}
		if len(strings.Fields(line)) != 11 || strings.Contains(line, "\n") {
			r.Fatalf("not one line of eleven words: %q", line)
		}
		if got := scrub.Message(line); got != line {
			r.Fatalf("a log service gets %q for %q", got, line)
		}
	})
	// The companion's name for a channel of its own is no mail address to the scrubber.
	if line := "turn_end_without_text runtime=agy launcher=agy@work asked_model=claude-sonnet-5-6"; scrub.Message(line) != line {
		t.Fatalf("a log service gets %q", scrub.Message(line))
	}
	var w turnend.Work
	w.Message(message(called(work, "{}")), began)
	if line := w.End(well(""), false, false, "my \"own\"\nlauncher", strings.Repeat("m", 200), "", began); !strings.Contains(line, "launcher=my__own__launcher asked_model="+strings.Repeat("m", 80)+" ") {
		t.Fatalf("a name did not become one word: %q", line)
	}
	for name, want := range map[string]string{
		"/Users/someone/models/q.gguf": "q.gguf", "C:/Users/someone/q.gguf": "q.gguf", `C:\Users\someone\q.gguf`: "q.gguf", "~/models/q": "q",
		"file:///Users/someone/q.gguf": "url", "https://user:secret@example.com": "url", "https://host/v1?token=correcthorse": "url",
		"host/v1?token=correcthorse": "host/v1", "q#correcthorse": "q", "?correcthorse": "-",
		"anthropic/claude-opus-5-6": "anthropic/claude-opus-5-6",
	} {
		w.Message(message(called(work, "{}")), began)
		if line := w.End(well(""), false, false, "claude", name, "", began); !strings.Contains(line, "asked_model="+want+" ") {
			t.Fatalf("the model %q reads %q", name, line)
		}
	}
}

func TestAtomicInteractionAnswerSilentEnd(t *testing.T) {
	if line := turn(well(""), "end_turn", called("mcp__persona__interaction_answer", `{"interaction_id":"ix1","allow":true,"finish_silent":true}`)); line != "" {
		t.Fatalf("atomic silent interaction_answer should not log turn_end_without_text, got %q", line)
	}
	if line := turn(well(""), "end_turn", called("mcp__persona__interaction_answer", `{"interaction_id":"ix1","allow":true}`)); !strings.Contains(line, "tools=1") {
		t.Fatalf("plain interaction_answer without reply should still log turn_end_without_text, got %q", line)
	}
}
