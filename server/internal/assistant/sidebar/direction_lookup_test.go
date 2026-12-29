package sidebar_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDirectionTreeDigestIncludesLegacyOrder(t *testing.T) {
	modern := []byte(`{"directions":[],"conversations":[{"id":"gardening"},{"id":"painting"}]}`)
	before := []byte(`{"directions":[{"secretary":true,"tasks":["gardening","painting"]}]}`)
	after := []byte(`{"directions":[{"secretary":true,"tasks":["painting","gardening"]}]}`)
	if sidebar.DirectionTreeDigest(modern, before) == sidebar.DirectionTreeDigest(modern, after) {
		t.Fatal("a change confined to the classic order must notify classic readers")
	}
	if got, want := sidebar.DirectionTreeDigest(before, before), sha256.Sum256(before); got != want {
		t.Fatalf("identical wire layouts should retain their digest: %x, want %x", got, want)
	}
}

func TestDirectionLookupConversationNamesResolvesAliases(t *testing.T) {
	paneRow := proto.Session{
		MachineID: "box",
		SessionID: "pane-1",
		Assistant: true,
		Title:     "Pane Title",
	}
	paneRow.SetAliases([]string{"agy-conv-1"})

	rekeyLiveTitle := proto.Session{
		MachineID: "box",
		SessionID: "rekey-new",
		Assistant: true,
		Title:     "Row Fallback",
	}
	rekeyLiveTitle.SetAliases([]string{"rekey-old"})

	rekeyAliasTitle := proto.Session{
		MachineID: "box",
		SessionID: "rekey-new-2",
		Assistant: true,
		Title:     "Row Fallback 2",
	}
	rekeyAliasTitle.SetAliases([]string{"rekey-old-2"})

	archivedAlias := proto.Session{
		MachineID: "box",
		SessionID: "arch-new",
		Assistant: true,
		Archived:  true,
		Title:     "Archived",
	}
	archivedAlias.SetAliases([]string{"arch-old"})

	nonAssistantAlias := proto.Session{
		MachineID: "box",
		SessionID: "plain-new",
		Assistant: false,
		Title:     "Plain",
	}
	nonAssistantAlias.SetAliases([]string{"plain-old"})

	listed := []proto.Session{
		{MachineID: "box", SessionID: "exact-1", Assistant: true, Title: "Exact Title"},
		paneRow,
		rekeyLiveTitle,
		rekeyAliasTitle,
		archivedAlias,
		nonAssistantAlias,
	}

	lookup := sidebar.NewDirectionLookup(
		nil, nil,
		func(_ context.Context, machine string) ([]proto.Session, error) {
			if machine == "box" {
				return listed, nil
			}
			return nil, errors.New("not found")
		},
		nil, nil, errors.New("no device"),
	)

	titles := map[string]string{
		"rekey-new":   "Renamed Under Live ID",
		"rekey-old-2": "Title Under Alias",
	}
	wanted := map[string]bool{
		"exact-1":     true,
		"agy-conv-1":  true,
		"rekey-old":   true,
		"rekey-old-2": true,
		"arch-old":    true,
		"plain-old":   true,
		"missing":     true,
	}
	got := lookup.ConversationNames(
		t.Context(),
		wanted,
		[]string{"box"},
		func(m string) string { return m },
		func(string) {},
		func(id string) string { return titles[id] },
	)

	want := map[string]string{
		"exact-1":     "Exact Title",
		"agy-conv-1":  "Pane Title",
		"rekey-old":   "Renamed Under Live ID",
		"rekey-old-2": "Title Under Alias",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("ConversationNames = %v, want %v", got, want)
	}
	wantRemaining := map[string]bool{"arch-old": true, "plain-old": true, "missing": true}
	if !maps.Equal(wanted, wantRemaining) {
		t.Fatalf("remaining wanted = %v, want %v", wanted, wantRemaining)
	}
}

func TestStandingDoesNotInferDisconnectFromDeadline(t *testing.T) {
	lookup := sidebar.NewDirectionLookup(nil, nil, func(context.Context, string) ([]proto.Session, error) {
		return nil, context.DeadlineExceeded
	}, nil, nil, errors.New("no device"))
	for _, state := range []string{"", sidebar.ComputerOffline} {
		got, _, _, _ := lookup.Standing(context.Background(), "box", "session", func(string) (string, bool) { return state, false })
		if got != sidebar.ListUnknown && state == "" || state != "" && got != state {
			t.Fatalf("computer state %q produced %q", state, got)
		}
	}
}

func TestInventoryStandingAfterSessionMiss(t *testing.T) {
	for _, tc := range []struct {
		device assistantwire.Device
		err    error
		want   string
	}{
		{assistantwire.Device{}, context.DeadlineExceeded, sidebar.ListUnknown},
		{assistantwire.Device{StatusTimedOut: true}, nil, sidebar.ListUnknown},
		{assistantwire.Device{}, nil, sidebar.ComputerOffline},
		{assistantwire.Device{Reachable: true}, nil, ""},
	} {
		if got := sidebar.InventoryStanding(tc.device, true, tc.err); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
