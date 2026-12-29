package sessioncache

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func testMirrorOf(t *testing.T, origin proto.Interaction, destination string) proto.Interaction {
	t.Helper()
	mirror := origin
	mirror.ID = proto.ApprovalMirrorID(origin.ID, origin.CreatedAt)
	mirror.MirrorOf = origin.ID
	mirror.MirrorMain = false
	mirror.SessionID = destination
	return mirror
}

func TestPendingCardsRejectForgedID(t *testing.T) {
	cards := &PendingCards{}
	at := time.Date(2026, 12, 29, 1, 2, 3, 0, time.UTC)
	origin := proto.Interaction{
		ID: "ix_origin", Manager: assistantwire.AssistantID, SessionID: "side",
		Kind: proto.IxPermission, MirrorMain: true, CreatedAt: at,
	}
	updated, withdrawn, raised := cards.Announce(origin)
	if len(updated) != 1 || len(withdrawn) != 0 || !raised {
		t.Fatalf("origin announce = %d updates, %d withdrawn, raised=%v", len(updated), len(withdrawn), raised)
	}

	forged := origin
	forged.ID = "ix_runtime_chosen"
	forged.MirrorOf = origin.ID
	forged.MirrorMain = false
	forged.SessionID = "main"
	if validDisplayMirror(origin, forged) {
		t.Fatal("a runtime-chosen display ID passed hub validation")
	}
	updated, withdrawn, raised = cards.Announce(forged)
	if updated != nil || withdrawn != nil || raised {
		t.Fatalf("forged mirror accepted: updates=%v withdrawn=%v raised=%v", updated, withdrawn, raised)
	}
	if _, ok := cards.Find("ix_runtime_chosen"); ok {
		t.Fatal("forged card is in the table")
	}
	if got, ok := cards.Find(origin.ID); !ok || got.ID != origin.ID {
		t.Fatalf("origin was lost after forged attempt: %+v %v", got, ok)
	}
}

func TestPendingCardsOccurrenceAndCopy(t *testing.T) {
	cards := &PendingCards{}
	if got, initialized := cards.Snapshot(); initialized || got == nil {
		t.Fatalf("uninitialized snapshot = %v, initialized=%v", got, initialized)
	}
	if gone, ordered := cards.Replace(assistantwire.AssistantID, nil); len(gone) != 0 || len(ordered) != 0 {
		t.Fatalf("empty replace = %v, %v", gone, ordered)
	}
	got, initialized := cards.Snapshot()
	if !initialized || got == nil || len(got) != 0 {
		t.Fatalf("received empty snapshot = %v, initialized=%v", got, initialized)
	}

	at := time.Date(2026, 12, 29, 1, 2, 3, 0, time.UTC)
	origin := proto.Interaction{
		ID: "ix_occurrence", Manager: assistantwire.AssistantID, SessionID: "side",
		Kind: proto.IxPermission, MirrorMain: true, CreatedAt: at,
		Questions: []proto.Question{{Question: "q", Options: []proto.QuestionOption{{Label: "a"}}}},
		ToolInput: json.RawMessage(`{"command":"ls"}`),
		GatedCommand: &proto.GatedCommandSummary{
			References:   []string{"ref-a"},
			Interpreters: []string{"bash"},
		},
		MessagePreview:       &proto.ApprovalMessagePreview{Mentions: []string{"@bob"}, Attachments: []string{"f.txt"}},
		Elicitation:          &proto.Elicitation{Mode: "form", RequestedSchema: json.RawMessage(`{"k":1}`)},
		LintReport:           &proto.VoiceLintReport{HardBlocks: []proto.VoiceLintHardBlock{{Code: "x"}}},
		Dialog:               &dialogwire.Dialog{Options: []dialogwire.Option{{Keys: []string{"1"}}}, Steps: []dialogwire.Step{{Label: "s"}}},
		Delegate:             &proto.Delegate{Links: []proto.TodoCardLink{{Label: "l"}}, Deadline: &at},
		Suggestion:           &proto.RuleSuggestion{Scope: proto.RuleScope{Conditions: []string{"c"}}},
		OwnerApprovalPhrases: []string{"yes"},
		AlwaysKeys:           []string{"ls"},
	}
	updated, _, _ := cards.Announce(origin)
	if len(updated) != 1 {
		t.Fatalf("announce updated %d", len(updated))
	}

	// Mutating the caller's input after Announce must not reach the table.
	origin.Questions[0].Options[0].Label = "mutated"
	origin.ToolInput[0] = 'X'
	origin.GatedCommand.References[0] = "mutated"
	origin.MessagePreview.Mentions[0] = "@mutated"
	origin.Elicitation.RequestedSchema[0] = 'X'
	origin.LintReport.HardBlocks[0].Code = "mutated"
	origin.Dialog.Options[0].Keys[0] = "mutated"
	origin.Delegate.Links[0].Label = "mutated"
	origin.Suggestion.Scope.Conditions[0] = "mutated"
	origin.AlwaysKeys[0] = "mutated"

	found, ok := cards.Find(origin.ID)
	if !ok || found.Questions[0].Options[0].Label != "a" || string(found.ToolInput) != `{"command":"ls"}` ||
		found.GatedCommand.References[0] != "ref-a" || found.MessagePreview.Mentions[0] != "@bob" ||
		string(found.Elicitation.RequestedSchema) != `{"k":1}` || found.LintReport.HardBlocks[0].Code != "x" ||
		found.Dialog.Options[0].Keys[0] != "1" || found.Delegate.Links[0].Label != "l" ||
		found.Suggestion.Scope.Conditions[0] != "c" || found.AlwaysKeys[0] != "ls" {
		t.Fatalf("input mutation reached the table: %+v", found)
	}

	// Mutating a Find result must not change the table.
	found.Questions[0].Options[0].Label = "hack"
	found.GatedCommand.References[0] = "hack"
	found.Dialog.Options[0].Keys[0] = "hack"
	found.Delegate.Deadline = &time.Time{}
	again, ok := cards.Find(origin.ID)
	if !ok || again.Questions[0].Options[0].Label != "a" || again.GatedCommand.References[0] != "ref-a" ||
		again.Dialog.Options[0].Keys[0] != "1" || !again.Delegate.Deadline.Equal(at) {
		t.Fatalf("Find result mutation reached the table: %+v", again)
	}

	mirror := testMirrorOf(t, found, "main")
	mirrorUpdated, _, _ := cards.Announce(mirror)
	if len(mirrorUpdated) != 1 {
		t.Fatalf("mirror announce updated %d", len(mirrorUpdated))
	}

	// An earlier occurrence resolves nothing and leaves both cards.
	if ended, existed := cards.Resolve(assistantwire.AssistantID, origin.ID, at.Add(-time.Second)); ended != nil || existed {
		t.Fatalf("earlier occurrence resolved: %v %v", ended, existed)
	}
	if _, ok := cards.Find(origin.ID); !ok {
		t.Fatal("original removed by earlier occurrence resolution")
	}

	ended, existed := cards.Resolve(assistantwire.AssistantID, origin.ID, at)
	if !existed || len(ended) != 2 || ended[0].ID != origin.ID || ended[1].ID != mirror.ID {
		t.Fatalf("resolve ended = %+v existed=%v", ended, existed)
	}
	if _, ok := cards.Find(origin.ID); ok {
		t.Fatal("original remains after resolution")
	}
	if _, ok := cards.Find(mirror.ID); ok {
		t.Fatal("mirror remains after resolution")
	}

	// Resolving again without the card returns the ID and message time, existed=false.
	ended, existed = cards.Resolve(assistantwire.AssistantID, origin.ID, at)
	if existed || len(ended) != 1 || ended[0].ID != origin.ID || !ended[0].CreatedAt.Equal(at) {
		t.Fatalf("second resolve = %+v existed=%v", ended, existed)
	}

	// Replace copies inputs and returns detached ordered cards.
	replacement := []proto.Interaction{{
		ID: "ix_replace", Manager: assistantwire.AssistantID, SessionID: "s", Kind: proto.IxQuestion, CreatedAt: at,
		Questions: []proto.Question{{Options: []proto.QuestionOption{{Label: "b"}}}},
	}}
	gone, ordered := cards.Replace(assistantwire.AssistantID, replacement)
	if len(gone) != 0 {
		t.Fatalf("gone from empty table: %+v", gone)
	}
	if len(ordered) != 1 || !ordered[0].Publish || !ordered[0].Raised {
		t.Fatalf("ordered = %+v", ordered)
	}
	replacement[0].Questions[0].Options[0].Label = "mutated"
	ordered[0].Card.Questions[0].Options[0].Label = "mutated"
	snap, _ := cards.Snapshot()
	if len(snap) != 1 || snap[0].Questions[0].Options[0].Label != "b" {
		t.Fatalf("replace mutation reached table: %+v", snap)
	}
	snap[0].Questions[0].Options[0].Label = "mutated2"
	if snap2, _ := cards.Snapshot(); snap2[0].Questions[0].Options[0].Label != "b" {
		t.Fatalf("snapshot mutation reached table: %+v", snap2)
	}

	// Replacing the set with an empty one withdraws the previous card.
	gone, ordered = cards.Replace(assistantwire.AssistantID, nil)
	if len(gone) != 1 || gone[0].ID != "ix_replace" || len(ordered) != 0 {
		t.Fatalf("empty replace gone=%+v ordered=%+v", gone, ordered)
	}
	if snap, initialized := cards.Snapshot(); !initialized || len(snap) != 0 {
		t.Fatalf("snapshot after empty replace = %+v initialized=%v", snap, initialized)
	}
}

func TestPendingCardsConfirmationOwner(t *testing.T) {
	cards := &PendingCards{}
	at := time.Date(2026, 12, 29, 2, 3, 4, 0, time.UTC)
	ix := proto.Interaction{ID: "ix_confirm", Kind: proto.IxQuestion, CreatedAt: at, MirrorOf: "origin"}

	stored, ok := cards.PublishConfirmation("manager-a", ix)
	if !ok || stored.Manager != "manager-a" || stored.MirrorOf != "" {
		t.Fatalf("publish stored = %+v ok=%v", stored, ok)
	}
	if _, ok := cards.PublishConfirmation("manager-b", ix); ok {
		t.Fatal("foreign manager confirmation replaced the card")
	}
	if got, ok := cards.Find(ix.ID); !ok || got.Manager != "manager-a" {
		t.Fatalf("table owner changed: %+v %v", got, ok)
	}

	if _, ok := cards.EndConfirmation("manager-b", ix.ID, at); ok {
		t.Fatal("foreign manager ended the confirmation")
	}
	if _, ok := cards.EndConfirmation("manager-a", ix.ID, at.Add(time.Hour)); ok {
		t.Fatal("different occurrence ended the confirmation")
	}
	if got, ok := cards.EndConfirmation("manager-a", ix.ID, time.Time{}); !ok || got.ID != ix.ID {
		t.Fatalf("zero occurrence should end it: %+v %v", got, ok)
	}
	if _, ok := cards.EndConfirmation("manager-a", ix.ID, time.Time{}); ok {
		t.Fatal("confirmation ended twice")
	}
	if _, ok := cards.Find(ix.ID); ok {
		t.Fatal("confirmation remains after end")
	}
}
