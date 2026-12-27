package fleetcountadapt

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
)

func liveActivityItemFor(t *testing.T, ix proto.Interaction) assistantwire.FleetItem {
	t.Helper()
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	sess := proto.Session{
		MachineID: "mac", SessionID: "s1", Title: "Demo",
		Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, UpdatedAt: now.Add(-time.Minute), SeenAt: now,
	}
	var f Fleet
	if _, failed := outcome.Unpack(f.Agent("Mac", &sess, false)); failed != nil {
		t.Fatal(Log(failed))
	}
	if _, failed := outcome.Unpack(f.Card(&ix, false)); failed != nil {
		t.Fatal(Log(failed))
	}
	var st assistantwire.FleetState
	var waiting []*proto.Session
	f.LiveActivity("en", &st, &waiting, func(*proto.Session) string { return "Demo" })
	if st.NeedsYou != 1 || len(st.Items) != 1 {
		t.Fatalf("LiveActivity = %+v, want one needs-you item", st)
	}
	return st.Items[0]
}

func baseReviewInteraction(id string) proto.Interaction {
	return proto.Interaction{
		ID: id, MachineID: "mac", SessionID: "s1",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "Bash: go test",
		CreatedAt: time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC),
	}
}

// A manager-required full-card review (top-level requires_review, mirrored in card.requires_review) keeps the
// interaction binding for Deny but withholds quick Allow on the Live Activity (#28613, #44641).
func TestLiveActivityReviewCardBlocksQuickAllowAndKeepsDenyBinding(t *testing.T) {
	ix := baseReviewInteraction("ix_review")
	ix.RequiresReview = true
	item := liveActivityItemFor(t, ix)

	if !item.AllowBlocked {
		t.Fatalf("reviewed item = %+v, want AllowBlocked", item)
	}
	if item.Interaction != ix.ID {
		t.Fatalf("reviewed item Interaction = %q, want %q retained for Deny", item.Interaction, ix.ID)
	}
	if item.InteractionCreatedAt == "" {
		t.Fatalf("reviewed item lost InteractionCreatedAt: %+v", item)
	}

	raw, err := json.Marshal(ix)
	if err != nil {
		t.Fatal(err)
	}
	wire := string(raw)
	if strings.Count(wire, `"requires_review":true`) < 2 {
		t.Fatalf("interaction JSON must carry top-level and card-mirror requires_review: %s", wire)
	}
	if !strings.Contains(wire, `"card":{`) {
		t.Fatalf("interaction JSON missing card mirror: %s", wire)
	}

	itemJSON, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(itemJSON), `"allowBlocked":true`) {
		t.Fatalf("item JSON = %s, want allowBlocked true", itemJSON)
	}
}

// Cards that need in-app input or a card-only answer carry the same block marker the Apple client computes from
// Interaction.requiresInput, including the server's own interaction-withheld cases (fields, hand-off, terminal-only).
func TestLiveActivityInputCardsBlockQuickAllow(t *testing.T) {
	cases := []struct {
		name             string
		ix               proto.Interaction
		dropsInteraction bool
	}{
		{
			name: "fields",
			ix: func() proto.Interaction {
				ix := baseReviewInteraction("ix_fields")
				ix.Fields = []proto.Field{{Key: "password", Secret: true}}
				return ix
			}(),
			dropsInteraction: true,
		},
		{
			name: "secret run",
			ix: func() proto.Interaction {
				ix := baseReviewInteraction("ix_secret_run")
				ix.ToolName = proto.SecretRunTool
				return ix
			}(),
		},
		{
			name: "secret hand-off",
			ix: func() proto.Interaction {
				ix := baseReviewInteraction("ix_handoff")
				ix.ToolName = proto.SecretHandoffTool
				return ix
			}(),
			dropsInteraction: true,
		},
		{
			name: "sender options",
			ix: func() proto.Interaction {
				ix := baseReviewInteraction("ix_sender")
				ix.SenderOptions = []proto.SenderOption{{Key: "bot:alpha", Connector: "chat", Identity: proto.OutboundIdentityBot}}
				return ix
			}(),
		},
		{
			name: "editable text",
			ix: func() proto.Interaction {
				ix := baseReviewInteraction("ix_editable")
				ix.EditableText = "Draft summary"
				return ix
			}(),
		},
		{
			name: "voice lint hard block",
			ix: func() proto.Interaction {
				ix := baseReviewInteraction("ix_lint")
				ix.LintReport = &proto.VoiceLintReport{HardBlocks: []proto.VoiceLintHardBlock{{}}}
				return ix
			}(),
		},
		{
			name: "terminal only",
			ix: func() proto.Interaction {
				ix := baseReviewInteraction("ix_terminal")
				ix.TerminalOnly = true
				return ix
			}(),
			dropsInteraction: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := liveActivityItemFor(t, tc.ix)
			if !item.AllowBlocked {
				t.Fatalf("item = %+v, want AllowBlocked for %s card", item, tc.name)
			}
			if tc.dropsInteraction && item.Interaction != "" {
				t.Fatalf("item Interaction = %q, want it dropped for %s card", item.Interaction, tc.name)
			}
		})
	}
}

// Ordinary permission and plan cards keep the quick actions and omit the additive flag.
func TestLiveActivityOrdinaryCardsOmitAllowBlocked(t *testing.T) {
	permission := baseReviewInteraction("ix_ok")
	item := liveActivityItemFor(t, permission)
	if item.AllowBlocked {
		t.Fatalf("ordinary permission item = %+v, want AllowBlocked false", item)
	}
	if item.Interaction != permission.ID {
		t.Fatalf("ordinary permission lost Interaction: %+v", item)
	}
	b, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "allowBlocked") {
		t.Fatalf("ordinary item JSON must omit allowBlocked: %s", b)
	}

	plan := baseReviewInteraction("ix_plan")
	plan.Kind = proto.IxPlan
	plan.Plan = "# Build plan"
	planItem := liveActivityItemFor(t, plan)
	if planItem.AllowBlocked {
		t.Fatalf("ordinary plan item = %+v, want AllowBlocked false", planItem)
	}
}

// The predicate mirrors every Apple Interaction.requiresInput branch, including kinds the Live Activity renders as a
// terminal fallback row rather than a card row (elicitation) and the nil card of a screen row.
func TestLiveActivityAllowBlockedPredicate(t *testing.T) {
	blocked := func(mutate func(*proto.Interaction)) bool {
		ix := baseReviewInteraction("ix_predicate")
		mutate(&ix)
		return liveActivityAllowBlocked(&ix)
	}
	if liveActivityAllowBlocked(nil) {
		t.Fatal("nil card must not be blocked")
	}
	for _, tc := range []struct {
		name string
		mut  func(*proto.Interaction)
		want bool
	}{
		{"ordinary permission", func(ix *proto.Interaction) {}, false},
		{"requires review", func(ix *proto.Interaction) { ix.RequiresReview = true }, true},
		{"fields", func(ix *proto.Interaction) { ix.Fields = []proto.Field{{Key: "pw"}} }, true},
		{"secret run", func(ix *proto.Interaction) { ix.ToolName = proto.SecretRunTool }, true},
		{"secret hand-off", func(ix *proto.Interaction) { ix.ToolName = proto.SecretHandoffTool }, true},
		{"elicitation", func(ix *proto.Interaction) { ix.Kind = proto.IxElicitation }, true},
		{"sender options", func(ix *proto.Interaction) { ix.SenderOptions = []proto.SenderOption{{Key: "a"}} }, true},
		{"editable text", func(ix *proto.Interaction) { ix.EditableText = "body" }, true},
		{"voice lint", func(ix *proto.Interaction) {
			ix.LintReport = &proto.VoiceLintReport{HardBlocks: []proto.VoiceLintHardBlock{{}}}
		}, true},
		{"terminal only", func(ix *proto.Interaction) { ix.TerminalOnly = true }, true},
		{"plain plan", func(ix *proto.Interaction) { ix.Kind = proto.IxPlan; ix.Plan = "# P" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := blocked(tc.mut); got != tc.want {
				t.Fatalf("liveActivityAllowBlocked = %v, want %v", got, tc.want)
			}
		})
	}
}
