package catalogtools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repository/catalogtools"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// catalogue is a saved catalogue in memory, and the owner's phone.
type catalogue struct {
	revision int64
	saved    []catalogtools.Entry
	cards    []proto.Interaction
	proposal catalogtools.Proposal
	propose  error
	isNew    error
	call     platformtest.ToolCaller
	answer   func(approvalops.Operation) (approvalops.Outcome, error)
}

func newCatalogue(projects int) *catalogue {
	c := &catalogue{revision: 4}
	for n := range projects {
		id := fmt.Sprintf("repo_%d", n)
		c.saved = append(c.saved, catalogtools.Entry{ID: id, Texts: []string{fmt.Sprintf("Project %d", n), fmt.Sprintf("example/project-%d", n), "Example research", "service"},
			View: func() (json.RawMessage, error) { return json.RawMessage(`{"id":"` + id + `"}`), nil }})
	}
	c.call = platformtest.RegisterTools(catalogtools.NewModule(catalogtools.Ports{
		Saved:     func(context.Context) (int64, []catalogtools.Entry, error) { return c.revision, c.saved, nil },
		Propose:   func(context.Context, json.RawMessage) (catalogtools.Proposal, error) { return c.proposal, c.propose },
		CheckNew:  func(context.Context, repository.Identity) error { return c.isNew },
		Explain:   func(_ context.Context, err error) error { return fmt.Errorf("explained: %w", err) },
		Lang:      func(context.Context) i18n.Lang { return i18n.En },
		NewCardID: func() string { return "ix_1" }, CardWait: func() time.Duration { return time.Minute },
		Confirm: func(_ context.Context, card proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
			c.cards = append(c.cards, card)
			return c.answer(op)
		},
	}))
	return c
}

type listed struct {
	Revision     int64 `json:"catalog_revision"`
	Repositories []struct{ ID string }
	NextCursor   string `json:"next_cursor"`
}

func (c *catalogue) list(t *testing.T, args string) listed {
	t.Helper()
	text, err := c.call(t.Context(), "", "", "repositories_list", args)
	var out listed
	if err != nil || json.Unmarshal([]byte(text), &out) != nil {
		t.Fatalf("%s: %s %v", args, text, err)
	}
	return out
}

func TestListPagesOneRevisionOfOneSearch(t *testing.T) {
	c := newCatalogue(5)
	first := c.list(t, `{"query":"service","limit":2}`)
	second := c.list(t, `{"query":" SERVICE ","limit":2,"cursor":"`+first.NextCursor+`"}`)
	third := c.list(t, `{"query":"service","limit":2,"cursor":"`+second.NextCursor+`"}`)
	var ids []string
	for _, page := range []listed{first, second, third} {
		for _, r := range page.Repositories {
			ids = append(ids, r.ID)
		}
	}
	if !reflect.DeepEqual(ids, []string{"repo_0", "repo_1", "repo_2", "repo_3", "repo_4"}) || third.NextCursor != "" || first.Revision != 4 {
		t.Fatalf("pages %v, last cursor %q, revision %d", ids, third.NextCursor, first.Revision)
	}
	if exact := c.list(t, `{"limit":5}`); len(exact.Repositories) != 5 || exact.NextCursor != "" {
		t.Fatalf("a full last page has a next one: %+v", exact)
	}
	for _, query := range []string{"Project 3", "project-3"} {
		if got := c.list(t, `{"query":"`+query+`"}`); len(got.Repositories) != 1 || got.Repositories[0].ID != "repo_3" {
			t.Errorf("search %q: %+v", query, got)
		}
	}
	if text, err := newCatalogue(0).call(t.Context(), "", "", "repositories_list", `{}`); err != nil || text != `{"catalog_revision":4,"repositories":[]}` {
		t.Fatalf("empty: %s %v", text, err)
	}
	for _, bad := range []string{`null`, `[]`, `{"query":null}`, `{"manager_id":"other"}`, `{"limit":0}`, `{"limit":51}`, `{"limit":1.5}`,
		`{"query":"` + strings.Repeat("x", 201) + `"}`, `{"cursor":"invalid"}`, `{"query":"changed","cursor":"` + first.NextCursor + `"}`} {
		if _, err := c.call(t.Context(), "", "", "repositories_list", bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	c.revision++
	if _, err := c.call(t.Context(), "", "", "repositories_list", `{"query":"service","cursor":"`+first.NextCursor+`"}`); err == nil {
		t.Error("a cursor outlived its revision")
	}
}

func TestGetReadsOneSavedRepository(t *testing.T) {
	c := newCatalogue(2)
	if text, err := c.call(t.Context(), "", "", "repository_get", `{"id":"repo_1"}`); err != nil || text != `{"id":"repo_1"}` {
		t.Fatalf("%s %v", text, err)
	}
	for args, want := range map[string]string{`{}`: "give a saved repository id", `{"id":"repo_9"}`: "not_found", `null`: "repository arguments must be an object"} {
		if _, err := c.call(t.Context(), "", "", "repository_get", args); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", args, err, want)
		}
	}
}

func addable(c *catalogue, save func(context.Context) (string, error)) {
	c.proposal = catalogtools.Proposal{Identity: repository.Identity{Provider: "github", CanonicalURL: "https://github.com/example/app", Path: "example/app"},
		Name: "app", Aliases: []string{"a"}, SaveMode: catalogtools.SaveReference, AgentCheckURL: "https://checks.example.test/7", Save: save,
		Durable: func(proto.Interaction, string, string, string) *approvalops.Durable { return nil }}
}

// Before the card nothing has changed and the answer says so; no card is shown.
func TestAddRefusedBeforeTheCard(t *testing.T) {
	for name, set := range map[string]func(*catalogue) (machine, self, want string){
		"arguments": func(c *catalogue) (string, string, string) {
			c.propose = errors.New("bad")
			return "m", "s", "bad; nothing"
		},
		"duplicate": func(c *catalogue) (string, string, string) {
			c.isNew = catalogtools.ErrDuplicate
			return "m", "s", "explained: the repository is saved already; nothing"
		},
		"no conversation": func(*catalogue) (string, string, string) {
			return "", "", "a calling conversation is required; nothing"
		},
	} {
		c := newCatalogue(0)
		addable(c, nil)
		machine, self, want := set(c)
		_, err := c.call(t.Context(), machine, self, "repository_add", `{}`)
		if !errors.Is(err, approvalops.ErrNotApplied) || !strings.HasPrefix(err.Error(), want) || len(c.cards) != 0 {
			t.Errorf("%s: %v, %d cards", name, err, len(c.cards))
		}
	}
}

func TestAddAsksThenSaves(t *testing.T) {
	c := newCatalogue(0)
	saves := 0
	addable(c, func(context.Context) (string, error) { saves++; return `{"id":"repo_1"}`, nil })
	c.answer = func(op approvalops.Operation) (approvalops.Outcome, error) {
		if saves != 0 {
			t.Error("saved before the owner answered")
		}
		if want := "m\x00s\x00repository\x00github\x00https://github.com/example/app"; op.Replacement != want {
			t.Errorf("replacement %q", op.Replacement)
		}
		text, err := op.Apply(t.Context(), proto.Resolution{})
		return approvalops.Outcome{Text: text}, err
	}
	text, err := c.call(t.Context(), "m", "s", "repository_add", `{}`)
	if err != nil || text != `{"id":"repo_1"}` || saves != 1 || len(c.cards) != 1 {
		t.Fatalf("%s %v, %d saves, %d cards", text, err, saves, len(c.cards))
	}
	card := c.cards[0]
	const input = `{"url":"https://github.com/example/app","provider":"github","name":"app","aliases":["a"],"purpose":"","save_mode":"reference","agent_check_url":"https://checks.example.test/7"}`
	if card.ID != "ix_1" || card.MachineID != "m" || card.SessionID != "s" || card.ToolName != "repository_add" || card.Kind != proto.IxPermission ||
		card.DecisionClass != proto.DecisionDirection || card.ExpiresAt.Sub(card.CreatedAt) != time.Minute || string(card.ToolInput) != input ||
		!strings.Contains(card.Summary, "https://checks.example.test/7") {
		t.Fatalf("card %+v", card)
	}
	// One saved while the owner read the card makes the proposal stale; any other failure is explained.
	for _, failed := range []struct{ save, want error }{{catalogtools.ErrDuplicate, approvalops.ErrStale}, {errors.New("down"), nil}} {
		saves = 0
		addable(c, func(context.Context) (string, error) { return "", failed.save })
		_, err := c.call(t.Context(), "m", "s", "repository_add", `{}`)
		if failed.want != nil && err != failed.want || failed.want == nil && (err == nil || err.Error() != "explained: down") {
			t.Errorf("save failed with %v: %v", failed.save, err)
		}
	}
}
