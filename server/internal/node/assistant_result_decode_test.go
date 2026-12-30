//go:build !node_shard || node_assistant

package node

import (
	"log"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// A result line with a field of another type than the node reads (a gateway's token count as a string) used to be
// dropped whole, and the turn it ended stayed working (#14351). Its type and words are decoded all the same.
func TestAssistantResultWithAnUnreadableFieldStillEndsTheTurn(t *testing.T) {
	n := assistantNode(t)
	p := testProcAt(agentexec.ProcessStart{ID: "11111111-2222-3333-4444-555555555555"}, agentexec.ProcessRun{Busy: true}, modelExecution{})
	n.readAssistant(p, strings.NewReader(`{"type":"result","subtype":"success","is_error":false,"result":"done","modelUsage":{"m":{"inputTokens":"12","contextWindow":200000.5}}}`+"\n"))
	if p.Turning() {
		t.Fatal("the turn is still working after its result")
	}
	if p.LastState().TurnErr.Text != "" {
		t.Fatalf("a successful result left the turn error %q", p.LastState().TurnErr.Text)
	}
}

// Any other line that does not decode is still dropped: a message_start with an unreadable usage starts nothing.
func TestAssistantOtherUnreadableLinesAreStillDropped(t *testing.T) {
	n := assistantNode(t)
	p := testProc(agentexec.ProcessStart{ID: "11111111-2222-3333-4444-555555555555"})
	n.readAssistant(p, strings.NewReader(`{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":"5"}}}}`+"\n"+`{"type":"result"`+"\n"))
	if p.Turning() {
		t.Fatal("a line that did not decode marked the conversation busy")
	}
}

// A turn that did work and ended with no reply leaves one line that says why, with none of its words (#41315). One the
// user stopped, one with a reply and supervision's silent finish leave none.
func TestATurnThatEndsWithoutAReplyIsLogged(t *testing.T) {
	const (
		start  = `{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1","model":"claude-sonnet-5-6-gateway"}}}`
		call   = `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"synthetic words"}}]}}`
		reply  = `{"type":"assistant","message":{"content":[{"type":"text","text":"synthetic words"}]}}`
		finish = `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__persona__supervision_finish","input":{"visibility":"silent"}}]}}`
		done   = `{"type":"result","subtype":"success","is_error":false,"result":"","terminal_reason":"completed"}`
	)
	stop := func(reason string) string {
		return `{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"` + reason + `"}}}`
	}
	for _, c := range []struct {
		name, want string
		lines      []string
	}{
		{"ended after its work", "stop=end_turn tools=1 last_step=tool_use runtime_text_chars=0 background=false", []string{start, call, stop("tool_use"), start, stop("end_turn"), done}},
		{"reached the output limit", "stop=max_tokens tools=1 last_step=tool_use runtime_text_chars=0", []string{start, call, start, stop("max_tokens"), done}},
		{"stopped by the user", "", []string{start, call, stop("tool_use"), `{"type":"result","subtype":"success","is_error":false,"result":"[Request interrupted by user]"}`}},
		{"a message sent at once took its place", "", []string{start, call, stop("tool_use"), strings.Replace(done, "completed", "aborted_tools", 1)}},
		{"failed with an error", "", []string{start, call, `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 500 synthetic words"}`}},
		{"replied", "", []string{start, call, start, reply, stop("end_turn"), done}},
		{"supervision's silent finish", "", []string{start, call, start, finish, start, stop("end_turn"), done}},
	} {
		var logged strings.Builder
		n := assistantNode(t)
		n.logger = log.New(&logged, "", 0)
		n.readAssistant(testProcAt(agentexec.ProcessStart{ID: "11111111-2222-3333-4444-555555555555", Launcher: "work-claude"}, agentexec.ProcessRun{Busy: true}, modelExecution{Model: "claude-sonnet-5-6"}), strings.NewReader(strings.Join(c.lines, "\n")+"\n"))
		_, line, _ := strings.Cut(logged.String(), "turn_end_without_text ")
		if c.want == "" && line != "" || !strings.HasPrefix(line, "runtime=claude launcher=work-claude asked_model=claude-sonnet-5-6 reported_model=claude-sonnet-5-6-gateway "+c.want) && c.want != "" {
			t.Errorf("%s: logged %q, want %q", c.name, line, c.want)
		}
		if strings.Contains(logged.String(), "synthetic") {
			t.Errorf("%s: the log has the turn's words: %q", c.name, logged.String())
		}
	}
}
