package collab

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// The owner annotates an Agent's answer and sends it back: only its author is woken, its turn's context names the
// message at its current revision with that revision's annotations (an older revision's do not come along), and the
// request is refused while a run is in flight or for a message no Agent of the group wrote.
func TestRequestAuthorRevisionSendsTheAnnotatedRevisionToItsAuthorOnly(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore())
	groupID := newRelayGroup(t, eng)
	f := newFakeTransport()
	f.answers["codex"] = "First draft."
	x := startExecutor(t, eng, f)

	if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex draft it"}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, f, "codex")
	x.Wait()
	msgs, _, _, _ := eng.ListGroupMessages(ctx, groupID, 0, 0, 50)
	var draft collabwire.GroupMessage
	for _, m := range msgs {
		if m.SenderID == "codex" {
			draft = m
		}
	}
	if draft.ID == "" {
		t.Fatal("no draft from codex")
	}
	// An annotation on revision 1, then an edit to revision 2 and an annotation on it.
	if _, err := eng.AddAnnotation(ctx, collabwire.AddAnnotationRequest{GroupID: groupID, MessageID: draft.ID, ActorID: "owner",
		Kind: collabwire.AnnotationKindComment, Text: "stale note on v1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.EditMessage(ctx, collabwire.EditMessageRequest{GroupID: groupID, MessageID: draft.ID, ActorID: "codex", NewText: "First draft, tidied."}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AddAnnotation(ctx, collabwire.AddAnnotationRequest{GroupID: groupID, MessageID: draft.ID, ActorID: "owner",
		Kind: collabwire.AnnotationKindCritique, Text: "Keep the rollback."}); err != nil {
		t.Fatal(err)
	}

	// Only the owner asks; never for the owner's own message.
	if _, err := eng.RequestAuthorRevision(ctx, collabwire.AuthorRevisionRequest{GroupID: groupID, MessageID: draft.ID, ActorID: "verifier", Text: "@codex redo"}); !errors.Is(err, ErrUnauthorizedSpeaker) {
		t.Fatalf("a member asked for a revision: %v", err)
	}
	if _, err := eng.RequestAuthorRevision(ctx, collabwire.AuthorRevisionRequest{GroupID: groupID, MessageID: msgs[0].ID, ActorID: "owner", Text: "x"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("a revision of the owner's own message: %v", err)
	}

	f.mu.Lock()
	f.answers["codex"] = "Second draft with the rollback kept."
	f.mu.Unlock()
	// Hold the revision turn open so the second request demonstrably arrives while the run is in flight instead of
	// racing the fake transport's immediate answer.
	f.block["codex"] = true
	res, err := eng.RequestAuthorRevision(ctx, collabwire.AuthorRevisionRequest{GroupID: groupID, MessageID: draft.ID, ActorID: "owner",
		Text: "@codex please revise this following the notes."})
	if err != nil {
		t.Fatal(err)
	}
	if res.Run == nil || res.Message.ReplyTo != draft.ID || len(res.Message.Mentions) != 1 || res.Message.Mentions[0] != "codex" {
		t.Fatalf("revision request = %+v", res.Message)
	}
	if len(res.Message.EvidenceRefs) != 1 || res.Message.EvidenceRefs[0] != string(draft.ID)+"@2" {
		t.Fatalf("revision request evidence = %v, want %s@2", res.Message.EvidenceRefs, draft.ID)
	}
	waitStarted(t, f, "codex")
	// While that run is in flight, another request is refused.
	if _, err := eng.RequestAuthorRevision(ctx, collabwire.AuthorRevisionRequest{GroupID: groupID, MessageID: draft.ID, ActorID: "owner", Text: "@codex again"}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("a second request during the run: %v", err)
	}
	if _, _, err := eng.EndRun(ctx, groupID, res.Run.ID, "owner", "revision test done"); err != nil {
		t.Fatal(err)
	}
	x.Wait()

	f.mu.Lock()
	prompt := f.prompts["codex"]
	dispatched := append([]collabwire.ParticipantID(nil), f.dispatch...)
	f.mu.Unlock()
	if len(dispatched) != 2 || dispatched[1] != "codex" {
		t.Fatalf("dispatched %v, want codex twice and nobody else", dispatched)
	}
	if !strings.Contains(prompt, "You were asked about this message:\n["+string(draft.ID)+"@2 ") {
		t.Fatalf("the author's prompt does not anchor the message at revision 2:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Keep the rollback.") || strings.Contains(prompt, "stale note on v1") {
		t.Fatalf("the author's prompt carries the wrong annotations:\n%s", prompt)
	}
}
