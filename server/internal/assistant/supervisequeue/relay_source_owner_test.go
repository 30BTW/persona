package supervisequeue

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A relay's source says whether it carries the owner's own words. Only conversation_send / conversation_new, whose
// quote the hub verified, can set the flag; no other source does, and the rest of the source is unchanged.
func TestRelayMessageSourceOwnerQuoted(t *testing.T) {
	args := func(quoted bool) *proto.MessageSource {
		return RelayMessageSource("conversation_send", "conv-a", "Research", "", "approval-origin", "",
			"assistant_supervise", "assistant_notice", "ask_answer", "extension_event", "external_quiet",
			nil, false, false, true, quoted)
	}
	unquoted, quoted := args(false), args(true)
	if unquoted.OwnerQuoted || !quoted.OwnerQuoted {
		t.Fatalf("owner-quoted flag = %v/%v, want false/true", unquoted.OwnerQuoted, quoted.OwnerQuoted)
	}
	if quoted.Kind != proto.SourceConversation || quoted.ConversationID != "conv-a" || quoted.Title != "Research" {
		t.Fatalf("a quoted relay lost its conversation source: %+v", quoted)
	}

	// A quote never turns another tool's source into an owner-quoted one.
	for _, tool := range []string{"assistant_supervise", "assistant_notice", "extension_event", "external_quiet", "task_end"} {
		got := RelayMessageSource(tool, "conv-a", "Agent", "needs", "approval-origin", "",
			"assistant_supervise", "assistant_notice", "ask_answer", "extension_event", "external_quiet",
			[]string{"task_end"}, false, false, true, true)
		if got != nil && got.OwnerQuoted {
			t.Fatalf("tool %q reported the owner's quote: %+v", tool, got)
		}
	}
}

// The other early sources stay exactly as they were: standalone permission and watched card wake quote nobody.
func TestRelayMessageSourceUnquotedSources(t *testing.T) {
	for _, tc := range []struct {
		name                string
		standalone, watches bool
		wantKind            string
	}{
		{"standalone permission", true, false, proto.SourceSupervision},
		{"watched card wake", false, true, proto.SourceNotice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RelayMessageSource("ask_answer", "conv-a", "Agent", "", "approval-origin", "",
				"assistant_supervise", "assistant_notice", "ask_answer", "extension_event", "external_quiet",
				nil, tc.standalone, tc.watches, true, true)
			if got == nil || got.Kind != tc.wantKind || got.OwnerQuoted {
				t.Fatalf("source = %+v, want kind %q with no quote", got, tc.wantKind)
			}
		})
	}
}

// A conversation_new relay carries the flag too: it is the other tool whose quote the hub verifies.
func TestRelayMessageSourceOwnerQuotedConversationNew(t *testing.T) {
	got := RelayMessageSource("conversation_new", "conv-a", "Research", "", "approval-origin", "",
		"assistant_supervise", "assistant_notice", "ask_answer", "extension_event", "external_quiet",
		nil, false, false, true, true)
	if got == nil || got.Kind != proto.SourceConversation || !got.OwnerQuoted {
		t.Fatalf("conversation_new source = %+v, want a quoted conversation source", got)
	}
}
