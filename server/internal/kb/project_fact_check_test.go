package kb

import (
	"testing"
	"time"
)

func TestProjectFactReplacementRequiresLiveRevision(t *testing.T) {
	e := testEngine(t, &scriptModel{})
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	putMemoryProject(t, e, "orchard")
	if err := s.PutSummary(KindProject, "orchard", "Current field map"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	in := NewAcceptedProjectMemoryInput("plan", "", at, "done", nil, nil)
	in.AddDecision("Water supply", "Use drip lines", "Reduce loss")
	if err := e.SettleAcceptedProjectMemory("orchard", in); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ProjectFactCheck("orchard")("Use drip lines"); ok {
		t.Fatal("unpublished decision authorized by summary")
	}
	if err := s.PublishAcceptedDecisions("orchard", in); err != nil {
		t.Fatal(err)
	}
	d, _ := e.ProjectMemoryForDispatch("orchard", 0, 1, 0)
	if len(d.Decisions) != 1 {
		t.Fatal("missing decision")
	}
	if stamp, ok := s.ProjectFactCheck("orchard")("Use drip lines"); !ok || stamp.UTC().Format(time.RFC3339Nano) != d.Decisions[0].RecordedAt {
		t.Fatal("missing publication time", stamp)
	}
	if err := e.AppendProjectMemory("orchard", ProjectMemoryRecord{Type: ProjectMemoryDecision, Verification: ProjectMemoryAccepted, ID: "replacement", RecordedAt: at.Add(time.Hour).Format(time.RFC3339), Decision: "Use pump", SupersedesID: d.Decisions[0].ID}); err != nil {
		t.Fatal(err)
	}
	check := s.ProjectFactCheck("orchard")
	for _, text := range []string{"Use drip lines", "Water supply Use drip lines Reduce loss", "Old unverified paraphrase", "Use pump"} {
		if _, ok := check(text); ok {
			t.Errorf("unverified evidence %q", text)
		}
	}
	if _, ok := check("Current field map"); !ok {
		t.Fatal("independent summary lost")
	}
}

func TestProjectFactCheckMultipleHistoricalLogs(t *testing.T) {
	e := testEngine(t, &scriptModel{})
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	putMemoryProject(t, e, "orchard")
	if err := e.AppendProjectMemory("orchard", ProjectMemoryRecord{ID: "old", Type: ProjectMemoryDecision, Decision: "Old pump", Verification: ProjectMemoryAccepted}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("orchard", "old", "obsolete", ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	add := func(body string) {
		t.Helper()
		if _, err := e.ApplyUserWithRetain(KindProject, "orchard", UserUpdate{Update: Update{Log: body}}); err != nil {
			t.Fatal(err)
		}
	}
	add("First inspection")
	add("Second inspection")
	check := s.ProjectFactCheck("orchard")
	add("Later inspection")
	for _, body := range []string{"FIRST inspection", "Second inspection"} {
		if stamp, ok := check(body); !ok || stamp.IsZero() {
			t.Errorf("missing published log %s", body)
		}
	}
	for _, body := range []string{"Later inspection", "Old pump", "Unknown entry"} {
		if _, ok := check(body); ok {
			t.Errorf("unexpected snapshot match %s", body)
		}
	}
	if _, ok := s.ProjectFactCheck("orchard")("Later inspection"); !ok {
		t.Fatal("new snapshot lost log")
	}
}
