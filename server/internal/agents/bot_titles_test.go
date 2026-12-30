package agents

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The names of the chats that wait are in a bot's row only as the title policy of their cards lets them be (#50636): the
// policy is asked with the computer, the session and the bot's folder, so that the same ids on another computer have an
// answer of their own, and a chat that no list has is judged by the folder. All else a row says is the same either way: the
// entries, where they lead, what they ask, the counts and the status.
func TestHeldBotsNameAChatAsTheTitlePolicyLetsThem(t *testing.T) {
	bot := helperBot()
	bot.BotID, bot.Folder = "a", "/bots/helper"
	bot.Waiting = []proto.OrcaBotWaiting{{ID: "i1/e1", SessionID: "side", ChatTitle: "Release *notes*", Ask: "Merge it?", LastActiveMs: 3},
		{ID: "i2/e1", ChatTitle: "Colors", Ask: "Which blue?", Closed: true}, {ID: "chat/x", SessionID: "side-2", OnlyInOrca: true}}
	roster := proto.OrcaBotRoster{Bots: []proto.OrcaBot{bot}, Chats: true}
	sources := map[string]map[proto.OrcaRef][]string{"studio": {"a": {"bot_a", "bot_by_hand"}}, "laptop": {"a": {"bot_a_laptop"}}}
	type asked struct{ machine, session, folder string }
	var kept func(asked) bool
	var held HeldBots
	look := held.UseTitles(func(machine, session, folder string) bool { return kept(asked{machine, session, folder}) })
	hold := func(machine string) []string { return held.Hold(machine, "", roster, true, sources[machine]) }
	titles := func(machine string) (out []string) {
		row, ok := look(machine, "a")
		if !ok {
			t.Fatalf("nothing kept of %s", machine)
		}
		plain := RowOfBot("", "", bot, true).WithChats(true)
		got := row.bot
		got.MachineID, got.Waiting = "", slices.Clone(got.Waiting)
		for i := range got.Waiting {
			out = append(out, got.Waiting[i].ChatTitle)
			got.Waiting[i].ChatTitle, plain.bot.Waiting[i].ChatTitle = "", ""
		}
		if row.bot = got; !row.Same(plain) {
			t.Fatalf("%s: more than the names changed:\n%+v\n%+v", machine, row, plain)
		}
		return out
	}
	want := func(what, machine string, names ...string) {
		t.Helper()
		if got := titles(machine); !slices.Equal(got, names) {
			t.Errorf("%s: %q, want %q", what, got, names)
		}
	}
	none := func(asked) bool { return false }
	kept = none
	hold("studio")
	hold("laptop")
	want("nothing is kept back", "studio", "Release notes", "Colors", "")
	kept = func(a asked) bool { return a == asked{"studio", "side", "/bots/helper"} }
	if got := held.Retitle("studio"); !slices.Equal(got, []string{"bot_a", "bot_by_hand"}) {
		t.Errorf("the rules changed: %v told", got)
	}
	want("one chat is", "studio", "", "Colors", "")
	if got := held.Retitle("laptop"); got != nil {
		t.Errorf("another computer, the same ids: %v told", got)
	}
	want("on another computer", "laptop", "Release notes", "Colors", "")
	if again := append(held.Retitle("studio"), hold("studio")...); again != nil {
		t.Errorf("nothing changed: %v told", again)
	}
	kept = func(a asked) bool { return a.session == "" }
	if got := hold("studio"); !slices.Equal(got, []string{"bot_a", "bot_by_hand"}) {
		t.Errorf("read again under other rules: %v told", got)
	}
	want("a chat no list has is", "studio", "Release notes", "", "")
	held.Hold("studio", "", proto.OrcaBotRoster{}, true, sources["studio"]) // the computer went away
	kept = func(a asked) bool { return a.folder == "/bots/helper" }
	if got := held.Retitle("studio"); !slices.Equal(got, []string{"bot_a", "bot_by_hand"}) {
		t.Errorf("the rules changed while the computer is away: %v told", got)
	}
	if row, _ := look("studio", "a"); slices.ContainsFunc(row.bot.Waiting, func(w proto.SessionBotWaiting) bool { return w.ChatTitle != "" }) || len(row.bot.Waiting) != 3 {
		t.Errorf("of the computer that is away: %+v", row.bot.Waiting)
	}
	kept = none
	held.Retitle("laptop")
	var without HeldBots
	without.Hold("studio", "", roster, true, sources["studio"])
	if row, _ := without.Row("studio", "a"); row.bot.Waiting[0].ChatTitle != "" || row.bot.Waiting[0].Ask != "Merge it?" {
		t.Errorf("without a policy: %+v", row.bot.Waiting[0])
	}
}
