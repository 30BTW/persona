package convpins

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestOrdinaryIsAnOrderedProjectionNotALimit(t *testing.T) {
	pins := []assistantwire.ConversationPin{{ConversationID: "main", MachineID: "mac"}, {ConversationID: "side", MachineID: "mac"}, {ConversationID: "supervisor", MachineID: "mac"}, {ConversationID: "leader", MachineID: "mac"}, {ConversationID: "side", MachineID: "other"}, {ConversationID: "bad", MachineID: "mac"}, {ConversationID: "missing"}}
	for index := range Limit {
		pins = append(pins, assistantwire.ConversationPin{ConversationID: wireids.ConversationID(fmt.Sprintf("chat-%d", index)), MachineID: "mac"})
	}
	before := slices.Clone(pins)
	got := Ordinary(pins, "main", "supervisor", []string{"leader"}, func(id string) bool { return id != "bad" })
	if len(got) != 51 || got[0] != pins[1] || !slices.Equal(got[1:], pins[7:]) || !slices.Equal(before, pins) {
		t.Fatalf("projection lost order, changed input, or truncated old data: %v", got)
	}
}

func TestPinCapacityAndConversion(t *testing.T) {
	for _, count := range []int{49, 50, 51} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			ctx := t.Context()
			write, _, err := settings.ReadForEdit(ctx, new(grouptest.Store), &struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			var pins []assistantwire.ConversationPin
			for index := range count {
				pins = append(pins, assistantwire.ConversationPin{ConversationID: wireids.ConversationID(fmt.Sprintf("chat-%d", index)), MachineID: "mac"})
			}
			leaders := []string{"lead"}
			apply := func(command Command) (assistantwire.ConversationPinReceipt, error) {
				return command.Apply(ctx, write, &pins, &leaders, "main", "supervisor", func(left, right string) bool { return left == right }, func(string) (string, error) { return "mac", nil })
			}
			before := slices.Clone(pins)
			if receipt, err := apply(Command{id: "chat-2", pin: true}); err != nil || receipt.Changed || !receipt.Pinned || !slices.Equal(before, pins) {
				t.Fatal(receipt, err)
			}
			convert := Command{id: "lead", pin: true, convert: true}
			receipt, err := apply(convert)
			if count >= Limit {
				if !errors.Is(err, ErrFull) || receipt.Changed || !slices.Equal(leaders, []string{"lead"}) || !slices.Equal(pins, before) {
					t.Fatal("failed conversion changed identity", receipt, err)
				}
				if _, err := apply(Command{id: "more", pin: true}); !errors.Is(err, ErrFull) {
					t.Fatal(err)
				}
				return
			}
			if err != nil || !receipt.Changed || len(leaders) != 0 || pins[0].ConversationID != "lead" || !slices.Equal(pins[1:], before) {
				t.Fatal(receipt, err)
			}
			if retry, err := apply(convert); err != nil || retry.Changed {
				t.Fatal(retry, err)
			}
			if _, err := apply(Command{id: "lead"}); err != nil {
				t.Fatal(err)
			}
			if _, err := apply(convert); !errors.Is(err, ErrStale) {
				t.Fatal(err)
			}
		})
	}
}

func TestEligible(t *testing.T) {
	row := proto.Session{Assistant: true, Manager: "assistant"}
	for _, origin := range []string{"aside", "subagent", "meeting", "weekly_review"} {
		if Eligible(row, "assistant", origin, "") {
			t.Errorf("accepted %s", origin)
		}
	}
	if Eligible(row, "other", "", "") || Eligible(row, "assistant", "task", assistantwire.PurposeOwnerWordsProgress) || !Eligible(row, "assistant", "task", "scheduled") {
		t.Fatal("ownership or internal work classification")
	}
	for _, denied := range []proto.Session{{}, {Assistant: true, Space: "work"}, {Assistant: true, Archived: true}} {
		if Eligible(denied, "assistant", "", "") {
			t.Fatalf("accepted %+v", denied)
		}
	}
}

func TestTargetRequiresOneAuthoritativeCopy(t *testing.T) {
	lookup := func(machine string) (proto.Session, bool) {
		return proto.Session{Assistant: true, SessionID: "chat", MachineID: machine}, true
	}
	for _, test := range []struct {
		primary, owner, want string
		machines             []string
	}{
		{"home", "", "", []string{"left", "right"}},
		{"home", "right", "right", []string{"left", "right"}},
		{"left", "", "left", []string{"left", "right"}},
		{"home", "former", "right", []string{"right"}},
	} {
		target, err := Target("chat", test.primary, test.owner, test.machines, nil, func(left, right string) bool { return left == right }, lookup)
		if target.MachineID != test.want || (err != nil) != (test.want == "") {
			t.Fatalf("%+v: %s, %v", test, target.MachineID, err)
		}
	}
}
