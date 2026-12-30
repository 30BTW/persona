package speaker

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func TestMailFallbackRespectsSpeakerIdentity(t *testing.T) {
	const peerID = "mail-peer@example.com"
	o := Owner{Handles: []string{"owner@example.com"}}
	u := Unit{
		Entity:       "chats",
		Source:       "mail",
		Kind:         "mail",
		MailSourceID: "acc_0123456789ab-peer@example.com",
		Members:      []Person{{ID: peerID, Name: "Sample Peer"}},
	}
	for _, tc := range []struct {
		name, speaker, body string
		who, why            string
		authority           entry.SpeakerAuthority
	}{
		{"draft", voice.Ghost, "Draft text.", "", WhyNotPerson, entry.AuthAutomatedDispatch},
		{"assistant", voice.AI, "Assistant text.", "", WhyNotPerson, entry.AuthAIInferred},
		{"automation label", "Example Webhook", "A status update.", "", WhyNotPerson, entry.AuthAutomatedDispatch},
		{"automation account", "cli_example", "A status update.", "", WhyNotPerson, ""},
		{"owner address", "owner@example.com", "My reply.", entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement},
		{"owner sender label", "Sample Owner <OWNER@example.com>", "My reply.", entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement},
		{"owner forward", "owner@example.com", "> Earlier mail.", "", WhyQuoted, ""},
		{"correspondent forward", "Sample Peer", "> Earlier mail.", "", WhyQuoted, ""},
		{"source address", "Unmatched Display Name", "A reply.", PersonRef(peerID), WhyUnique, entry.AuthReportedByOther},
		{"missing speaker", "?", "A reply.", PersonRef(peerID), WhyUnique, entry.AuthReportedByOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u.Lines = []norm.Line{{N: 1, Speaker: tc.speaker, Body: tc.body}}
			r := Resolve(u, o)
			if r.Who[1] != tc.who || r.Why[1] != tc.why || r.Authority[1] != tc.authority {
				t.Errorf("attribution = (%q, %q, %q), want (%q, %q, %q)",
					r.Who[1], r.Why[1], r.Authority[1], tc.who, tc.why, tc.authority)
			}
		})
	}
}

func TestMailDaemonSourceStaysUnattributed(t *testing.T) {
	u := Unit{
		Entity:       "chats",
		Source:       "mail",
		Kind:         "mail",
		MailSourceID: "acc_0123456789ab-mailer-daemon@example.com",
		Lines:        []norm.Line{{N: 1, Speaker: norm.Me, Body: "Archived notice."}},
	}
	r := Resolve(u, Owner{})
	if r.Who[1] != "" || r.Why[1] != WhyNotPerson {
		t.Errorf("notification mailbox attribution = (%q, %q), want context only", r.Who[1], r.Why[1])
	}
}

func TestSharedNotificationMailRequiresUniquePersonalActor(t *testing.T) {
	u := Unit{Entity: "chats", Kind: "mail", MailSourceID: "account-notifications@example.com",
		Members: []Person{
			{ID: "mail-notifications@example.com", Name: "Alice Chen"},
			{ID: "mail-alice@example.com", Name: "Alice Chen"},
			{ID: "mail-other@example.com", Name: "Alys Chen"},
		},
		Lines: []norm.Line{
			{N: 1, Speaker: "Alice Chen", Body: "An ambiguous display name."},
			{N: 2, Speaker: "Alice Chen <noreply@example.com>", Body: "A notification."},
			{N: 3, Speaker: "Alice Chen <team-noreply@example.com>", Body: "Another notification."},
			{N: 4, Speaker: "Alice Chen <alice@example.com>", Body: "A display name formatted as an address."},
			{N: 5, Speaker: "Alys Chen <unknown@example.com>", Body: "An address outside the known members."},
		},
	}
	r := Resolve(u, Owner{})
	for _, n := range []int{1, 2, 3, 4, 5} {
		if r.Who[n] != "" {
			t.Errorf("line %d attributed to %q", n, r.Who[n])
		}
	}
	u.MailSourceID = "account-alice@example.com"
	u.Lines = []norm.Line{{N: 1, Speaker: "Alys Chen", Body: "A reply from an individual mailbox."}}
	if got := Resolve(u, Owner{}).Who[1]; got != PersonRef("mail-alice@example.com") {
		t.Fatalf("the personal address should take priority over the display name: %q", got)
	}
	u.Members[2].Handles = []string{"alice@example.com"}
	if got := Resolve(u, Owner{}).Who[1]; got != "" {
		t.Fatalf("ambiguous personal address attributed to %q", got)
	}
}
