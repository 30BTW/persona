package kbtools

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/prompts"
)

type queryRecordingReader struct {
	queries []string
}

func (r *queryRecordingReader) PrimaryMemoryConfigured() bool { return true }
func (r *queryRecordingReader) PrimaryMemorySceneReads(_ context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	r.queries = append(r.queries, p.Query)
	return nil
}

var _ memorySearchReader = (*queryRecordingReader)(nil)

func TestMainFactsStripsQuotedReplyFromRetrievalOnly(t *testing.T) {
	r := &queryRecordingReader{}
	c := NewWithSync(newHost(t), r)
	q := "> Comment on the alarm:\n> the old alert fired at night\n\nwhere is the alarm configured?"
	c.MainFacts(WithMemoryPersonal(t.Context(), true), q)
	if len(r.queries) != 1 {
		t.Fatalf("primary reads=%d, want 1", len(r.queries))
	}
	if r.queries[0] != "where is the alarm configured?" {
		t.Fatalf("retrieval query = %q", r.queries[0])
	}
}

func TestMainFactsSendsOnlyTheQuestionAfterAContextBlock(t *testing.T) {
	const question = "where is the alarm configured?"
	for name, message := range map[string]string{
		"lark bot":    prompts.RenderBotMessage(prompts.BotMessage{Persona: true, Topic: true, Language: "English", Text: question}),
		"supervision": "<persona-context kind=\"context\" title=\"Task supervision\">Use supervision_finish.</persona-context>\n" + question,
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.HasPrefix(message, "<persona-context") {
				t.Fatalf("fixture has no context block: %q", message)
			}
			r := &queryRecordingReader{}
			NewWithSync(newHost(t), r).MainFacts(WithMemoryPersonal(t.Context(), true), message)
			if len(r.queries) != 1 || r.queries[0] != question {
				t.Fatalf("queries = %q, want only the question", r.queries)
			}
		})
	}
}

func TestSearchRecallStripsQuotedReply(t *testing.T) {
	h := newHost(t)
	r := &queryRecordingReader{}
	c := NewWithSync(h, r)
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	q := "> old alarm details\n\nwhere is the alarm configured?"
	c.searchRecall(ctx, h.e, q, "", true)
	if len(r.queries) != 1 || r.queries[0] != "where is the alarm configured?" {
		t.Fatalf("queries=%v", r.queries)
	}
}

func TestPrepareHandoffStripsQuotedReply(t *testing.T) {
	h := newHost(t)
	r := &queryRecordingReader{}
	c := NewWithSync(h, r)
	q := "> old deployment note\n\nprepare the handoff"
	c.PrepareHandoff(t.Context(), q, "", "", func(context.Context) bool { return true })
	if len(r.queries) != 1 || r.queries[0] != "prepare the handoff" {
		t.Fatalf("handoff queries=%v", r.queries)
	}
}

const pastedReport = `The harbour crane passed its annual certificate review on Tuesday.
- Library catalogue migration moved twelve shelves of music scores.
- Bakery ovens need calibration before the winter festival opens.
- Museum lighting contractors replaced every gallery dimmer panel.
- Bicycle rental kiosks now accept seasonal membership cards.
- Aquarium filtration engineers scheduled another reservoir flush.
- Theatre costume storage was reorganised by decade and fabric.
Where is the orchard irrigation schedule?
Everything else in this report is background from the weekly newsletter.`

func TestMainFactsKeepsLongMessage(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule starts Thursday."}}); err != nil {
		t.Fatal(err)
	}
	queries, release := make(chan string, 1), make(chan struct{})
	defer close(release)
	slow := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		queries <- p.Query
		<-release // never answers within the round, and ignores its deadline
		return nil
	})
	got := NewWithSync(h, slow).MainFacts(WithMemoryPersonal(t.Context(), true), pastedReport)
	if len(got) != 1 || !strings.Contains(got[0].Assistant("").Text, "Thursday") {
		t.Errorf("local fact lost after a provider timeout: %v", got)
	}
	if sent := <-queries; sent != pastedReport {
		t.Errorf("provider query (%d bytes) = %q", len(sent), sent)
	}
}
