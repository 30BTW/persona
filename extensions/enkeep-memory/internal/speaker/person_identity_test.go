package speaker

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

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
