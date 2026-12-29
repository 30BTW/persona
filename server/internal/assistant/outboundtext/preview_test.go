package outboundtext_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A chat title that only repeats the target id in another case is not shown beside it (from the root's message_send
// M5 security review, MAJOR-1).
func TestFormatTargetDropsACaseVariantTitle(t *testing.T) {
	if got := outboundtext.FormatTarget(i18n.En, "oc_example_group", "OC_EXAMPLE_GROUP"); got != "oc_example_group" {
		t.Fatalf("FormatTarget duplicated case-variant target: %q", got)
	}
}

func TestPreviewDoesNotInterpretDisplayText(t *testing.T) {
	bindings := []outboundtext.Binding{{UserID: "123", Token: "Dr. Bob"}, {UserID: "456", Token: "Team +1"}}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		opt := assistantwire.InboxOutboundOption{Key: "larkcli:bot", Connector: "larkcli", Hint: i18n.T(lang, "assistant-outbound.larkcli_mentions_plain_text", i18n.Args{"mentions": "@Dr. Bob, @Team +1"})}
		bound, plain := outboundtext.EffectivePreviewMentions(&opt, bindings)
		if !reflect.DeepEqual(bound, []string{"@Dr. Bob", "@Team +1"}) || len(plain) != 0 {
			t.Fatalf("display text changed mention bindings: %v %v", bound, plain)
		}
	}
}

func TestPreparedPreviewPreservesLabels(t *testing.T) {
	long := strings.Repeat("x", 79) + "…"
	refs := []connectorwire.OutboundMention{{Ref: "1", Name: "Dr. Bob"}, {Ref: "2", Name: long}, {Ref: "3", Name: "Team +1"}, {Ref: "4", Name: "One"}, {Ref: "5", Name: "Two"}}
	labels := []string{"@Dr. Bob", "@" + long, "@Team +1", "@One", "@Two"}
	var bindings []outboundtext.Binding
	for _, ref := range refs {
		bindings = append(bindings, outboundtext.Binding{UserID: ref.Ref, Token: ref.Name})
	}
	bindings = append(bindings, outboundtext.Binding{UserID: "6", Token: "Three"})
	opt := assistantwire.InboxOutboundOption{Key: "right:bot", PlainMentions: refs, Hint: "@Dr. Bob… +2"}
	b, p := outboundtext.EffectivePreviewMentions(&opt, bindings)
	if !reflect.DeepEqual(p, labels) || !reflect.DeepEqual(b, []string{"@Three"}) {
		t.Fatalf("bound %v plain %v", b, p)
	}
	opt.PlainMentions = []connectorwire.OutboundMention{{Ref: "9", Name: "Dr. Bob"}, {Ref: "2", Name: "One"}}
	if b, p := outboundtext.EffectivePreviewMentions(&opt, bindings); len(p) != 0 || len(b) != 6 {
		t.Fatalf("other binding leaked preview %v %v", b, p)
	}
}
