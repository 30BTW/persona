package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// @codex is reached over A2A; the owner pauses while it works; its answer still arrives and lands in the collapsed
// returned-after-takeover area, and the next member it names (@verifier) is never woken.
func TestCollabA2APauseQuarantinesLateReply(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	h.collab.pollInterval = 10 * time.Millisecond
	t.Cleanup(h.stopCollab)
	tok := deviceToken("phone-collab-e2e", roleFull)

	sent := make(chan struct{})
	sendReturn := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	releaseSend := func() { releaseOnce.Do(func() { close(sendReturn) }) }
	t.Cleanup(releaseSend)
	var mu sync.Mutex
	var calls []string
	cancelled := false
	h.opts.Assistant = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodTool {
			return json.RawMessage(`{}`), nil
		}
		var tc assistantwire.ToolCall
		if err := json.Unmarshal(raw, &tc); err != nil {
			return nil, err
		}
		var args map[string]any
		_ = json.Unmarshal(tc.Arguments, &args)
		mu.Lock()
		calls = append(calls, tc.Name)
		wasCancelled := cancelled
		mu.Unlock()
		answer := func(text string) (json.RawMessage, error) { return json.Marshal(proto.TextResult(text, false)) }
		switch tc.Name {
		case "a2a_send":
			if args["machine_id"] != "mac-1" || args["session_id"] != "sess-codex" || !strings.Contains(args["text"].(string), "implement") {
				t.Errorf("a2a_send args = %v", args)
			}
			once.Do(func() { close(sent) })
			// Keep a2a_send in flight until the owner has paused: cancellation then arrives before the task ID is
			// known, the race this test must cover deterministically.
			select {
			case <-sendReturn:
			case <-ctx.Done():
			}
			return answer(`{"task_id":"task-1","state":"working","events":[{"kind":"message","text":"prompt"}]}`)
		case "a2a_cancel":
			mu.Lock()
			cancelled = true
			mu.Unlock()
			return answer(`{"task_id":"task-1","state":"canceled","events":[]}`)
		case "a2a_get":
			if wasCancelled {
				return answer(`{"task_id":"task-1","state":"completed","events":[{"kind":"message","text":"prompt"},{"kind":"status","state":"completed","text":"@verifier late Codex patch ready"}]}`)
			}
			return answer(`{"task_id":"task-1","state":"working","events":[{"kind":"message","text":"prompt"}]}`)
		case "conversation_send", "conversation_read":
			t.Errorf("the verifier was reached after the pause: %s %v", tc.Name, args)
		}
		return answer("{}")
	}

	mux := h.routes()
	if code, out := call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("turn on: %d %v", code, out)
	}
	code, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"Relay","members":[
		{"participant_id":"codex","display_name":"Codex","kind":"coding_agent","role":"member",
		 "binding":{"endpoint_kind":"coding_a2a","agent_ref":{"machine":"mac-1","session":"sess-codex"}}},
		{"participant_id":"verifier","display_name":"Verifier","kind":"persona_agent","role":"reviewer",
		 "binding":{"endpoint_kind":"persona_conversation","conversation_id":"conv-verifier"}}]}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	groupID := created["group"].(map[string]any)["id"].(string)
	if code, out := call(t, mux, http.MethodPost, "/api/v1/messaging/collab/conversations/"+groupID+"/messages", tok,
		`{"client_id":"c-1","text":"@codex implement the feature, then @verifier run the tests"}`); code != http.StatusOK {
		t.Fatalf("send: %d %v", code, out)
	}
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("codex was never reached over A2A")
	}
	_, detail := call(t, mux, http.MethodGet, "/api/v1/collab/groups/"+groupID, tok, "")
	run, _ := detail["active_run"].(map[string]any)
	if run == nil {
		t.Fatalf("no active run: %v", detail)
	}
	epoch := detail["group"].(map[string]any)["epoch"].(float64)
	if code, out := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/runs/"+run["id"].(string)+"/pause", tok, `{"reason":"hold on"}`); code != http.StatusOK {
		t.Fatalf("pause: %d %v", code, out)
	}
	releaseSend()
	h.collab.executor.Wait()

	mu.Lock()
	gotCancel := cancelled
	mu.Unlock()
	if !gotCancel {
		t.Fatal("pausing did not cancel codex's A2A task")
	}
	_, after := call(t, mux, http.MethodGet, "/api/v1/collab/groups/"+groupID, tok, "")
	if got := after["group"].(map[string]any)["epoch"].(float64); got != epoch+1 {
		t.Fatalf("epoch %v → %v, want +1", epoch, got)
	}
	found := false
	for _, raw := range after["messages"].([]any) {
		m := raw.(map[string]any)
		if m["sender_id"] == "codex" {
			if m["returned_after_takeover"] != true || !strings.Contains(m["text"].(string), "late Codex patch") {
				t.Fatalf("codex's late answer = %v", m)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("codex's late answer was dropped: %v", after["messages"])
	}
	if _, ok := after["budget"].(map[string]any); !ok {
		t.Fatalf("detail has no budget: %v", after)
	}
}

func TestA2ATurnAnswerAndTranscriptReply(t *testing.T) {
	var task a2aTaskView
	_ = json.Unmarshal([]byte(`{"task_id":"t","state":"working","events":[{"kind":"message","text":"hi"}]}`), &task)
	if r, done, err := a2aTurnAnswer(task); r != "" || done || err != nil {
		t.Fatalf("working = %q %v %v", r, done, err)
	}
	_ = json.Unmarshal([]byte(`{"task_id":"t","state":"failed","events":[{"kind":"message","text":"hi"},{"kind":"status","text":"disk full"}]}`), &task)
	if _, _, err := a2aTurnAnswer(task); err == nil || err.Error() != "disk full" {
		t.Fatalf("failed = %v", err)
	}
	tr := "Conversation\n\nUser: earlier\n\nMessage from Persona: you hold turn turn_000004 in group\n\nAgent: first part\n\n→ Bash ls\nAgent: ignored tool line\n\nAgent: second part\n\n"
	if got := agentReplyAfter(tr, "turn_000004"); got != "first part\n\nsecond part" {
		t.Fatalf("reply = %q", got)
	}
	if got := agentReplyAfter(tr, "turn_000009"); got != "" {
		t.Fatalf("reply for an unknown turn = %q", got)
	}
}

// A roundtable started from the web: the chair's members speak in order, one turn each, through their transports.
func TestCollabRoundtableRoute(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	h.collab.pollInterval = 10 * time.Millisecond
	t.Cleanup(h.stopCollab)
	tok := deviceToken("phone-collab-rt", roleFull)
	var mu sync.Mutex
	var sentTo []string
	h.opts.Assistant = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		var tc assistantwire.ToolCall
		_ = json.Unmarshal(raw, &tc)
		var args map[string]any
		_ = json.Unmarshal(tc.Arguments, &args)
		if tc.Name == "conversation_send" {
			mu.Lock()
			sentTo = append(sentTo, args["id"].(string))
			mu.Unlock()
		}
		return json.Marshal(proto.TextResult("{}", false))
	}
	mux := h.routes()
	call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`)
	_, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"RT","members":[
		{"participant_id":"architect","display_name":"Architect","kind":"persona_agent","role":"chair","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-arch"}},
		{"participant_id":"reviewer","display_name":"Reviewer","kind":"persona_agent","role":"reviewer","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-rev"}}]}`)
	groupID := created["group"].(map[string]any)["id"].(string)
	if code, out := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/roundtable", tok, `{"topic":""}`); code != http.StatusBadRequest {
		t.Fatalf("empty topic: %d %v", code, out)
	}
	code, out := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/roundtable", tok, `{"topic":"Ship or wait?"}`)
	if code != http.StatusOK {
		t.Fatalf("roundtable: %d %v", code, out)
	}
	if mode := out["run"].(map[string]any)["policy"].(map[string]any)["mode"]; mode != "roundtable" {
		t.Fatalf("run mode = %v", mode)
	}
	eventually(t, 5*time.Second, "the first speaker's turn", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sentTo) == 1
	})
	if code, _ := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/roundtable", tok, `{"topic":"again"}`); code != http.StatusConflict {
		t.Fatalf("a second roundtable while one runs: %d, want 409", code)
	}
	if code, out := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/takeover", tok, ``); code != http.StatusOK {
		t.Fatalf("takeover: %d %v", code, out)
	}
	h.collab.executor.Wait()
}

// Annotate an Agent's answer, then send it back to its author in one step: the author's conversation gets the
// message at its revision with the annotation, and nobody else is reached.
func TestCollabAnnotateAndSendBackToAuthor(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	h.collab.pollInterval = 10 * time.Millisecond
	t.Cleanup(h.stopCollab)
	tok := deviceToken("phone-collab-rev", roleFull)
	var mu sync.Mutex
	sends := map[string][]string{}
	h.opts.Assistant = func(_ context.Context, _ string, raw json.RawMessage) (json.RawMessage, error) {
		var tc assistantwire.ToolCall
		_ = json.Unmarshal(raw, &tc)
		var args map[string]any
		_ = json.Unmarshal(tc.Arguments, &args)
		mu.Lock()
		defer mu.Unlock()
		switch tc.Name {
		case "conversation_send":
			id := args["id"].(string)
			sends[id] = append(sends[id], args["text"].(string))
			return json.Marshal(proto.TextResult("sent", false))
		case "conversation_read":
			id := args["id"].(string)
			if n := len(sends[id]); n > 0 {
				prompt := sends[id][n-1]
				return json.Marshal(proto.TextResult("Conversation\n\nMessage from Persona: "+prompt+"\n\nAgent: draft number "+string(rune('0'+n))+"\n\n", false))
			}
		}
		return json.Marshal(proto.TextResult("{}", false))
	}
	mux := h.routes()
	call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`)
	_, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"Rev","members":[
		{"participant_id":"implementer","display_name":"Implementer","kind":"persona_agent","role":"member","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-impl"}},
		{"participant_id":"reviewer","display_name":"Reviewer","kind":"persona_agent","role":"reviewer","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-rev"}}]}`)
	groupID := created["group"].(map[string]any)["id"].(string)
	base := "/api/v1/collab/groups/" + groupID
	call(t, mux, http.MethodPost, "/api/v1/messaging/collab/conversations/"+groupID+"/messages", tok, `{"client_id":"c1","text":"@implementer draft it"}`)
	var draftID string
	eventually(t, 5*time.Second, "the implementer's draft", func() bool {
		_, d := call(t, mux, http.MethodGet, base, tok, "")
		for _, raw := range d["messages"].([]any) {
			if m := raw.(map[string]any); m["sender_id"] == "implementer" {
				draftID = m["id"].(string)
			}
		}
		return draftID != "" && d["active_run"] == nil
	})
	if code, out := call(t, mux, http.MethodPost, base+"/messages/"+draftID+"/annotations", tok, `{"kind":"shout","text":"x"}`); code != http.StatusBadRequest {
		t.Fatalf("bad annotation kind: %d %v", code, out)
	}
	if code, out := call(t, mux, http.MethodPost, base+"/messages/"+draftID+"/annotations", tok, `{"kind":"critique","text":"Keep the rollback."}`); code != http.StatusOK {
		t.Fatalf("annotate: %d %v", code, out)
	}
	code, out := call(t, mux, http.MethodPost, base+"/messages/"+draftID+"/request-revision", tok, `{"note":"Shorter, please."}`)
	if code != http.StatusOK {
		t.Fatalf("request revision: %d %v", code, out)
	}
	msg := out["message"].(map[string]any)
	if msg["reply_to"] != draftID || !strings.Contains(msg["text"].(string), "@implementer") || !strings.Contains(msg["text"].(string), "Shorter, please.") {
		t.Fatalf("revision request message = %v", msg)
	}
	eventually(t, 5*time.Second, "the revised draft", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sends["c-impl"]) == 2
	})
	h.collab.executor.Wait()
	mu.Lock()
	prompt := sends["c-impl"][1]
	reviewer := len(sends["c-rev"])
	mu.Unlock()
	if !strings.Contains(prompt, "["+draftID+"@1 ") || !strings.Contains(prompt, "critique (") || !strings.Contains(prompt, "Keep the rollback.") {
		t.Fatalf("the author's prompt lacks the anchored message and its annotation:\n%s", prompt)
	}
	if reviewer != 0 {
		t.Fatalf("the reviewer was reached %d times", reviewer)
	}
	// The owner's own message cannot be sent back.
	_, d := call(t, mux, http.MethodGet, base, tok, "")
	first := d["messages"].([]any)[0].(map[string]any)
	if code, _ := call(t, mux, http.MethodPost, base+"/messages/"+first["id"].(string)+"/request-revision", tok, `{}`); code != http.StatusBadRequest {
		t.Fatalf("sending back the owner's message: %d, want 400", code)
	}
}
