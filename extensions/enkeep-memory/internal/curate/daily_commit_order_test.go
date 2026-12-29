package curate

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

var errCommitStageFailed = errors.New("synthetic stage1 failure")

func storeOpenForCommitTest(t *testing.T) (*store.Store, error) {
	t.Helper()
	return store.Open(t.TempDir())
}

// TestDailyS5CommitOrderAndSlimPublish verifies the post-save ordering on a
// real lazy split store: Save/stage1 finishes, ledger leases are released under
// St.Lock (refs zero), Publish runs with a slim serving projection, then the
// lock is released and the post-commit reclaim runs.
func TestDailyS5CommitOrderAndSlimPublish(t *testing.T) {
	dir := t.TempDir()
	mdl := newCkptStepModel(ckptClock())
	c := openCkptCurator(t, dir, mdl, ckptClock(), true)
	c.St.Lock()
	if _, err := c.St.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		c.St.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	c.St.Unlock()
	_ = c.St.Close()

	lazySt, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: true,
		LazyLedgers:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = lazySt.Close() })
	lazySt.Now = c.Now
	c.St = lazySt
	c.Live = &Live{}

	var events []string
	var releaseDetail string
	c.CommitPhaseObserver = func(phase, detail string) {
		events = append(events, phase)
		if phase == "release_ledgers" {
			releaseDetail = detail
		}
	}

	if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}

	index := func(want string) int {
		for i, e := range events {
			if e == want {
				return i
			}
		}
		return -1
	}
	save := index("save_done")
	release := index("release_ledgers")
	published := index("published")
	unlocked := index("unlocked")
	reclaim := index("post_commit_reclaim")
	if save < 0 || release < 0 || published < 0 || unlocked < 0 || reclaim < 0 {
		t.Fatalf("missing commit phases: %v", events)
	}
	if !(save < release && release < published && published < unlocked && unlocked < reclaim) {
		t.Fatalf("commit phase order wrong: %v", events)
	}
	if !strings.Contains(releaseDetail, "refs=0") || !strings.Contains(releaseDetail, "locked=true") {
		t.Fatalf("ledger release detail = %q, want refs=0 and lock held", releaseDetail)
	}
	for _, e := range events {
		if e == "fallback_release" {
			t.Fatal("fallback ledger release ran on the successful path")
		}
	}

	snap := c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		t.Fatal("no published snapshot")
	}
	st := snap.State
	if st.Graph != nil {
		t.Fatal("published snapshot carries full Graph")
	}
	if st.Items != nil {
		t.Fatal("published snapshot carries Items")
	}
	if !st.ProposalsSlimmed() {
		t.Fatal("published snapshot must mark ProposalsSlimmed() in lazy mode")
	}
	for _, p := range st.Proposals {
		if len(p.Change) != 0 {
			t.Fatal("published proposal summary carried the heavy change payload")
		}
	}
}

// TestTwoPhaseHookSkipsPublishOnStage1Error verifies at the commit
// primitive: a Save failure never invokes the pre-publish release hook or
// Publish, so no half-committed publish occurs.
func TestTwoPhaseHookSkipsPublishOnStage1Error(t *testing.T) {
	st, err := storeOpenForCommitTest(t)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := &Curator{St: st, Logf: func(string, ...any) {}}
	hookCalls := 0
	stageErr := errCommitStageFailed
	_, err = c.commitTwoPhaseLockedWithHook(func() error {
		return stageErr
	}, 0, func() { hookCalls++ }, false)
	if err != stageErr {
		t.Fatalf("err = %v, want stage error", err)
	}
	if hookCalls != 0 {
		t.Fatalf("release hook ran after failed stage1: %d", hookCalls)
	}
}
