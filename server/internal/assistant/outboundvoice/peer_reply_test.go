package outboundvoice

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestSourceChatReplyProbe(t *testing.T) {
	req := assistantwire.InboxOutboundPrepareParams{Channel: "source", Target: "original", ReplyTo: "private-message"}
	opts := []assistantwire.InboxOutboundOption{{Connector: "source", Disabled: true, ResolvedTarget: req.Target}}
	if !IsReplySource(req, "source", false, opts) {
		t.Fatal("a disabled bot can still identify its chat")
	}
	if IsReplySource(req, "source", true, opts) || IsReplySource(req, "other", false, opts) || IsReplySource(req, "source", false, nil) {
		t.Fatal("untrusted source")
	}
	for _, change := range []func(*assistantwire.InboxOutboundPrepareParams){
		func(r *assistantwire.InboxOutboundPrepareParams) { r.ReplyInThread = true },
		func(r *assistantwire.InboxOutboundPrepareParams) { r.SourceAccount = "2" },
		func(r *assistantwire.InboxOutboundPrepareParams) { r.Target = "elsewhere" },
		func(r *assistantwire.InboxOutboundPrepareParams) { r.ReplyTo = SourceChatReplyMarker },
	} {
		altered := req
		change(&altered)
		if IsReplySource(altered, "source", false, opts) {
			t.Fatalf("accepted %+v", altered)
		}
	}
}

func TestOnlyVerifiedPlainRouteCanReplaceDisabledNativeSender(t *testing.T) {
	const target, reply, chat = "oc_example", "om_example", "6001"
	source := assistantwire.InboxOutboundOption{
		Connector: "source", Key: "source:bot", OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot,
		ChatScope: connectorwire.OutboundChatScopeGroup, DispatchTarget: target, ResolvedTarget: target, Disabled: true,
	}
	owner := assistantwire.InboxOutboundOption{
		Connector: "peer", Key: "peer:owner", OptionKey: "owner", Identity: connectorwire.OutboundIdentityUser,
		ChatScope: connectorwire.OutboundChatScopeGroup, DispatchTarget: chat, ResolvedTarget: chat, Hint: "New message in the chat",
	}
	original := connectorwire.OutboundPrepare{Target: target, ReplyTo: reply}
	probe := connectorwire.OutboundPrepare{Target: chat, ReplyTo: SourceChatReplyMarker}
	filter := func(opts []assistantwire.InboxOutboundOption, thread bool) (bool, error) {
		return FilterAndCheckMessageSendOptions(nil, "source", target, reply, thread, i18n.En, false, []string{chat}, opts)
	}
	opts := []assistantwire.InboxOutboundOption{source, owner, owner}
	opts[2].Key = "other:owner"
	opts[2].Connector = "other"
	BindPeerReply(opts[1:2], probe, original)
	suppress, err := filter(opts, false)
	if err != nil || !suppress || opts[1].Disabled || !opts[2].Disabled || !opts[0].Disabled {
		t.Fatalf("expected only the verified plain option without a quote preview: %+v, %v", opts, err)
	}
	first := []assistantwire.InboxOutboundOption{source, owner}
	first[1].DispatchTarget = target
	BindPeerReply(first, probe, original)
	if _, err := filter(first, false); err != nil || first[1].Disabled || OptionSupportsNativeReply(first[1], "source", target, reply) {
		t.Fatalf("already resolved chat did not retain a verified plain post: %+v %v", first, err)
	}
	if _, err := filter(first, true); err == nil {
		t.Fatal("plain proof authorized a thread")
	}
	if _, err := filter([]assistantwire.InboxOutboundOption{source, owner}, false); err == nil {
		t.Fatal("unverified fallback was offered")
	}
	serialized, err := json.Marshal(opts[1])
	if err != nil {
		t.Fatal(err)
	}
	var fromWire assistantwire.InboxOutboundOption
	if err := json.Unmarshal(serialized, &fromWire); err != nil || fromWire.VerifiedPlainReplyTo != "" {
		t.Fatal("proof crossed wire")
	}
	for _, bad := range []struct {
		name  string
		alter func(*assistantwire.InboxOutboundOption, *connectorwire.OutboundPrepare)
	}{
		{"wrong target", func(o *assistantwire.InboxOutboundOption, _ *connectorwire.OutboundPrepare) {
			o.ResolvedTarget = "6002"
		}},
		{"untrusted alias", func(_ *assistantwire.InboxOutboundOption, p *connectorwire.OutboundPrepare) {
			p.ReplyTo = "cross-channel-reply"
		}},
		{"thread", func(_ *assistantwire.InboxOutboundOption, p *connectorwire.OutboundPrepare) { p.ReplyInThread = true }},
		{"bot", func(o *assistantwire.InboxOutboundOption, _ *connectorwire.OutboundPrepare) {
			o.Identity = connectorwire.OutboundIdentityBot
		}},
		{"missing disclosure", func(o *assistantwire.InboxOutboundOption, _ *connectorwire.OutboundPrepare) { o.Hint = "" }},
		{"disabled", func(o *assistantwire.InboxOutboundOption, _ *connectorwire.OutboundPrepare) { o.Disabled = true }},
	} {
		t.Run(bad.name, func(t *testing.T) {
			trial, p := []assistantwire.InboxOutboundOption{source, owner}, probe
			bad.alter(&trial[1], &p)
			BindPeerReply(trial[1:], p, original)
			if _, err := filter(trial, p.ReplyInThread); err == nil {
				t.Fatalf("accepted %s", bad.name)
			}
		})
	}
}
