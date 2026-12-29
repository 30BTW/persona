package sources

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestAgentUserItemRequiresPerMessageOrigin(t *testing.T) {
	day := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	h := &hub{
		sessions: []hubapi.Session{{Machine: "m1", ID: "s-origin", Started: day, Updated: day.Add(time.Hour)}},
		items: []hubapi.Item{
			{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "synthetic unresolved instruction"},
			{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindUser, Text: "synthetic verified instruction", Origin: "human_direct", SenderKind: "human"},
		},
	}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	s.Begin(st, "2026-11-03")
	if _, err := s.Recent(context.Background(), day, time.Time{}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Join(dayLines(t, s, "agents/m1/s-origin", "2026-11-03"), "\n")
	if !strings.Contains(lines, SpeakerUnverified+": synthetic unresolved instruction") {
		t.Fatalf("missing origin was not unresolved: %s", lines)
	}
	if !strings.Contains(lines, SpeakerUser+": synthetic verified instruction") {
		t.Fatalf("human_direct origin was not attributed to the owner: %s", lines)
	}
}
