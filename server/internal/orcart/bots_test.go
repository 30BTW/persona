package orcart_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The bots, their chats and their items as Orca 1.4.274 answers bots.roster, bots.chats and bots.items.list: the client
// asks for this computer's bots without their chats, picks the open Home Chat (never a closed earlier one) and keeps an
// item's question with its decisions and quick replies.
func TestBotsReadsRosterChatsAndItems(t *testing.T) {
	f := orcarttest.New(t)
	f.Handle("bots.roster", func(map[string]any) any {
		return map[string]any{"bots": []any{
			map[string]any{"id": "bot-1", "name": "Helper", "agent": "claude", "paused": false, "linked": []any{},
				"specialty": "Tidies the workspace."},
			map[string]any{"id": "", "name": "no id"},
		}}
	})
	f.Handle("bots.chats", func(map[string]any) any {
		return map[string]any{"bot": "Helper", "chats": []any{
			map[string]any{"id": "chat-old", "title": "Home", "lastActivityAt": 100, "home": true, "closed": true},
			map[string]any{"id": "chat-side", "title": "Side", "lastActivityAt": 150, "home": false, "closed": false},
			map[string]any{"id": "chat-home", "title": "Home", "lastActivityAt": 200, "home": true, "closed": false},
		}}
	})
	f.Handle("bots.items.list", func(map[string]any) any {
		return map[string]any{"botId": "bot-1", "botName": "Helper", "counts": map[string]any{"needs_you": 1}, "items": []any{
			map[string]any{"uid": "item-1", "number": 1, "title": "Review the report", "status": "needs_you",
				"chat": map[string]any{"id": "chat-home", "kind": "home", "title": "Home"}, "lastActivityAt": 300,
				"question": map[string]any{"eventId": "e4", "gist": "Done.", "text": "Done.\n\nWhich first?",
					"decisions": []any{map[string]any{"question": "Which first?", "multi": true, "replies": []any{
						map[string]any{"label": "Front end", "detail": "items 1 and 2", "recommended": true},
						map[string]any{"label": "Not now", "recommended": false},
					}}}}},
		}}
	})
	c := &orcart.Client{MetaPath: f.MetaPath}
	ctx := context.Background()

	bots, err := c.Bots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(bots) != 1 || bots[0].BotID != "bot-1" || bots[0].Name != "Helper" || bots[0].Agent != "claude" ||
		bots[0].Specialty != "Tidies the workspace." {
		t.Fatalf("bots %+v", bots)
	}
	if got := f.Trace("bots.roster"); len(got) != 1 || got[0] != `bots.roster {"withoutChats":true}` {
		t.Fatalf("roster call %v", got)
	}

	open, err := c.BotChats(ctx, &bots[0])
	if err != nil {
		t.Fatal(err)
	}
	if bots[0].HomeSessionID != "chat-home" || bots[0].HomeTitle != "Home" || bots[0].LastActiveMs != 200 {
		t.Fatalf("home chat %+v", bots[0])
	}
	if len(open) != 2 || open[0] != "chat-side" || open[1] != "chat-home" {
		t.Fatalf("open chats %v (a closed earlier Home Chat must not count)", open)
	}
	if got := f.Trace("bots.chats"); len(got) != 1 || got[0] != `bots.chats {"all":true,"botId":"bot-1"}` {
		t.Fatalf("chats call %v", got)
	}

	items, err := c.BotItems(ctx, "bot-1", proto.OrcaItemNeedsYou)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Trace("bots.items.list"); len(got) != 1 || got[0] != `bots.items.list {"botId":"bot-1","limit":50,"statuses":["needs_you"]}` {
		t.Fatalf("items call %v", got)
	}
	if items.BotID != "bot-1" || items.Name != "Helper" || len(items.Items) != 1 {
		t.Fatalf("items %+v", items)
	}
	it := items.Items[0]
	if it.ItemID != "item-1" || it.Status != proto.OrcaItemNeedsYou || !it.Status.Valid() || it.ChatSessionID != "chat-home" ||
		it.LastActiveMs != 300 || it.Question == nil || it.Question.EventID != "e4" || len(it.Question.Decisions) != 1 {
		t.Fatalf("item %+v", it)
	}
	d := it.Question.Decisions[0]
	if d.Question != "Which first?" || !d.Multi || len(d.Replies) != 2 || d.Replies[0].Label != "Front end" ||
		d.Replies[0].Detail != "items 1 and 2" || !d.Replies[0].Recommended || d.Replies[1].Recommended {
		t.Fatalf("decision %+v", d)
	}
}

// bots.list answers every bot in one call: its Home Chat for its owner, its home folder as worktree.ps names it, and how
// many items wait on the owner, unless Orca cannot count them just now. An Orca without it says so.
func TestBotsAtOnce(t *testing.T) {
	f := orcarttest.New(t)
	c := &orcart.Client{MetaPath: f.MetaPath, ReadOnly: true}
	if _, _, _, err := c.BotsAtOnce(t.Context()); !orcart.IsCode(err, "method_not_found") {
		t.Fatalf("an Orca without bots.list: %v", err)
	}
	counts := map[string]any{"needsYou": map[string]any{"bot-1": 2}}
	f.Handle("bots.list", func(map[string]any) any {
		answer := map[string]any{"botsEnabled": true, "bots": []any{
			map[string]any{"id": "bot-1", "name": "Helper", "agent": "claude", "paused": false, "chatSessionId": "chat-home",
				"folder": "helper", "folderWorkspaceId": "ws-1", "hostId": "local", "createdAt": 1795750000000},
			map[string]any{"id": "bot-2", "name": "Fresh", "agent": "codex", "paused": true, "chatSessionId": nil,
				"folder": "fresh", "folderWorkspaceId": "ws-2", "hostId": "local", "createdAt": 1795751000000},
			map[string]any{"id": "", "name": "no id"}}}
		for k, v := range counts {
			answer[k] = v
		}
		return answer
	})
	bots, homes, counted, err := c.BotsAtOnce(t.Context())
	if err != nil || !counted || len(bots) != 2 || homes["bot-1"] != "folder:ws-1" || homes["bot-2"] != "folder:ws-2" {
		t.Fatalf("bots %+v %v %v %v", bots, homes, counted, err)
	}
	if b := bots[0]; !reflect.DeepEqual(b, proto.OrcaBot{BotID: "bot-1", Name: "Helper", Agent: "claude", HomeSessionID: "chat-home", LastActiveMs: 1795750000000, NeedsYou: 2}) {
		t.Errorf("a bot at work %+v", b)
	}
	if b := bots[1]; !reflect.DeepEqual(b, proto.OrcaBot{BotID: "bot-2", Name: "Fresh", Agent: "codex", Paused: true, LastActiveMs: 1795751000000}) {
		t.Errorf("a bot never opened %+v", b)
	}
	counts = nil
	if _, _, counted, err = c.BotsAtOnce(t.Context()); err != nil || counted {
		t.Errorf("without counts: counted %v %v", counted, err)
	}
	if bad := f.Invalid(); len(bad) > 0 {
		t.Errorf("Orca's schema refused %v", bad)
	}
}

// How many of a bot's items are open comes from Orca's counts, which cover what the page and the statuses leave out; an
// answer without counts is counted itself. An item its owner put off says until when.
func TestBotItemsOpenCount(t *testing.T) {
	f := orcarttest.New(t)
	answer := map[string]any{"botId": "bot-1", "botName": "Helper", "counts": map[string]any{"needs_you": 1, "waiting": 2, "planned": 1, "done": 9, "canceled": 3},
		"items": []any{
			map[string]any{"uid": "item-1", "status": "needs_you", "snoozedUntil": nil},
			map[string]any{"uid": "item-2", "status": "needs_you", "snoozedUntil": 1795760000000},
			map[string]any{"uid": "item-3", "status": "done"}}}
	f.Handle("bots.items.list", func(map[string]any) any { return answer })
	c := &orcart.Client{MetaPath: f.MetaPath}
	items, err := c.BotItems(t.Context(), "bot-1")
	if err != nil || items.Open != 4 || len(items.Items) != 3 || items.Items[0].SnoozedUntilMs != 0 || items.Items[1].SnoozedUntilMs != 1795760000000 {
		t.Fatalf("items %+v %v", items, err)
	}
	delete(answer, "counts")
	if items, err = c.BotItems(t.Context(), "bot-1"); err != nil || items.Open != 2 {
		t.Fatalf("without counts: %+v %v", items, err)
	}
}

// A bot shared with somebody has a Home Chat for them too, which may have been used last: the owner's is the bot's.
func TestBotHomeIsItsOwners(t *testing.T) {
	f := orcarttest.New(t)
	f.Handle("bots.chats", func(map[string]any) any {
		return map[string]any{"bot": "Helper", "chats": []any{
			map[string]any{"id": "chat-shared", "title": "Alex's Home", "lastActivityAt": 300, "home": true,
				"homeOf": map[string]any{"accountId": "account-1"}, "closed": false},
			map[string]any{"id": "chat-home", "title": "Home", "lastActivityAt": 200, "home": true, "homeOf": "owner", "closed": false},
		}}
	})
	home, title, _, err := (&orcart.Client{MetaPath: f.MetaPath}).BotHome(t.Context(), "bot-1")
	if err != nil || home != "chat-home" || title != "Home" {
		t.Fatalf("home chat %q %q %v", home, title, err)
	}
}

// An answer goes to the item as its owner, naming the question it answers, with a request id that makes a retry land
// once; nothing is sent for an empty answer.
func TestAnswerBotItemPostsTheOwnersComment(t *testing.T) {
	f := orcarttest.New(t)
	f.Handle("bots.items.owner.comment", func(map[string]any) any { return map[string]any{"eventId": "e5"} })
	c := &orcart.Client{MetaPath: f.MetaPath}
	if err := c.AnswerBotItem(context.Background(), "item-1", "e4", "Front end", "orcaitem_abc"); err != nil {
		t.Fatal(err)
	}
	if err := c.AnswerBotItem(context.Background(), "item-1", "e4", "  ", "orcaitem_abc"); err == nil {
		t.Fatal("an empty answer was accepted")
	}
	got := f.Trace("bots.items.owner.comment")
	if len(got) != 1 || got[0] != `bots.items.owner.comment {"item":"item-1","questionId":"e4","requestId":"orcaitem_abc","text":"Front end"}` {
		t.Fatalf("comment calls %v", got)
	}
}

// A read-only client (the live check against the user's own Orca) may read the bots but never answer an item.
func TestReadOnlyClientReadsBotsButNeverAnswers(t *testing.T) {
	f := orcarttest.New(t)
	f.Handle("bots.roster", func(map[string]any) any { return map[string]any{"bots": []any{}} })
	c := &orcart.Client{MetaPath: f.MetaPath, ReadOnly: true}
	if _, err := c.Bots(context.Background()); err != nil {
		t.Fatalf("read-only roster: %v", err)
	}
	if err := c.AnswerBotItem(context.Background(), "item-1", "e4", "yes", "r"); err == nil {
		t.Fatal("read-only client answered an item")
	}
	if f.Count("bots.items.owner.comment") != 0 {
		t.Fatal("a read-only client wrote to Orca")
	}
}

func TestBotChatTitlesAndChatTabsWithTitles(t *testing.T) {
	f := orcarttest.New(t)
	f.Handle("bots.chats", func(map[string]any) any {
		return map[string]any{"bot": "mybot", "chats": []any{
			map[string]any{"id": "chat-closed", "title": "Home", "lastActivityAt": 100, "home": true, "closed": true},
			map[string]any{"id": "chat-home", "title": "  Home  ", "lastActivityAt": 200, "home": true, "closed": false},
			map[string]any{"id": "chat-side", "title": "  Fix login bug  ", "lastActivityAt": 250, "home": false, "closed": false},
			map[string]any{"id": "chat-blank", "title": "   ", "lastActivityAt": 260, "home": false, "closed": false},
			map[string]any{"id": "chat-was-home", "title": nil, "lastActivityAt": 90, "home": false, "closed": true},
		}}
	})
	f.Handle("session.tabs.listAll", func(map[string]any) any {
		return map[string]any{"snapshots": []any{
			map[string]any{"worktree": "wt-1", "tabs": []any{
				map[string]any{"type": "agent-session", "sessionId": "chat-home", "agent": "claude", "title": "  Home  "},
				map[string]any{"type": "agent-session", "sessionId": "chat-side", "agent": "claude", "title": "Fix login bug", "customTitle": "  Renamed task  "},
				map[string]any{"type": "agent-session", "sessionId": "chat-blank", "agent": "claude", "title": "Refactor parser", "customTitle": "   "},
				map[string]any{"type": "terminal", "sessionId": "term-1", "agent": "claude", "title": "Ignored"},
			}},
		}}
	})
	c := &orcart.Client{MetaPath: f.MetaPath}
	ctx := context.Background()

	bot := proto.OrcaBot{BotID: "bot-1", Name: "mybot"}
	open, titles, untitled, err := c.BotChatTitles(ctx, &bot)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 3 || open[0] != "chat-home" || open[1] != "chat-side" || open[2] != "chat-blank" {
		t.Fatalf("open %v", open)
	}
	if titles["chat-home"] != "Home" || titles["chat-side"] != "Fix login bug" {
		t.Fatalf("titles %v", titles)
	}
	if _, ok := titles["chat-closed"]; ok {
		t.Fatalf("closed chat leaked into titles: %v", titles)
	}
	if _, ok := titles["chat-blank"]; ok {
		t.Fatalf("blank title stored: %v", titles)
	}

	if !slices.Equal(untitled, []proto.OrcaRef{"chat-blank", "chat-was-home"}) || f.Params("bots.chats")[0]["all"] != true {
		t.Fatalf("without a name: %v, asked with %v", untitled, f.Params("bots.chats")[0])
	}

	trees, tabTitles, customTitles, err := c.ChatTabsWithTitles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(trees) != 1 || len(trees[0].Agents) != 3 {
		t.Fatalf("trees %+v", trees)
	}
	if tabTitles["chat-home"] != "Home" || tabTitles["chat-side"] != "Fix login bug" || tabTitles["chat-blank"] != "Refactor parser" {
		t.Fatalf("tabTitles %v", tabTitles)
	}
	if customTitles["chat-side"] != "Renamed task" {
		t.Fatalf("customTitles %v", customTitles)
	}
	if _, ok := customTitles["chat-blank"]; ok {
		t.Fatalf("blank customTitle stored: %v", customTitles)
	}
	if trees[0].Agents[0].ConversationName != "Home" || trees[0].Agents[1].ConversationName != "Renamed task" || trees[0].Agents[2].ConversationName != "Refactor parser" {
		t.Fatalf("agents %+v", trees[0].Agents)
	}
}
