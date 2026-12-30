package acceptance_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
)

// Ask.CardDue, ask by ask: a card is due for an ask waiting for its first card that nobody but the supervisor passed.
func TestAcceptCardDue(t *testing.T) {
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		a    *acceptance.Ask
		want bool
	}{
		{"none", nil, false},
		{"waiting for its card", &acceptance.Ask{AskedAt: at}, true},
		{"a claim in flight", &acceptance.Ask{Earlier: []string{"om_old"}}, false},
		{"its card went out", &acceptance.Ask{AskedAt: at, MessageID: "om_1", Messages: []string{"om_1"}}, false},
		{"no card due", &acceptance.Ask{AskedAt: at, NoCard: true}, false},
		{"passed by the owner", &acceptance.Ask{AskedAt: at, AcceptedAt: at}, false},
		{"passed by the supervisor", &acceptance.Ask{AskedAt: at, AcceptedAt: at, BySupervisor: true}, true},
		{"a conclusion the supervisor checked", &acceptance.Ask{AskedAt: at, AcceptedAt: at, BySupervisor: true, Conclusion: true, Outcome: acceptance.OutcomeDone}, true},
		{"passed by the supervisor, card-less", &acceptance.Ask{AskedAt: at, AcceptedAt: at, BySupervisor: true, NoCard: true}, false},
		{"passed by the supervisor, its card out", &acceptance.Ask{AskedAt: at, AcceptedAt: at, BySupervisor: true, MessageID: "om_1"}, false},
		{"passed by the assistant", &acceptance.Ask{AskedAt: at, AcceptedAt: at, ByAssistant: true, NoCard: true}, false},
		{"a decision settled", &acceptance.Ask{AskedAt: at, AcceptedAt: at, Conclusion: true, Outcome: acceptance.OutcomeDecide}, false},
	} {
		if got := c.a.CardDue(); got != c.want {
			t.Errorf("%s: CardDue = %v, want %v", c.name, got, c.want)
		}
	}
}
