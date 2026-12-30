package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"pgregory.net/rapid"
)

func TestHistoryListingExpansion(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		keep       bool
	}{
		{"discovered", HistoryUnlisted, true}, {"listed", "group", true}, {"whole", "dm", false},
		{"override", "group", false}, {"previously excluded", "group", false}, {"wider horizon", "group", false},
		{"missing scope", "group", false}, {"other filing", "group", false}, {"mixed", "group", false},
		{"larger context", "group", false}, {"larger mention context", "group", false}, {"include bot senders", "group", false},
		{"whole scope", "group", false}, {"excluded during refresh", "group", true},
		{"stopgap", "group", true}, {"staged listing", "group", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			days := 7
			sel := Defaults()
			sel.History = map[string]HistorySelection{"chat": {BackDays: &days}}
			switch tc.name {
			case "include bot senders":
				sel.Messages.Rules[RuleMentions] = MessageRule{On: true, IgnoreBotSenders: boolp(true)}
			case "whole scope":
				sel.Messages.Rules[RuleGroup] = MessageRule{On: true}
			}
			st, e := selEngine(t, &sel)
			assets := e.HistoryAssets(func(context.Context, string, bool) bool { return true })
			p, _, err := assets.LoadPlan("chat")
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			chat := connectorwire.HistoryChat{ID: "next", Kind: tc.kind}
			list := []connectorwire.HistoryChat{{ID: "first", Kind: "dm"}}
			if tc.name == "previously excluded" {
				sel.SetItem(SelectionItem{Source: "chat", Kind: ItemChat, ID: "next"})
				list = append(list, chat)
			}
			if err := p.Regenerate(list, now); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Approve(now); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(st.Dir, "history", "plan-chat.json")
			read := func() map[string]json.RawMessage {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var record map[string]json.RawMessage
				if err := json.Unmarshal(raw, &record); err != nil {
					t.Fatal(err)
				}
				return record
			}
			before := read()
			if tc.name == "whole scope" && !bytes.Contains(before["approved_unlisted"], []byte(`"whole": true`)) {
				t.Fatal("expected whole discovery scope")
			}
			added := []connectorwire.HistoryChat{chat}
			switch tc.name {
			case "previously excluded":
				sel.RemoveItem("chat", ItemChat, "next")
			case "override":
				sel.SetItem(SelectionItem{Source: "chat", Kind: ItemChat, ID: "next", Read: true})
			case "larger mention context":
				sel.Messages.Rules[RuleMentions] = MessageRule{On: true, Context: intp(2)}
			case "larger context":
				sel.Messages.Rules[RuleMine] = MessageRule{On: true, Context: intp(60)}
			case "include bot senders":
				sel.Messages.Rules[RuleMentions] = MessageRule{On: true}
			case "whole scope":
				sel.Messages.Rules[RuleGroup] = MessageRule{}
			case "wider horizon":
				days++
			case "other filing":
				added[0].Source = "other"
			case "mixed":
				added = append(added, connectorwire.HistoryChat{ID: "direct", Kind: "dm"})
			case "missing scope":
				delete(before, "approved_unlisted")
				raw, err := json.Marshal(before)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			p, _, err = assets.LoadPlan("chat")
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "staged listing" {
				if err := p.Regenerate(added, now); err != nil {
					t.Fatal(err)
				}
				if w, _, err := p.Check(); err != nil || !w.Changed {
					t.Fatalf("staged listing granted consent: %+v %v", w, err)
				}
				return
			}
			reads := 0
			e.Selection = func() *Selection { reads++; return &sel }
			if err := p.Regenerate(added, now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if reads != 0 {
				t.Fatal("listing evaluated rules before review")
			}
			switch tc.name {
			case "excluded during refresh":
				sel.SetItem(SelectionItem{Source: "chat", Kind: ItemChat, ID: "next"})
			case "stopgap":
				original := sel
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				sel = KeepEverything()
				if n, err := p.Review(true); n != 0 || !errors.Is(err, ErrHistorySelectionUnavailable) {
					t.Fatalf("stopgap: %d, %v", n, err)
				}
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, got) {
					t.Fatalf("stopgap changed stored plan: %v", err)
				}
				sel = original
				reads = 0
			}
			n, err := p.Review(true)
			if reads != 1 {
				t.Fatalf("selection reads = %d", reads)
			}
			if err != nil || (n == 0) != tc.keep {
				t.Fatalf("revoked %d, error %v", n, err)
			}
			after := read()
			if !tc.keep {
				if after["approved_at"] != nil || after["approved"] != nil || after["approved_unlisted"] != nil {
					t.Fatal("retained approval")
				}
				return
			}
			if len(after) != len(before) || string(before["approved_at"]) != string(after["approved_at"]) || string(before["approved_unlisted"]) != string(after["approved_unlisted"]) {
				t.Fatal("changed approval metadata")
			}
			if tc.name == "excluded during refresh" {
				var approvals map[string]ReadPlan
				if err := json.Unmarshal(after["approved"], &approvals); err != nil {
					t.Fatal(err)
				}
				if _, ok := approvals[chat.ID]; ok {
					t.Fatal("excluded chat inherited approval")
				}
				sel.RemoveItem("chat", ItemChat, chat.ID)
				if w, _, err := p.Check(); err != nil || !w.Changed {
					t.Fatalf("removing exclusion bypassed approval: %+v %v", w, err)
				}
				return
			}
			for _, c := range []connectorwire.HistoryChat{list[0], chat} {
				req := assistantwire.KBHistoryRead{Source: "chat", Chat: c, Need: assets.Selection().Need("chat", c)}
				if _, err := assets.Authorize(t.Context(), req); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestHistoryHandoffRecordsDisplayedScope(t *testing.T) {
	for _, rule := range []string{RuleMine, RuleMentions} {
		t.Run(rule, func(t *testing.T) {
			sel := Defaults()
			// This group depends on just one of the two personal rules.
			for _, name := range []string{RuleMine, RuleMentions} {
				sel.Messages.Rules[name] = MessageRule{On: name == rule}
			}
			store, e := selEngine(t, &sel)
			defer store.CloseArchive()
			a := e.HistoryAssets(func(context.Context, string, bool) bool { return true })
			p, _, err := a.LoadPlan("chat")
			if err != nil {
				t.Fatal(err)
			}
			when := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
			chats := []connectorwire.HistoryChat{{ID: "g", Kind: "group"}, {ID: "d", Kind: "dm"}}
			if err := p.Regenerate(chats, when.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Approve(when); err != nil {
				t.Fatal(err)
			}
			set := func(on bool) {
				defer store.ChangeHistoryConsent()()
				sel.Messages.Rules[rule] = MessageRule{On: on}
			}
			handoff := func(at *time.Time) {
				t.Helper()
				if ok, err := a.Handoff(t.Context(), "chat", "owner", false, at, a.HistoryRevision()); err != nil || !ok {
					t.Fatal("handoff", ok, err)
				}
			}
			shown := a.HistoryRevision()
			set(false)
			rapid.Check(t, func(rt *rapid.T) {
				stale := rapid.Uint64Range(0, shown).Draw(rt, "revision before the edit")
				if ok, err := a.Handoff(t.Context(), "chat", "owner", false, p.ApprovedAt(), stale); ok || !errors.Is(err, ErrHistoryNotApproved) {
					rt.Fatal("accepted a stale listing under the write lock", ok, err)
				}
			})
			if a.Selection().Need("chat", chats[0]).Read {
				t.Fatal("group still visible at confirmation")
			}
			handoff(p.ApprovedAt())
			handoff(nil)
			// A rollback reads the saved approval independently of the account binding.
			saved, found, err := LoadHistoryPlan(store.Dir, "chat")
			if err != nil || !found || saved.ApprovedAt() == nil || !saved.ApprovedAt().Equal(when) {
				t.Fatal("approval time changed", err)
			}
			if _, ok := saved.record.Approved["g"]; ok {
				t.Error("the hidden group survived in the saved approval")
			}
			set(true)
			if w, err := saved.Check(&sel, e.Retention()); err != nil || !w.Changed {
				t.Error("legacy reader accepted a group hidden at handoff", w, err)
			}
			if ok, err := a.Handoff(t.Context(), "chat", "owner", false, nil, 0); ok || !errors.Is(err, ErrHistoryNotApproved) {
				t.Fatal("restoring an undisclosed group must require approval", ok, err)
			}
			p, _, err = a.LoadPlan("chat")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Approve(when.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			handoff(p.ApprovedAt())
			set(false)
			handoff(nil)
			set(true)
			handoff(nil)
		})
	}
}
