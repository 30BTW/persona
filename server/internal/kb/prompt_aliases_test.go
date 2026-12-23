package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// aliasModel answers with one reply and keeps each prompt's user text.
type aliasModel struct {
	reply string
	users []string
}

func (m *aliasModel) JSONMax(_ context.Context, _, user string, _ int, out any) error {
	m.users = append(m.users, user)
	return json.Unmarshal([]byte(m.reply), out)
}

// muchMerged is a knowledge base whose project "Garden plan" took in the projects named in old, in order.
func muchMerged(t *testing.T, m Model) (e *Engine, old []string) {
	t.Helper()
	e = testEngine(t, m)
	put := func(p *Project) {
		t.Helper()
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	put(&Project{Slug: "garden", Name: "Garden plan", Status: "active", OneLine: "beds are dug", Aliases: []string{"The beds"}})
	for _, a := range []string{"Amber", "Birch", "Cedar", "Dahlia", "Elder", "Fennel"} {
		for _, b := range []string{"Gate", "Hedge", "Path", "Shed", "Trellis"} {
			old = append(old, a+" "+b)
		}
	}
	for i, name := range old {
		slug := fmt.Sprintf("old-%d", i)
		put(&Project{Slug: slug, Name: name, Status: "active"})
		if err := e.MergeProjects("garden", slug, "test"); err != nil {
			t.Fatal(err)
		}
	}
	if p, _ := e.Store.Project("garden"); len(p.Aliases) != len(old)+1 {
		t.Fatalf("the fixture keeps %d aliases, want every old name", len(p.Aliases))
	}
	return e, old
}

// aliasesListed are the names the prompt user lists as aliases: what comes before the text the call is about.
func aliasesListed(user string, names []string) (out []string) {
	user, _, _ = strings.Cut(user, "已有标签")
	for _, n := range names {
		if strings.Contains(user, n) {
			out = append(out, n)
		}
	}
	return out
}

// A project merged many times lists at most maxProjectAliases names, the latest, and every one the chat mentions; a
// chat that uses an old name starts no second project, listed or not (#39846).
func TestCompressListsTheAliasesTheChatUses(t *testing.T) {
	compress := func(t *testing.T, text, reply string) (*Engine, []string, string) {
		m := &aliasModel{reply: reply}
		e, old := muchMerged(t, m)
		at := time.Now().UTC().Add(-time.Hour)
		c := &Chat{ID: "g1", Kind: "group", Name: "Neighbours", Created: at.Add(-time.Hour), LastAt: at}
		if err := e.Store.AppendMessages(c, []Line{{At: at, Sender: "Sam", Text: text}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
		if err := e.Compress(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		if len(m.users) != 1 {
			t.Fatalf("%d calls", len(m.users))
		}
		return e, old, m.users[0]
	}
	oneProject := func(t *testing.T, e *Engine) {
		t.Helper()
		live := 0
		for _, p := range e.Store.Projects() {
			if p.Live() {
				live++
			}
		}
		if p, _ := e.Store.Project("garden"); live != 1 || len(p.Chats) != 1 {
			t.Errorf("%d live projects, the garden linked to %v: want one, linked", live, p.Chats)
		}
	}
	digest := func(name string) string {
		return fmt.Sprintf(`{"summary":"s","one_line":"o","importance":"P2","relevance":30,"tags":[],"projects":[{"name":%q,"kind":"short","aliases":[],"update":"moved on","my_role":""}],"people":[]}`, name)
	}

	t.Run("mentioned", func(t *testing.T) { // written another way than the alias, as people do
		e, old, user := compress(t, "the BIRCH-hedge is dry, and amber gate squeaks", digest("Birch Hedge"))
		listed := aliasesListed(user, old)
		if len(listed) != maxProjectAliases || listed[0] != "Amber Gate" || listed[1] != "Birch Hedge" {
			t.Errorf("listed %d: %v, want %d with the two mentioned", len(listed), listed, maxProjectAliases)
		}
		if latest := aliasesListed(user, old[len(old)-(maxProjectAliases-2):]); len(latest) != maxProjectAliases-2 {
			t.Errorf("of the latest names only %v are listed", latest)
		}
		oneProject(t, e)
	})
	t.Run("not listed", func(t *testing.T) { // the model writes an old name the prompt left out
		e, old, user := compress(t, "the hedge of birches is dry", digest("Birch Hedge"))
		if listed := aliasesListed(user, old); strings.Join(listed, ",") != strings.Join(old[len(old)-maxProjectAliases:], ",") {
			t.Errorf("listed %v, want the latest %d", listed, maxProjectAliases)
		}
		oneProject(t, e)
	})
	t.Run("many mentioned", func(t *testing.T) { // the bound never leaves out a name the chat uses
		all := "Amber Gate, Amber Hedge, Amber Path, Amber Shed, Amber Trellis, Birch Gate, Birch Hedge, Birch Path, Birch Shed, Birch Trellis, Cedar Gate, Cedar Hedge, Cedar Path, Cedar Shed"
		_, old, user := compress(t, strings.ToLower(all), digest("Garden plan"))
		if listed := aliasesListed(user, old); strings.Join(listed, ", ") != all {
			t.Errorf("listed %v, want exactly the 14 mentioned", listed)
		}
	})
}

// Tagging items looks for the names in their titles and places.
func TestTagItemsListsTheAliasesTheTitlesUse(t *testing.T) {
	m := &aliasModel{reply: `{"items":[]}`}
	e, old := muchMerged(t, m)
	if err := e.Store.PutItem(&Item{Kind: KindEvent, ID: "e1", Title: "walk along the cedar-path", Where: "amber gate", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.TagItems(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if len(m.users) != 1 {
		t.Fatalf("%d calls", len(m.users))
	}
	if listed := aliasesListed(m.users[0], old); len(listed) != maxProjectAliases || listed[0] != "Amber Gate" || listed[1] != "Cedar Path" {
		t.Errorf("listed %v, want Amber Gate, Cedar Path and the latest %d", listed, maxProjectAliases-2)
	}
}

// A recording's summary looks for the names in its title and transcript.
func TestRecordingSummaryListsTheAliasesItMentions(t *testing.T) {
	m := &aliasModel{reply: `{"title":"t","summary":"s","one_line":"o","importance":"P2","relevance":30,"tags":[]}`}
	e, old := muchMerged(t, m)
	now := time.Now().UTC().Truncate(time.Second)
	putRecording(t, e, recID, recUpload(1, now.Add(-time.Hour), true, "the cedar shed roof leaks", "and the birch path is muddy"), now)
	if n := e.SummarizeRecordings(t.Context(), 3); n != 1 || len(m.users) != 1 {
		t.Fatalf("summarized %d in %d calls", n, len(m.users))
	}
	if listed := aliasesListed(m.users[0], old); len(listed) != maxProjectAliases || listed[0] != "Birch Path" || listed[1] != "Cedar Shed" {
		t.Errorf("listed %v, want Birch Path, Cedar Shed and the latest %d", listed, maxProjectAliases-2)
	}
}

// A duplicate check lists the old names the other project mentions, however old, and leaves the rest out.
func TestDedupeListsTheAliasesTheOtherSideUses(t *testing.T) {
	m := &aliasModel{reply: `{"same":false,"reason":"two things"}`}
	e, old := muchMerged(t, m)
	people := []string{"a", "b", "c"}
	g, _ := e.Store.Project("garden")
	g.People = people
	if err := e.Store.PutProject(g); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&Project{Slug: "fence", Name: "Fence", Status: "active", People: people}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutSummary(KindProject, "fence", "Runs along what we called the cedar path."); err != nil {
		t.Fatal(err)
	}
	e.DedupeProjects(t.Context(), 5)
	if len(m.users) != 1 {
		t.Fatalf("%d calls", len(m.users))
	}
	if listed := aliasesListed(m.users[0], old); len(listed) != maxProjectAliases || listed[0] != "Cedar Path" {
		t.Errorf("listed %v, want Cedar Path and the latest %d", listed, maxProjectAliases-1)
	}
}

// Up to maxProjectAliases, a prompt is what it was.
func TestPromptAliasesKeepsShortLists(t *testing.T) {
	p := &Project{Aliases: []string{"One", "Two", "Three"}}
	if got := promptAliases(p, ""); strings.Join(got, ",") != "One,Two,Three" {
		t.Errorf("got %v", got)
	}
}
