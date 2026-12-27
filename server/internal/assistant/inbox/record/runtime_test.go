package record

import (
	"reflect"
	"slices"
	"testing"
)

// postToInbox rebases a committed post on a live row that changed meanwhile field by field with reflect, which panics
// on an unexported field ("reflect.Value.Interface: cannot return value obtained from unexported field or method").
// The unexported ones are rebased by hand in RebaseRuntime: a new one must be added there, and here.
func TestInboxPostRebaseCoversUnexportedFields(t *testing.T) {
	var unexported []string
	for f := range reflect.TypeFor[InboxItem]().Fields() {
		if !f.IsExported() {
			unexported = append(unexported, f.Name)
		}
	}
	if want := []string{"externalMoves", "externalChecking", "lastText", "lastTextOf", "lastMentioned", "replyClassifySerial", "receivedInCollection", "timing"}; !slices.Equal(unexported, want) {
		t.Fatalf("InboxItem's unexported fields are %v; RebaseRuntime handles %v: rebase the new one there", unexported, want)
	}
}

func TestRebaseInboxBookkeepingKeepsConcurrentChanges(t *testing.T) {
	before := InboxItem{replyClassifySerial: 3, receivedInCollection: false}
	live := InboxItem{replyClassifySerial: 3, receivedInCollection: true} // what the post's apply gave it
	latest := InboxItem{replyClassifySerial: 4}
	latest.timing.Queue("current", true)
	live.RebaseRuntime(&before, &latest)
	if live.replyClassifySerial != 4 || live.timing != latest.timing {
		t.Fatal("the concurrent classification or its draft timing was lost")
	}
	if !live.receivedInCollection {
		t.Fatal("unchanged meanwhile: the post's own received mark should stay")
	}
	// a concurrent consumer cleared the received mark: that stays too
	before, latest = InboxItem{receivedInCollection: true}, InboxItem{receivedInCollection: false}
	live = InboxItem{receivedInCollection: true}
	live.RebaseRuntime(&before, &latest)
	if live.receivedInCollection {
		t.Fatal("a mark cleared while the post was saving came back")
	}
}

// What only this process knows of an agent and an attempt, as TestInboxPostRebaseCoversUnexportedFields lists the item's.
// None may be exported: the row would store it, and undoing a failed write copies the exported fields.
func TestRuntimeFieldsStayUnexported(t *testing.T) {
	unexported := func(v reflect.Type) (names []string) {
		for f := range v.Fields() {
			if !f.IsExported() {
				names = append(names, f.Name)
			}
		}
		return names
	}
	for v, want := range map[reflect.Type][]string{
		reflect.TypeFor[InboxAgent](): {"savingRetry", "told", "signaled", "signaledOf", "deliveryFails", "deliveryAfter",
			"turnDraftSeq", "turnDraftSeqKnown", "turnDraftSeqFor"},
		reflect.TypeFor[InboxSuggestionAttempt](): {"active", "approvedPayloadHash", "approvedTransportHash", "draftPayloadHash",
			"unresolvedEntityCount", "frozenSendText", "frozenAuditText", "frozenWireMentions", "frozenRendererVersion", "hasFrozenTransport"},
	} {
		if got := unexported(v); !slices.Equal(got, want) {
			t.Errorf("%s keeps %v unexported, want %v: a new one also needs a case in the root's TestInboxRollbackLeavesRuntimeFields", v.Name(), got, want)
		}
	}
}
