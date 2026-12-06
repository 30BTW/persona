//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Every listed item says what it offers (#19151): can_reply follows the reply route's way back to the source, can_draft
// adds that the item is open, has no suggested reply waiting, is not quarantined and its reply-policy classification
// for what it holds now does not route it away from an owner draft. Only the item is read, so the list's kept bytes
// stay right (inboxMemoVerify checks them in every list of this package's tests).
func TestListedItemsSayWhatTheyOffer(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	lark := func() *InboxItem {
		return &InboxItem{ID: "lark:f1:1", Source: "lark", Kind: KindDM, Last: "1", Context: "Alice: hi", UpdatedAt: at,
			Lark: &InboxLark{FeedID: "f1"}}
	}
	classified := func(mode string) *InboxItem {
		it := lark()
		it.ReplyMode, it.ReplyCategory, it.ReplyPolicyRev = mode, "ordinary_coordination", "r1"
		it.ReplyClassifiedOf = replyPolicyContentVersion(it)
		return it
	}
	compiled := func(route string, fresh bool) *InboxItem {
		it := lark()
		it.ReplyPolicy = &InboxReplyPolicySnapshot{Category: "ordinary_coordination", Route: route, PolicyRevision: "r1"}
		if fresh {
			it.ReplyPolicy.ContentVersion = replyPolicyContentVersion(it)
		} else {
			it.ReplyPolicy.ContentVersion = "an earlier content"
		}
		return it
	}
	for _, c := range []struct {
		name            string
		it              func() *InboxItem
		reply, draft    bool
		wantSuggestions []assistantwire.InboxSuggestionAction
	}{
		{name: "Lark chat", it: lark, reply: true, draft: true},
		{name: "mail", it: func() *InboxItem {
			return &InboxItem{ID: "mail:a:t:1", Source: "mail", Kind: KindMail, Mail: &InboxMail{AccountID: "a", UIDs: []uint32{1}}}
		}, reply: true, draft: true},
		{name: "connector thread that takes replies", it: func() *InboxItem {
			return &InboxItem{ID: "github:t1", Source: "github", Connector: &InboxConnector{Thread: "t1", CanReply: true}}
		}, reply: true, draft: true},
		{name: "CI run", it: func() *InboxItem {
			return &InboxItem{ID: "github:t2", Source: "github", Connector: &InboxConnector{Thread: "t2"}}
		}},
		{name: "the assistant's own row", it: func() *InboxItem { return &InboxItem{ID: "assistant:1", Source: "assistant"} }},
		{name: "done", it: func() *InboxItem {
			it := lark()
			it.done(at, "user")
			return it
		}, reply: true},
		{name: "a suggested reply waits", it: func() *InboxItem {
			it := lark()
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "On it"}
			return it
		}, reply: true, wantSuggestions: []assistantwire.InboxSuggestionAction{"confirm", "edit", "reject", "instruct", "later"}},
		{name: "a conclusion waits", it: func() *InboxItem {
			it := lark()
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestConclusion, Text: "Nothing to do"}
			return it
		}, reply: true, draft: true, wantSuggestions: []assistantwire.InboxSuggestionAction{"confirm", "reject", "instruct", "later"}},
		{name: "quarantined", it: func() *InboxItem {
			it := lark()
			it.VisibilityExcluded = true
			return it
		}, reply: true},
		{name: "classified owner only", it: func() *InboxItem { return classified(ReplyRouteOwnerOnly) }, reply: true},
		{name: "classified owner draft", it: func() *InboxItem { return classified(ReplyRouteOwnerDraft) }, reply: true, draft: true},
		{name: "classified before new messages", it: func() *InboxItem {
			it := classified(ReplyRouteBot)
			it.Context += "\nAlice: and another thing"
			return it
		}, reply: true, draft: true},
		{name: "compiled snapshot routes to a bot", it: func() *InboxItem { return compiled(ReplyRouteBot, true) }, reply: true},
		{name: "compiled snapshot of an earlier content", it: func() *InboxItem { return compiled(ReplyRouteNoReply, false) }, reply: true, draft: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			it := c.it()
			l := it.listed()
			if got := l.CanReply.Or(!c.reply); got != c.reply || l.CanReply.IsZero() {
				t.Errorf("can_reply = %v (%d), want %v", got, l.CanReply, c.reply)
			}
			if got := l.CanDraft.Or(!c.draft); got != c.draft || l.CanDraft.IsZero() {
				t.Errorf("can_draft = %v (%d), want %v", got, l.CanDraft, c.draft)
			}
			raw, err := json.Marshal(l)
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Fatal(err)
			}
			if string(keys["can_reply"]) == "" || string(keys["can_draft"]) == "" {
				t.Errorf("the listed item leaves out its offers: %s", raw)
			}
			if c.wantSuggestions != nil {
				if l.Suggestion == nil || !slices.Equal(l.Suggestion.Actions, c.wantSuggestions) {
					t.Errorf("suggestion actions %v, want %v", l.Suggestion, c.wantSuggestions)
				}
				if it.Suggestion.Actions != nil {
					t.Errorf("listing wrote actions into the stored suggestion: %v", it.Suggestion.Actions)
				}
			}
			// The stored row carries none of it: listing writes them on the copy.
			stored, err := json.Marshal(it)
			if err != nil {
				t.Fatal(err)
			}
			var row struct {
				CanReply   json.RawMessage `json:"can_reply"`
				CanDraft   json.RawMessage `json:"can_draft"`
				Suggestion *struct {
					Actions json.RawMessage `json:"actions"`
				} `json:"suggestion"`
			}
			if err := json.Unmarshal(stored, &row); err != nil {
				t.Fatal(err)
			}
			if row.CanReply != nil || row.CanDraft != nil || row.Suggestion != nil && row.Suggestion.Actions != nil {
				t.Errorf("the stored item carries listed offers: %s", stored)
			}
		})
	}
}

// The item's own page carries how it can be handed off, for the user's own devices only: the presets in the request's
// language and the Agents that can take it (inboxoffer picks them; the shared cases are spec/fixtures/inbox-offers).
func TestInboxItemPageCarriesHandoffOffers(t *testing.T) {
	h := newInboxHub(t)
	d := newFleetDevs()
	d.add("studio", "Studio")
	now := time.Now().UTC().Truncate(time.Second)
	d.setSessions("studio", []proto.Session{
		{SessionID: "agent_1", Title: "Fix login", Cwd: "/work/app", Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Minute)},
		{SessionID: "agent_2", Title: "Docs", Cwd: "/work/docs", Status: proto.StatusIdle, UpdatedAt: now},
		{SessionID: "gone", Title: "Not running", Cwd: "/work/old", Status: proto.StatusOffline, UpdatedAt: now},
	})
	d.add("laptop", "Laptop").away = true
	d.setSessions("laptop", []proto.Session{{SessionID: "away", Title: "Away", Cwd: "/work/app", Status: proto.StatusWorking, UpdatedAt: now}})
	h.Service.devs = d
	it := &InboxItem{ID: "lark:f1:1", Source: "lark", Kind: KindDM, Last: "1", Title: "Alice", UpdatedAt: now,
		Lark: &InboxLark{FeedID: "f1"}}
	h.Service.inbox.mu.Lock()
	h.Service.inbox.items[it.ID] = it
	h.Service.inbox.mu.Unlock()

	get := func(lang, role string) (assistantwire.InboxHandoffOffers, bool) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/inbox/"+it.ID, nil)
		req.Header.Set("Accept-Language", lang)
		if role != "" {
			req.Header.Set(RoleHeader, role)
		}
		w := httptest.NewRecorder()
		h.routes().ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("GET the item: %d %s", w.Code, w.Body)
		}
		var out struct {
			CanReply *bool                             `json:"can_reply"`
			Handoff  *assistantwire.InboxHandoffOffers `json:"handoff"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.CanReply == nil || !*out.CanReply {
			t.Errorf("the item's page leaves out can_reply: %s", w.Body)
		}
		if out.Handoff == nil {
			return assistantwire.InboxHandoffOffers{}, false
		}
		return *out.Handoff, true
	}
	en, ok := get("en", "")
	if !ok {
		t.Fatal("the user's own device got no handoff")
	}
	var ids []assistantwire.InboxHandoffPresetID
	for _, p := range en.Presets {
		ids = append(ids, p.ID)
	}
	if !slices.Equal(ids, assistantwire.InboxHandoffPresetIDs) || en.Presets[0].Ask != "Summarize it, tell me what to do, and suggest a reply" {
		t.Errorf("presets %+v", en.Presets)
	}
	var targets []string
	for _, x := range en.Targets {
		targets = append(targets, string(x.MachineID)+"/"+string(x.SessionID)+" "+x.Machine)
	}
	if want := []string{"studio/agent_2 Studio", "studio/agent_1 Studio"}; !slices.Equal(targets, want) || en.More != 0 {
		t.Errorf("targets %q more %d, want %q and none more", targets, en.More, want)
	}
	if zh, _ := get("zh-Hans", ""); len(zh.Presets) != 3 || zh.Presets[0].Ask != "总结一下，告诉我要做什么，给出建议的回复" { // i18n-ignore
		t.Errorf("zh-Hans presets %+v", zh.Presets)
	}
	if _, ok := get("en", roleExtension); ok {
		t.Error("an extension reading the item learned the user's Agents")
	}
}

func TestInboxConversationOffersBelongToTheItemsManager(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	owner, other := newInboxHub(t), newInboxHub(t)
	owner.Service.id, other.Service.id = "manager-one", "manager-two"
	const itemID = "github:shared-item"
	for _, h := range []*inboxHub{owner, other} {
		h.Service.inbox.items[itemID] = &InboxItem{ID: itemID, Source: "github", Agent: &InboxAgent{MachineID: "server", SessionID: "processing"}}
		d := newFleetDevs()
		d.add("server", "Studio")
		d.add("laptop", "Laptop").away = true
		h.Service.devs = d
	}
	conversation := func(h *inboxHub, id string, minutes int) proto.Session {
		m, _ := h.Service.fleetMachine("server")
		return proto.Session{SessionID: id, Title: id, Cwd: m.assistantCwd(), Status: proto.StatusIdle, UpdatedAt: now.Add(time.Duration(minutes) * time.Minute)}
	}
	if _, err := owner.Service.updateSettings(t.Context(), func(cfg *Settings) error {
		cfg.Main, cfg.BackgroundSupervisor = "main", "supervisor"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	owner.Service.originSet(t.Context(), "server", "internal", OriginInbox, "github:another-item", "")
	owner.Service.archived.mu.Lock()
	owner.Service.archived.loaded = true
	owner.Service.archived.m = map[string]*convArchived{"archived": {MachineID: "server", At: now}}
	owner.Service.archived.mu.Unlock()
	deleted, closed := conversation(owner, "deleted", 14), conversation(owner, "closed", 13)
	deleted.SetDeleted(true)
	closed.Status = proto.StatusOffline
	track := conversation(owner, "track", 19)
	track.Cwd = filepath.Join(track.Cwd, "spaces", "health")
	track.Space = "health"
	owner.Service.devs.(*fleetDevs).setSessions("server", []proto.Session{
		conversation(owner, "notes", 0), conversation(owner, "planning", 3), conversation(owner, "research", 2), conversation(owner, "design", 1),
		conversation(owner, "main", 20), conversation(owner, "supervisor", 19), conversation(owner, "internal", 18),
		conversation(owner, "processing", 17), conversation(owner, "archived", 16), deleted, closed, track,
		conversation(other, "different-manager-directory", 21),
	})
	owner.Service.devs.(*fleetDevs).setSessions("laptop", []proto.Session{conversation(owner, "unreachable", 30)})
	other.Service.devs.(*fleetDevs).setSessions("server", []proto.Session{conversation(other, "other-conversation", 10)})

	get := func(h *inboxHub, query, role string) *assistantwire.InboxHandoffOffers {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/inbox/"+itemID+query, nil)
		r.Header.Set(RoleHeader, role)
		w := httptest.NewRecorder()
		h.routes().ServeHTTP(w, r)
		var out struct {
			Handoff *assistantwire.InboxHandoffOffers
		}
		if w.Code != 200 {
			t.Fatalf("GET inbox detail: %d %s", w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Handoff
	}
	check := func(out *assistantwire.InboxHandoffOffers, more int, want ...string) {
		t.Helper()
		if out == nil || out.MoreConversations == nil || *out.MoreConversations != more {
			t.Fatalf("offers %+v, want %d more conversations", out, more)
		}
		var got []string
		for _, c := range out.Conversations {
			got = append(got, string(c.MachineID)+"/"+string(c.SessionID))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("conversation offers %v, want %v", got, want)
		}
	}
	check(get(owner, "", ""), 1, "server/planning", "server/research", "server/design")
	check(get(owner, "?handoff_conversations=all", ""), 0, "server/planning", "server/research", "server/design", "server/notes")
	check(get(other, "?handoff_conversations=all", ""), 0, "server/other-conversation")
	if got := get(owner, "?handoff_conversations=all", roleExtension); got != nil {
		t.Fatalf("extension got private session offers: %+v", got)
	}
}
