package knowledge

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"pgregory.net/rapid"
)

func TestHistoryHandoffNeedsOwner(t *testing.T) {
	h, a, r := historyImport(t)
	ctx := t.Context()
	p, _, _ := a.LoadPlan(r.Source)
	approved := p.ApprovedAt()
	if err := a.WriteStop(assistantwire.KBHistoryStop{Code: "asked"}); err != nil {
		t.Fatal(err)
	}
	check := func(account string, media bool, confirm *time.Time, want bool) {
		t.Helper()
		ok, err := a.Handoff(ctx, r.Source, account, media, confirm, a.HistoryRevision())
		if ok != want || want && err != nil {
			t.Fatalf("handoff %t, error %v", ok, err)
		}
	}
	check("owner", false, nil, false)
	check("", false, approved, false)
	stale := approved.Add(time.Second)
	check("owner", false, &stale, false)
	check("owner", false, approved, true)
	check("owner", false, nil, true)
	check("other", false, approved, false)
	check("owner", true, nil, false)
	if _, stopped := a.ReadStop(); !stopped {
		t.Fatal("handoff cleared stop")
	}
	p, _, _ = a.LoadPlan(r.Source)
	if !approved.Equal(*p.ApprovedAt()) {
		t.Fatal("original approval changed")
	}
	if err := a.RemoveStop(); err != nil {
		t.Fatal(err)
	}
	h.s.ForgetSelection()
	st := h.s.host.Store().(*kbStore)
	st.mu.Lock()
	st.down = true
	st.mu.Unlock()
	check("owner", false, nil, false)
	if _, ok, _ := h.e.Store.HistoryState(kb.ChatID(r.Source, r.Chat.ID)); ok {
		t.Fatal("confirmation moved progress")
	}
}

func TestHistoryDelegationScope(t *testing.T) {
	_, a, r := historyImport(t)
	ctx := t.Context()
	p, _, err := a.LoadPlan(r.Source)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Handoff(ctx, r.Source, "owner", false, p.ApprovedAt(), a.HistoryRevision()); !ok || err != nil {
		t.Fatal(err)
	}
	rapid.Check(t, func(rt *rapid.T) {
		account := rapid.SampledFrom([]string{"owner", "other", ""}).Draw(rt, "account")
		media := rapid.Bool().Draw(rt, "media")
		ok, _ := a.Handoff(ctx, r.Source, account, media, nil, 0)
		if ok != (account == "owner" && !media) {
			rt.Fatal("delegation widened or disappeared")
		}
	})
}
