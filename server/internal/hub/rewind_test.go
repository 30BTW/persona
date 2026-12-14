package hub

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

// rewindNode is a node that answers session.rewind with answer/err and keeps what it was asked.
type rewindNode struct {
	mu         sync.Mutex
	params     []string
	calls      []string
	answer     any
	err        error
	hub        *Hub
	points     []map[string]any
	listErr    error
	restore    map[string]any
	restoreErr error
}

func newRewindNode(t *testing.T) *rewindNode {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	rn := &rewindNode{answer: map[string]any{"prompt": "x", "restore": "conversation", "code_restored": false, "input_cleared": true}}
	nodeSide.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		rn.mu.Lock()
		defer rn.mu.Unlock()
		rn.calls = append(rn.calls, method)
		switch method {
		case "checkpoint.list":
			if rn.listErr != nil {
				return nil, rn.listErr
			}
			points := rn.points
			if points == nil {
				points = []map[string]any{{"turn": 1}, {"turn": 2}, {"turn": 3}}
			}
			return map[string]any{"checkpoints": points}, nil
		case "checkpoint.restore":
			if rn.restoreErr != nil {
				return nil, rn.restoreErr
			}
			if rn.restore != nil {
				return rn.restore, nil
			}
			return map[string]any{"turn": 2, "hash": "cafe", "backup_ref": "refs/persona/checkpoints/s/pre-restore-1",
				"backup_hash": "beef", "restored": 2, "removed": 1, "files": []string{"+a.txt", "+b.txt", "-c.txt"}}, nil
		case "session.rewind":
			rn.params = append(rn.params, string(params))
			return rn.answer, rn.err
		}
		return map[string]any{}, nil
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	h := &Hub{byID: map[string]*Machine{}, logger: log.New(io.Discard, "", 0)}
	m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
	m.peer = hubSide
	h.byID["m1"] = m
	rn.hub = h
	return rn
}

func (rn *rewindNode) post(role, sid, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/v1/sessions/m1/"+sid+"/rewind", strings.NewReader(body))
	r.SetPathValue("mid", "m1")
	r.SetPathValue("sid", sid)
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: role, ID: "dev"}))
	w := httptest.NewRecorder()
	rn.hub.withMachine(rn.hub.rewindSession)(w, r)
	return w
}

const rewindBody = `{"prompt":"fix the flaky test","occurrence":2,"prompts_after":3,"restore":"code_and_conversation"}`

// Rewinding restores files and drops the conversation: a full device only, refused before the node hears of it.
func TestRewindNeedsAFullDevice(t *testing.T) {
	rn := newRewindNode(t)
	for _, role := range []string{roleAnswer, roleExtension} {
		if w := rn.post(role, "s1", rewindBody); w.Code != http.StatusForbidden {
			t.Errorf("%s was let through: %d", role, w.Code)
		}
		if allowed(principal{ID: "dev", Role: role}, http.MethodPost, "/api/v1/sessions/m1/s1/rewind") && role == roleAnswer {
			t.Errorf("an answer-only device may POST the route")
		}
	}
	if allowed(principal{ID: "dev_link", Role: roleLink}, http.MethodPost, "/api/v1/sessions/m1/s1/rewind") {
		t.Error("a link may POST the route")
	}
	if len(rn.params) != 0 {
		t.Fatalf("the node heard of a refused request: %q", rn.params)
	}
	data, err := os.ReadFile("testdata/route_scopes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "-                    POST /api/v1/sessions/{mid}/{sid}/rewind") {
		t.Error("the route is not full-credentials-only in the extension scopes")
	}
}

// Only the named fields reach the node; the answer comes back as the node gave it.
func TestRewindPassesOnlyItsFields(t *testing.T) {
	rn := newRewindNode(t)
	w := rn.post(roleFull, "s1", `{"prompt":"fix the flaky test","occurrence":2,"prompts_after":3,"restore":"code_and_conversation","keys":["enter"],"cwd":"/etc","session_id":"other"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"input_cleared":true`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(rn.params[0]), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || got["session_id"] != "s1" || got["prompt"] != "fix the flaky test" || got["occurrence"] != float64(2) || got["prompts_after"] != float64(3) || got["restore"] != "code_and_conversation" {
		t.Fatalf("the node was sent %v", got)
	}
	// prompts_after is optional.
	rn.post(roleFull, "s1", `{"prompt":"x","occurrence":1,"restore":"conversation"}`)
	if strings.Contains(rn.params[1], "prompts_after") {
		t.Errorf("an absent prompts_after was sent: %s", rn.params[1])
	}
}

func TestRewindRejectsBadRequestsBeforeTheNode(t *testing.T) {
	rn := newRewindNode(t)
	for name, body := range map[string]string{
		"no body":          ``,
		"not json":         `rewind`,
		"no prompt":        `{"occurrence":1,"restore":"conversation"}`,
		"blank prompt":     `{"prompt":"  ","occurrence":1,"restore":"conversation"}`,
		"no occurrence":    `{"prompt":"x","restore":"conversation"}`,
		"huge occurrence":  `{"prompt":"x","occurrence":1000000,"restore":"conversation"}`,
		"negative after":   `{"prompt":"x","occurrence":1,"prompts_after":-1,"restore":"conversation"}`,
		"no restore":       `{"prompt":"x","occurrence":1}`,
		"summarize":        `{"prompt":"x","occurrence":1,"restore":"summarize"}`,
		"code only":        `{"prompt":"x","occurrence":1,"restore":"code"}`,
		"oversized prompt": `{"prompt":"` + strings.Repeat("a", rewindMaxPrompt+1) + `","occurrence":1,"restore":"conversation"}`,
	} {
		if w := rn.post(roleFull, "s1", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := rn.post(roleFull, "pane:w1:p2", rewindBody); w.Code != http.StatusBadRequest {
		t.Errorf("a pane address: %d", w.Code)
	}
	if len(rn.params) != 0 {
		t.Fatalf("a refused request reached the node: %q", rn.params)
	}
}

// The node's refusals come back as 409 with their code and message; an older node is node_outdated.
func TestRewindRefusalsAndOldNodes(t *testing.T) {
	rn := newRewindNode(t)
	for _, code := range []string{"dialog_open", "input_draft", "rewind_busy", "rewind_unsupported", "rewind_nothing", "rewind_mismatch", "rewind_failed"} {
		rn.mu.Lock()
		rn.err = &rpc.Error{Code: code, Message: "说明 " + code}
		rn.mu.Unlock()
		w := rn.post(roleFull, "s1", rewindBody)
		var body struct{ Code, Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusConflict || body.Code != code || body.Error != "说明 "+code {
			t.Errorf("%s: %d %s", code, w.Code, w.Body.String())
		}
	}
	rn.mu.Lock()
	rn.err = &rpc.Error{Message: "unknown method session.rewind"}
	rn.mu.Unlock()
	w := rn.post(roleFull, "s1", rewindBody)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"node_outdated"`) {
		t.Fatalf("old node: %d %s", w.Code, w.Body.String())
	}
}

// #18238: optional target_item_id, expected_history, and reason fields pass through cleanly.
func TestRewindTargetItemIDAndOptionalFields(t *testing.T) {
	rn := newRewindNode(t)
	rn.answer = map[string]any{
		"prompt":          "edited msg",
		"restore":         "conversation",
		"code_restored":   false,
		"input_cleared":   true,
		"branch_id":       "br_abc123",
		"branch_group_id": "bg_def456",
		"history":         "h2",
	}
	w := rn.post(roleFull, "s1", `{"target_item_id":"u2#0","expected_history":"h1","reason":"edit","restore":"conversation"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("target_item_id rewind failed: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"branch_id":"br_abc123"`) || !strings.Contains(w.Body.String(), `"branch_group_id":"bg_def456"`) {
		t.Fatalf("expected branch ids in reply, got %s", w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(rn.params[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got["target_item_id"] != "u2#0" || got["expected_history"] != "h1" || got["reason"] != "edit" || got["restore"] != "conversation" {
		t.Fatalf("unexpected forwarded params: %v", got)
	}
	// Invalid reason rejected before the node.
	if w := rn.post(roleFull, "s1", `{"target_item_id":"u2#0","reason":"bogus","restore":"conversation"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid reason, got %d", w.Code)
	}
	// New boundary refusal codes map to 409 with their wire code.
	for _, code := range []string{"rewind_before_compact", "rewind_retired_segment"} {
		rn.mu.Lock()
		rn.err = &rpc.Error{Code: code, Message: "blocked " + code}
		rn.mu.Unlock()
		w := rn.post(roleFull, "s1", `{"target_item_id":"u1#0","restore":"conversation"}`)
		var body struct{ Code, Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusConflict || body.Code != code {
			t.Fatalf("%s: expected 409 with code, got %d %s", code, w.Code, w.Body.String())
		}
	}
}

// Track A / #18238: GET /api/v1/sessions/{mid}/{sid}/items preserves tail_branches from session.items.
func TestSessionItemsPreservesTailBranches(t *testing.T) {
	rn := newRewindNode(t)
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h2", h2nW), rpc.New("n2", n2hW)
	nodeSide.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "session.items" {
			return map[string]any{
				"items":   []any{},
				"history": "h2",
				"tail_branches": []map[string]any{{
					"branch_id":      "br_tail1",
					"group_id":       "bg_tail1",
					"anchor_item_id": "",
					"kind":           "rewind",
					"preview":        "first prompt",
					"item_count":     2,
					"source":         "hub",
				}},
			}, nil
		}
		return map[string]any{}, nil
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	rn.hub.byID["m1"].peer = hubSide

	r := httptest.NewRequest("GET", "/api/v1/sessions/m1/s1/items", nil)
	r.SetPathValue("mid", "m1")
	r.SetPathValue("sid", "s1")
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleFull, ID: "dev"}))
	w := httptest.NewRecorder()
	rn.hub.withMachine(rn.hub.sessionItems)(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("sessionItems failed: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"tail_branches"`) || !strings.Contains(w.Body.String(), `"br_tail1"`) {
		t.Fatalf("expected tail_branches preserved in sessionItems response, got %s", w.Body.String())
	}
}

// The atomic checkpoint path proves the target exists, rewinds the conversation first, and restores files only after
// that succeeded. The answer carries the restored files and the safety ref.
func TestRewindCheckpointIsAtomicAndConversationFirst(t *testing.T) {
	rn := newRewindNode(t)
	rn.answer = map[string]any{"prompt": "fix it", "restore": "conversation", "code_restored": false, "input_cleared": true, "branch_id": "br1"}
	w := rn.post(roleFull, "s1", `{"prompt":"fix it","occurrence":1,"restore":"code_and_conversation","checkpoint_turn":2}`)
	if w.Code != http.StatusOK {
		t.Fatalf("checkpoint rewind: %d %s", w.Code, w.Body.String())
	}
	rn.mu.Lock()
	calls := append([]string(nil), rn.calls...)
	conv := rn.params[0]
	rn.mu.Unlock()
	want := []string{"checkpoint.list", "session.rewind", "checkpoint.restore"}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v (conversation before any restore)", calls, want)
	}
	if !strings.Contains(conv, `"restore":"conversation"`) || strings.Contains(conv, "checkpoint") {
		t.Fatalf("the conversation rewind was sent %s", conv)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["restore"] != "code_and_conversation" || got["conversation_rewound"] != true || got["code_restored"] != true ||
		got["backup_ref"] != "refs/persona/checkpoints/s/pre-restore-1" || got["checkpoint_turn"] != float64(2) {
		t.Fatalf("answer = %v", got)
	}
	if files, _ := got["restored_files"].([]any); len(files) != 3 {
		t.Fatalf("restored_files = %v", got["restored_files"])
	}
}

// A missing checkpoint is refused before conversation or file changes.
func TestRewindCheckpointMissingTouchesNothing(t *testing.T) {
	rn := newRewindNode(t)
	rn.points = []map[string]any{{"turn": 1}}
	w := rn.post(roleFull, "s1", `{"prompt":"fix it","occurrence":1,"restore":"code_and_conversation","checkpoint_turn":2}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"checkpoint_not_found"`) {
		t.Fatalf("missing checkpoint: %d %s", w.Code, w.Body.String())
	}
	rn.mu.Lock()
	calls := append([]string(nil), rn.calls...)
	rn.mu.Unlock()
	if strings.Join(calls, ",") != "checkpoint.list" {
		t.Fatalf("calls = %v, want only the existence check", calls)
	}
}

// A failed conversation rewind stops there: no restore call, no file touched.
func TestRewindCheckpointConversationFailureSkipsRestore(t *testing.T) {
	rn := newRewindNode(t)
	rn.err = &rpc.Error{Code: "rewind_busy", Message: "wait"}
	w := rn.post(roleFull, "s1", `{"prompt":"fix it","occurrence":1,"restore":"code_and_conversation","checkpoint_turn":2}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"rewind_busy"`) {
		t.Fatalf("conversation refusal: %d %s", w.Code, w.Body.String())
	}
	rn.mu.Lock()
	calls := append([]string(nil), rn.calls...)
	rn.mu.Unlock()
	if strings.Join(calls, ",") != "checkpoint.list,session.rewind" {
		t.Fatalf("calls = %v, want no restore", calls)
	}
}

// A restore failure after a successful conversation rewind says exactly that.
func TestRewindCheckpointRestoreFailureReportsConversationRewound(t *testing.T) {
	rn := newRewindNode(t)
	rn.restoreErr = &rpc.Error{Code: "checkpoint_restore_failed", Message: "disk full"}
	w := rn.post(roleFull, "s1", `{"prompt":"fix it","occurrence":1,"restore":"code_and_conversation","checkpoint_turn":2}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"checkpoint_restore_failed"`) ||
		!strings.Contains(w.Body.String(), "conversation was rewound") {
		t.Fatalf("restore failure: %d %s", w.Code, w.Body.String())
	}
}
