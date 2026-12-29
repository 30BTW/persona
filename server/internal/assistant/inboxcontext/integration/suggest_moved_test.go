package integration_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// An item that moves while a suggestion is judged, its target is checked or its card is made is looked at again. The
// suggestion goes on only while everything it was judged by is as it was: an instruction the user gave meanwhile was not.
func TestSuggestionOfAnItemThatMovedIsNotTakenOnOldGrounds(t *testing.T) {
	policy := func(revision string) *w.InboxReplyPolicyConfig {
		return &w.InboxReplyPolicyConfig{Enabled: true, Revision: revision, Sources: []string{"chatconn"}, UnknownMode: "owner_only",
			Routes: map[string]string{
				"personal_transaction": "owner_only", "security_compliance": "owner_only", "approval_permission": "owner_only",
				"decision_delegation": "owner_only", "technical_qa": "bot", "research": "bot", "alert_triage": "bot", "ppe_deploy": "bot",
				"mr_precheck": "bot", "no_reply": "no_reply", "ordinary_coordination": "owner_draft", "logistical_followup": "owner_draft",
				"acknowledgement": "owner_draft", "other_owner_reply": "owner_draft", "unknown": "owner_only",
			}}
	}
	// The text is judged as a step of its own only under a policy of the newer kind.
	compiled := func(revision, coordination string) *w.InboxReplyPolicyConfig {
		return &w.InboxReplyPolicyConfig{Enabled: true, Revision: revision, Sources: []string{"chatconn"},
			Categories: map[string]string{"ordinary_coordination": coordination, "unknown": "owner_only"}}
	}
	settings := func(p *w.InboxReplyPolicyConfig) func(*testing.T, *movedFixture) {
		return func(_ *testing.T, f *movedFixture) {
			f.hub.mu.Lock()
			f.hub.cfg.ReplyPolicy = p
			f.hub.mu.Unlock()
		}
	}
	folder := func(t *testing.T, f *movedFixture) { f.user(t, http.MethodPut, "/folder", `{"folder":"work"}`) }
	instruct := func(t *testing.T, f *movedFixture) {
		f.user(t, http.MethodPost, "/suggestion", `{"version":1,"action":"instruct","text":"Say no instead"}`)
	}
	const judging, aiming, making = "(*suggesting).judged", "(*suggesting).target", "(*suggesting).card"
	const ends, again = "superseded", "stale reply policy snapshot"
	reply := map[string]any{"kind": "reply"}
	agent := map[string]any{"kind": "agent", "readonly": true}
	for name, tc := range map[string]struct {
		during string // the function of the hand-in that waits while the item moves
		in     map[string]any
		move   func(*testing.T, *movedFixture)
		newer  bool   // the policy is of the newer kind
		refuse string // what the refusal says; "" when the suggestion is taken
	}{
		"an instruction while the text is judged":    {judging, reply, instruct, true, ends},
		"an instruction while the target is checked": {aiming, agent, instruct, false, ends},
		"an instruction while the card is made":      {making, reply, instruct, false, ends},
		"its folder while the text is judged":        {judging, reply, folder, true, ""},
		"its folder while the target is checked":     {aiming, agent, folder, false, ""},
		"only its folder":                            {making, reply, folder, false, ""},
		// Settings that change on their own move no item. The turn stands: its text is judged again when it comes again.
		"another policy while the text is judged": {judging, reply, settings(compiled("test-v2", "owner_draft")), true, again},
		"another policy while the card is made":   {making, reply, settings(compiled("test-v2", "owner_draft")), true, again},
		"a policy that leaves it to the user":     {making, reply, settings(compiled("test-v1", "owner_only")), true, again},
		"another policy of the older kind":        {making, reply, settings(policy("test-v2")), false, again},
	} {
		t.Run(name, func(t *testing.T) {
			under := policy("test-v1")
			if tc.newer {
				under = compiled("test-v1", "owner_draft")
			}
			f := newMovedFixture(t, under)
			moved := f.once(tc.during, func() { tc.move(t, f) })
			refused := f.suggest(t, tc.in, "Friday morning works.")
			raw, _ := f.stored(t)
			if !moved.Load() {
				t.Fatal("nothing moved")
			}
			if kept := strings.Contains(raw, "Friday morning works."); kept != (tc.refuse == "") || (refused == "") != kept || !strings.Contains(refused, tc.refuse) {
				t.Fatalf("kept %v, refused with %q, want %q", kept, refused, tc.refuse)
			}
			if name == "another policy while the text is judged" || name == "another policy while the card is made" {
				if refused := f.suggest(t, tc.in, "Friday morning works."); refused != "" {
					t.Fatalf("handed in again under the new policy: %s", refused)
				}
				if raw, _ := f.stored(t); !strings.Contains(raw, "Friday morning works.") {
					t.Fatal("the text judged again is not kept")
				}
			}
		})
	}
	// The same reply handed in twice at once is judged twice, and the item then has a decision that differs in its time only.
	t.Run("the same reply again", func(t *testing.T) {
		f := newMovedFixture(t, compiled("test-v1", "owner_draft"))
		_, before := f.stored(t)
		moved := f.once(judging, func() {
			if refused := f.suggest(t, reply, "Friday works."); refused != "" {
				t.Errorf("the one that is through first is refused: %s", refused)
			}
		})
		if refused := f.suggest(t, reply, "Friday works."); refused != "" || !moved.Load() {
			t.Fatalf("moved %v, refused with %q", moved.Load(), refused)
		}
		_, after := f.stored(t)
		if after.ReplyPolicy == nil || after.ReplyPolicy.At.Equal(before.ReplyPolicy.At) {
			t.Fatal("the reply was not judged again")
		}
		if after.Suggestion == nil || after.Suggestion.Version != 1 || after.SuggestSeq != 1 {
			t.Fatalf("version %d of %+v, want the first", after.SuggestSeq, after.Suggestion)
		}
	})
}

// movedFixture is an item with a first reply suggested by its drafting conversation.
type movedFixture struct {
	svc  *assistant.Service
	hub  *draftAgentTestHub
	st   *draftServiceMemStore
	item string
	from assistant.SessionRef
}

func newMovedFixture(t *testing.T, under *w.InboxReplyPolicyConfig) *movedFixture {
	t.Helper()
	it := sampleAgentInboxItem(time.Now().UTC().Truncate(time.Minute))
	svc, _, st, hub := newDraftAgentServiceHarness(t, "Alex", "en", w.InboxConfig{ReplyPolicy: under}, `{"category":"ordinary_coordination"}`, it)
	rec := callDraftAgentHTTP(svc, "full", it.ID, `{"instruction":"Answer","launcher":"claude"}`)
	var started struct {
		Session assistant.SessionRef `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("draft-agent: %d %s", rec.Code, rec.Body)
	}
	f := &movedFixture{svc: svc, hub: hub, st: st, item: it.ID, from: started.Session}
	if refused := f.suggest(t, map[string]any{"kind": "reply"}, "Friday works."); refused != "" {
		t.Fatalf("the first suggestion is refused: %s", refused)
	}
	return f
}

// suggest hands in text; it returns what a refusal says.
func (f *movedFixture) suggest(t *testing.T, in map[string]any, text string) string {
	in = maps.Clone(in)
	in["item"], in["text"] = f.item, text
	args, _ := json.Marshal(in)
	out := f.svc.Tool(t.Context(), assistant.ToolCall{MachineID: f.from.MachineID, SessionID: f.from.SessionID, Name: "inbox_suggest", Arguments: args})
	if !out.IsError {
		return ""
	}
	return out.Content[0].Text
}

// once runs do while the named function waits for the hub's settings, which it reads after a look at the item.
func (f *movedFixture) once(during string, do func()) *atomic.Bool {
	var done atomic.Bool
	f.hub.mu.Lock()
	defer f.hub.mu.Unlock()
	f.hub.onHello = func() {
		if strings.Contains(string(debug.Stack()), during) && !done.Swap(true) {
			do()
		}
	}
	return &done
}

func (f *movedFixture) stored(t *testing.T) (string, record.InboxItem) {
	t.Helper()
	raw, _, err := f.st.InboxItem(t.Context(), f.item)
	var it record.InboxItem
	if err == nil {
		err = json.Unmarshal(raw, &it)
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), it
}

func (f *movedFixture) user(t *testing.T, method, path, body string) {
	req := httptest.NewRequest(method, "/api/v1/inbox/"+f.item+path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	f.svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("%s %s = %d: %s", method, path, rec.Code, rec.Body)
	}
}
