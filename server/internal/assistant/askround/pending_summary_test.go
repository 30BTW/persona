package askround

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFormatOwnPendingAskUsersFiltersAndBounds(t *testing.T) {
	now := time.Date(2026, 11, 8, 15, 0, 0, 0, time.UTC)
	makeAsk := func(id, machine, session, question string, at time.Time) AskLater {
		return AskLater{
			Interaction: proto.Interaction{
				ID:        id,
				Kind:      proto.IxQuestion,
				ToolName:  "ask_user",
				MachineID: machine,
				SessionID: session,
				CreatedAt: at,
				Questions: []proto.Question{{Question: question}},
			},
		}
	}

	ended := makeAsk("ix_ended", "m1", "s1", "Already ended?", now.Add(-10*time.Minute))
	ended.EndedAt = now
	relayed := makeAsk("ix_relayed", "m1", "s1", "Waiting relay?", now.Add(-9*time.Minute))
	relayed.Message = "done"
	watch := AskLater{
		Interaction: proto.Interaction{
			ID:        "ix_watch",
			Kind:      proto.IxPermission,
			ToolName:  "park_watch",
			MachineID: "m1",
			SessionID: "s1",
			CreatedAt: now.Add(-8 * time.Minute),
			Summary:   "watch cmd",
		},
	}

	list := []AskLater{
		makeAsk("ix_other_session", "m1", "s2", "Other session question?", now),
		makeAsk("ix_other_machine", "m2", "s1", "Other machine question?", now),
		ended,
		relayed,
		watch,
		makeAsk("ix_second", "m1", "s1", "Deploy <prod>\nnow?", now.Add(2*time.Minute)),
		makeAsk("ix_first", "m1", "s1", "Merge release PR?", now.Add(1*time.Minute)),
	}

	st := &platformtest.MemStore{}
	if err := st.PutSetting(t.Context(), AskLaterKey, list); err != nil {
		t.Fatal(err)
	}
	h := &askBookHost{store: st}
	var book Book
	got := FormatOwnPendingAskUsers(t.Context(), h, &book, "m1", "s1")
	if book.Restored() {
		t.Fatal("FormatOwnPendingAskUsers must not mark Book restored")
	}
	for _, want := range []string{
		"ask_user_withdraw",
		"tool search",
		"clarifying",
		"- ix_first: Merge release PR?",
		"- ix_second: Deploy prod now?",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "ix_first") > strings.Index(got, "ix_second") {
		t.Errorf("summary not sorted oldest-first:\n%s", got)
	}
	for _, forbidden := range []string{"ix_other_session", "ix_other_machine", "ix_ended", "ix_relayed", "ix_watch", "<prod>"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("summary leaked or failed to sanitize %q:\n%s", forbidden, got)
		}
	}

	if other := FormatOwnPendingAskUsers(t.Context(), h, &book, "m1", "s3"); other != "" {
		t.Fatalf("unrelated conversation got non-empty summary: %q", other)
	}
	if blank := FormatOwnPendingAskUsers(t.Context(), h, &book, "", "s1"); blank != "" {
		t.Fatalf("blank machine got non-empty summary: %q", blank)
	}

	// Verify item cap and byte cap.
	var many []AskLater
	for i := range 10 {
		many = append(many, makeAsk(fmt.Sprintf("ix_%02d", i), "m1", "s1", strings.Repeat("question ", 20), now.Add(time.Duration(i)*time.Minute)))
	}
	bounded := formatOwnPendingAskUsers(many, "m1", "s1")
	if len(bounded) > ownPendingAskUserMaxBytes {
		t.Fatalf("summary len = %d, want <= %d", len(bounded), ownPendingAskUserMaxBytes)
	}
	lines := strings.Split(bounded, "\n")
	if len(lines)-1 > ownPendingAskUserMaxItems || len(lines)-1 == 0 {
		t.Fatalf("summary item count = %d, want 1..%d:\n%s", len(lines)-1, ownPendingAskUserMaxItems, bounded)
	}
}

func TestPendingAskDepth(t *testing.T) {
	ix := proto.Interaction{ToolName: "ask_user", ID: "choice", ToolInput: []byte(`{"depth":"quick"}`), Questions: []proto.Question{{Question: "Choose a date"}}}
	if !strings.Contains(formatOwnPendingAskLine(ix), "[depth=quick]") {
		t.Fatal("missing depth")
	}
	for _, raw := range []string{`{}`, `{"depth":"unexpected"}`, `{`} {
		ix.ToolInput = []byte(raw)
		if Depth(ix) != "" {
			t.Fatalf("classified %s", raw)
		}
	}
}
