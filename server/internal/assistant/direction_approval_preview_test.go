//go:build !assistant_shard || assistant_todo

package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDirectionsApprovalUsesNamesAndKeepsExactValuesInDetails(t *testing.T) {
	ctx := t.Context()
	hub := newFakeHub().withMachine()
	s := newTestService(t, hub)
	first, second, third, added := leadID(0), leadID(1), leadID(2), leadID(3)
	hub.setSessions("server",
		proto.Session{SessionID: first, MachineID: "server", Title: "Old title", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: added, MachineID: "server", Title: "Plant care", Assistant: true, Status: proto.StatusIdle},
	)
	setSettings(t, s, func(v *Settings) { v.Main = "main-chat" })
	if _, err := s.makeDirection(ctx, first, "", "", ""); err != nil {
		t.Fatal(err)
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{first, second, third} })
	if err := s.setDirectionName(ctx, first, "Weekend plans", "owner"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]string{third, added, first})
	change, err := s.setLeaders(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	lang := i18n.En
	diff := change.cardDiff(lang)
	fields := diff.Groups[0].Fields
	if len(fields) != 3 || fields[0].Label != "Removed" || fields[1].Before != "Plant care (position 2)" ||
		!strings.HasPrefix(fields[2].Before, "Weekend plans") || fields[2].After == nil || !strings.HasSuffix(*fields[2].After, "Weekend plans") {
		t.Fatalf("unexpected direction changes: %+v", fields)
	}
	if got := diff.Groups[0].Note; !strings.Contains(got, "unfinished tasks") {
		t.Fatalf("missing handoff consequence: %q", got)
	}
	visible, _ := json.Marshal(diff)
	for _, id := range []string{first, second, third, added} {
		if strings.Contains(string(visible), id) || strings.Contains(change.card(lang), id) {
			t.Fatalf("full ID %q is visible", id)
		}
	}
	input := settings.CardToolInput(settings.ToolName, "assistant.leaders", "Directions", "set", raw, change.approvalPreview(lang, "Directions", "", false), false)
	var payload struct {
		Before  *string
		After   *string
		Details struct{ Before, After []string }
	}
	if err := json.Unmarshal(input, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Before != nil || payload.After != nil || !slices.Equal(payload.Details.Before, []string{first, second, third}) ||
		!slices.Equal(payload.Details.After, []string{third, added, first}) {
		t.Fatalf("incorrect details: %+v", payload)
	}
	want := settings.ProposalDigest("assistant.leaders", "set", strings.Join([]string{first, second, third}, "\n"), strings.Join([]string{third, added, first}, "\n"))
	if change.proposalDigest != want {
		t.Fatal("proposal digest did not use the exact lists")
	}
}

func TestDirectionsApprovalDoesNotTreatInsertionAsReordering(t *testing.T) {
	names := map[string]string{"a": "A", "b": "B", "c": "C"}
	diff := directionApprovalGroup(i18n.En, []string{"a", "b"}, []string{"a", "c", "b"}, names)
	if len(diff.Fields) != 1 || diff.Fields[0].Label != "Added" || diff.Note != "" {
		t.Fatalf("unexpected direction changes: %+v", diff)
	}
}

func TestDirectionsApprovalHandlesRepeatedLegacyEntries(t *testing.T) {
	names := map[string]string{"a": "A", "b": "B"}
	diff := directionApprovalGroup(i18n.En, []string{"a", "a", "", "b"}, []string{"a", "b"}, names)
	if len(diff.Fields) != 0 || !strings.Contains(diff.Note, "stay the same") {
		t.Fatalf("legacy cleanup must keep the visible directions and order: %+v", diff)
	}
}
