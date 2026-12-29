package integration_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

func TestInboxRuleTier(t *testing.T) {
	cases := []struct {
		it   record.InboxItem
		want string
	}{
		{record.InboxItem{Kind: assistant.KindDM}, record.TierAction},
		{record.InboxItem{Kind: assistant.KindMention}, record.TierFYI},                                                         // no Lark block: not known to be an @me
		{record.InboxItem{Kind: assistant.KindMention, Lark: &assistant.InboxLark{}}, record.TierFYI},                           // neither flag set
		{record.InboxItem{Kind: assistant.KindMention, Lark: &assistant.InboxLark{AtAll: true}}, record.TierFYI},                // only @all: an announcement
		{record.InboxItem{Kind: assistant.KindMention, Lark: &assistant.InboxLark{AtMe: true}}, record.TierAction},              // @me alone
		{record.InboxItem{Kind: assistant.KindMention, Lark: &assistant.InboxLark{AtAll: true, AtMe: true}}, record.TierAction}, // @me as well
		{record.InboxItem{Kind: assistant.KindGroup}, record.TierFYI},
		{record.InboxItem{Kind: assistant.KindBot}, assistant.TierNoise},
		{record.InboxItem{Kind: assistant.KindDoc}, record.TierFYI},                                                 // no Doc block: not known to mention the user
		{record.InboxItem{Kind: assistant.KindDoc, Doc: &assistant.InboxDoc{Notice: "mention"}}, record.TierAction}, // someone @ed the user in the document
		{record.InboxItem{Kind: assistant.KindDoc, Doc: &assistant.InboxDoc{Notice: "comment"}}, record.TierFYI},    // a new comment, not addressed to the user
		{record.InboxItem{Kind: assistant.KindDoc, Doc: &assistant.InboxDoc{Notice: "reply"}}, record.TierFYI},      // a reply in a thread the user joined
		{record.InboxItem{Kind: assistant.KindDoc, Doc: &assistant.InboxDoc{Notice: "share"}}, record.TierFYI},      // shared with the user
		{record.InboxItem{Kind: assistant.KindDoc, Doc: &assistant.InboxDoc{}}, record.TierFYI},                     // unlabeled notice
		{record.InboxItem{Kind: record.KindMail, Mail: &record.InboxMail{Direct: true}}, record.TierFYI},
		{record.InboxItem{Kind: record.KindMail, Mail: &record.InboxMail{}}, assistant.TierNoise},
	}
	for i, c := range cases {
		docNotice, momentNotice := "", ""
		if c.it.Doc != nil {
			docNotice = c.it.Doc.Notice
		}
		if c.it.Moment != nil {
			momentNotice = c.it.Moment.Notice
		}
		larkAtMe := c.it.Lark != nil && c.it.Lark.AtMe
		mailDirect := c.it.Mail != nil && c.it.Mail.Direct
		got := inboxcontext.RuleTier(c.it.Connector != nil, "", false, false,
			c.it.Kind, larkAtMe, docNotice, momentNotice, mailDirect)
		if got != c.want {
			t.Errorf("%d: %q, want %q", i, got, c.want)
		}
	}
}
