package inboxview_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type propItem struct {
	ID           string     `json:"id"`
	Source       string     `json:"source"`
	Title        string     `json:"title"`
	UpdatedAt    time.Time  `json:"updated_at"`
	DoneAt       *time.Time `json:"done_at,omitempty"`
	HasConnector bool       `json:"has_connector,omitempty"`
	MergedInto   string     `json:"merged_into,omitempty"`
	FoldedNoise  bool       `json:"folded_noise,omitempty"`
	Action       bool       `json:"action,omitempty"`
	ForwardTodo  string     `json:"forward_todo,omitempty"`
	Chain        []string   `json:"chain,omitempty"`
	ChainCount   int        `json:"chain_count,omitempty"`
	Payload      string     `json:"payload,omitempty"`
}

func clonePropItem(it *propItem) propItem {
	cp := *it
	if it.DoneAt != nil {
		d := *it.DoneAt
		cp.DoneAt = &d
	}
	cp.Chain = slices.Clone(it.Chain)
	return cp
}

func leanPropItem(c *propItem) *propItem {
	trimmed, count, ok := inboxview.LeanChain(c.DoneAt != nil, c.Chain)
	if !ok {
		return nil
	}
	l := *c
	l.Chain, l.ChainCount = trimmed, count
	return &l
}

func TestRapidListMemoCurrentSingleEditAndSnapshotsStateMachine(t *testing.T) {
	var (
		singleEditHits      int
		currentListHits     int
		deltaMatches        int
		staleCommitsBlocked int
		firstSubsetReads    int
		doneCutApplied      int
		sourceCacheHits     int
	)

	rapid.Check(t, func(rt *rapid.T) {
		var memo inboxview.ListMemo[propItem]
		var snaps inboxview.Snapshots
		items := map[string]*propItem{}

		baseTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		now := baseTime
		const doneLimit = 2
		const keepDone = 30 * time.Second

		type clientView struct {
			shape  inboxview.Shape
			cursor string
			rows   map[string]string // id -> raw JSON
		}
		var savedClients []clientView
		var seq int
		nextID := func() string {
			seq++
			return fmt.Sprintf("it-%02d", seq)
		}

		// Reference ground-truth projection matching the exact list rules.
		reference := func(shape inboxview.Shape, all, lean, owner, omitFolded bool, cutoff time.Time, proj map[string]assistantwire.InboxItemProjection) ([]string, map[string]string) {
			cut := inboxview.ComputeDoneCut(items, cutoff, all, doneLimit, func(it *propItem) (string, *time.Time, bool) {
				return it.ID, it.DoneAt, it.HasConnector
			})
			var visible []*propItem
			for _, it := range items {
				if !cut.Shows(it.ID, it.MergedInto, it.DoneAt, it.HasConnector, cutoff, all) {
					continue
				}
				if omitFolded && it.FoldedNoise {
					continue
				}
				visible = append(visible, it)
			}
			slices.SortFunc(visible, func(a, b *propItem) int {
				return inboxview.CompareListRows(a.UpdatedAt, a.ID, b.UpdatedAt, b.ID)
			})
			ids := make([]string, len(visible))
			out := make(map[string]string, len(visible))
			for i, it := range visible {
				ids[i] = it.ID
				cp := clonePropItem(it)
				var raw []byte
				if lean {
					if l := leanPropItem(&cp); l != nil {
						raw, _ = json.Marshal(l)
					}
				}
				if raw == nil {
					raw, _ = json.Marshal(&cp)
				}
				if owner {
					if p, ok := proj[it.ID]; ok {
						raws := [][]byte{raw}
						inboxview.AppendProjections(raws, []string{it.ID}, map[string]assistantwire.InboxItemProjection{it.ID: p})
						raw = raws[0]
					}
				}
				out[it.ID] = string(raw)
			}
			return ids, out
		}

		// Seed 2-4 initial items so state transitions have immediate coverage.
		initialN := rapid.IntRange(2, 4).Draw(rt, "initialN")
		for range initialN {
			id := nextID()
			src := rapid.SampledFrom([]string{"mail", "lark", "github"}).Draw(rt, "initSrc")
			it := &propItem{
				ID:           id,
				Source:       src,
				Title:        "init-" + id,
				UpdatedAt:    now.Add(-time.Duration(rapid.IntRange(0, 10).Draw(rt, "initAge")) * time.Second),
				HasConnector: src == "github",
				Action:       rapid.Bool().Draw(rt, "initAction"),
				Chain:        []string{"c1", "c2", "c3"},
			}
			if rapid.Bool().Draw(rt, "initForward") {
				it.ForwardTodo = "todo-" + id
			}
			items[id] = it
		}

		// Trace-local routing for the single-edit path. It mirrors the listing
		// the memo last published and never reads the cross-check coverage counts.
		var (
			committedAll   bool
			committedLean  bool
			committedOwner bool
			committedOmit  bool
			committedIDs   []string
			committedCount int
			haveCommit     bool
			listingLive    bool
			editPending    bool
		)
		editEligible := func(id string) bool {
			it, ok := items[id]
			return ok && it.DoneAt == nil && it.Source != "larkcli" && it.Source != "larkx"
		}

		steps := rapid.IntRange(22, 40).Draw(rt, "steps")
		for range steps {
			now = now.Add(time.Duration(rapid.IntRange(0, 5).Draw(rt, "tick")) * time.Second)
			// After a targeted edit the next read must reuse the committed shape
			// so the cached single-edit branch is taken. Otherwise weight reads
			// and the state changes that reach the other coverage branches.
			recentDone := 0
			for _, it := range items {
				if it.DoneAt != nil && !it.DoneAt.Before(now.Add(-keepDone)) {
					recentDone++
				}
			}
			var ops []string
			if editPending {
				ops = []string{"read", "read", "read", "read", "read"}
			} else {
				ops = []string{"read", "read", "read", "read"}
				if listingLive && haveCommit && len(items) == committedCount {
					ops = append(ops, "mutate_one", "mutate_one", "mutate_one")
				}
				// ComputeDoneCut needs more than doneLimit done rows inside the
				// window; bias mark_done until the cutoff can fire, then keep a
				// reopen to exercise that state transition.
				if recentDone <= doneLimit {
					ops = append(ops, "mark_done", "mark_done", "mark_done", "mark_done")
				} else {
					ops = append(ops, "mark_done", "reopen")
				}
				ops = append(ops, "insert", "delete", "stale_inflight")
			}
			op := rapid.SampledFrom(ops).Draw(rt, "op")

			keys := slices.Sorted(maps.Keys(items))
			switch op {
			case "insert":
				if len(items) >= 8 {
					continue
				}
				id := nextID()
				src := rapid.SampledFrom([]string{"mail", "lark", "github", "larkcli"}).Draw(rt, "src")
				it := &propItem{
					ID:           id,
					Source:       src,
					Title:        "new-" + id,
					UpdatedAt:    now,
					HasConnector: src == "github" || src == "larkcli",
					FoldedNoise:  rapid.Bool().Draw(rt, "folded"),
					Action:       rapid.Bool().Draw(rt, "action"),
					Chain:        []string{"m1", "m2"},
				}
				if rapid.Bool().Draw(rt, "hasDone") {
					d := now.Add(-time.Duration(rapid.IntRange(0, 40).Draw(rt, "doneAgo")) * time.Second)
					it.DoneAt = &d
				}
				items[id] = it
				memo.Forget(id)
				listingLive = false

			case "mutate_one":
				if len(keys) == 0 {
					continue
				}
				candidates := keys
				if listingLive && haveCommit && len(items) == committedCount {
					var editIDs []string
					for _, id := range committedIDs {
						if editEligible(id) {
							editIDs = append(editIDs, id)
						}
					}
					if len(editIDs) > 0 {
						candidates = editIDs
					}
				}
				id := rapid.SampledFrom(candidates).Draw(rt, "mutID")
				it := items[id]
				it.Title = fmt.Sprintf("v-%d-%d", seq, now.Unix())
				it.UpdatedAt = now.Add(time.Duration(rapid.IntRange(-20, 20).Draw(rt, "dt")) * time.Second)
				if rapid.Bool().Draw(rt, "toggleFwd") {
					if it.ForwardTodo == "" {
						it.ForwardTodo = "todo-" + id
					} else {
						it.ForwardTodo = ""
					}
				}
				memo.Forget(id)
				listingLive = false
				if haveCommit && len(items) == committedCount &&
					slices.Contains(committedIDs, id) && editEligible(id) {
					editPending = true
				}

			case "mark_done":
				if len(keys) == 0 {
					continue
				}
				// Prefer non-connector rows so the done cutoff also fires for
				// the default all=false shape; still sample any row sometimes.
				var plainDone []string
				for _, k := range keys {
					if !items[k].HasConnector {
						plainDone = append(plainDone, k)
					}
				}
				id := rapid.SampledFrom(keys).Draw(rt, "doneID")
				if len(plainDone) > 0 && rapid.IntRange(0, 3).Draw(rt, "preferPlainDone") != 0 {
					id = plainDone[rapid.IntRange(0, len(plainDone)-1).Draw(rt, "plainDoneID")]
				}
				d := now
				items[id].DoneAt = &d
				memo.Forget(id)
				listingLive = false

			case "reopen":
				if len(keys) == 0 {
					continue
				}
				id := rapid.SampledFrom(keys).Draw(rt, "openID")
				items[id].DoneAt = nil
				memo.Forget(id)
				listingLive = false

			case "delete":
				if len(keys) == 0 {
					continue
				}
				id := rapid.SampledFrom(keys).Draw(rt, "delID")
				delete(items, id)
				memo.Forget(id)
				listingLive = false
				memo.Sweep(items)

			case "stale_inflight":
				if len(keys) == 0 {
					continue
				}
				id := rapid.SampledFrom(keys).Draw(rt, "staleID")
				it := items[id]
				shape := inboxview.NewShape(true, false, true, false, i18n.En)
				rStale := inboxview.StartRead(false)
				var hStale inboxview.Hints
				cutoff := now.Add(-keepDone)
				memo.LookupList(rStale, shape, len(items), cutoff, &hStale)
				memo.Forget(id)
				listingLive = false
				bStale := memo.BeginBatch(len(items), 1, false)
				rStale.Observe(it.ID, it.Source, it.DoneAt)
				memo.Reserve(bStale, it.ID, it, it.UpdatedAt, clonePropItem, nil)
				oldTitle := it.Title
				// Mutate while in-flight reader is outside the lock.
				it.Title = oldTitle + "-newer"
				memo.Forget(id)
				idsS, outS, encS, ok := bStale.Encode(true, rStale, &hStale, leanPropItem)
				if !ok {
					rt.Fatal("stale encode failed")
				}
				memo.Commit(encS, bStale.Misses(), rStale, idsS, outS, &hStale)
				// Verify stale bytes did not poison kept or Current.
				bVerify := memo.BeginBatch(len(items), 1, false)
				memo.Reserve(bVerify, it.ID, it, it.UpdatedAt, clonePropItem, nil)
				if bVerify.Misses() != 1 {
					rt.Fatalf("stale in-flight commit poisoned kept cache for %s", id)
				}
				staleCommitsBlocked++

			case "read":
				all := rapid.Bool().Draw(rt, "all")
				lean := rapid.Bool().Draw(rt, "lean")
				owner := rapid.Bool().Draw(rt, "owner")
				omitFolded := rapid.Bool().Draw(rt, "omitFolded")
				first := rapid.Bool().Draw(rt, "first") && all && !lean && !omitFolded
				if editPending && haveCommit {
					all = committedAll
					lean = committedLean
					owner = committedOwner
					omitFolded = committedOmit
					first = false
				}
				shape := inboxview.NewShape(all, lean, owner, omitFolded, i18n.En)
				cutoff := now.Add(-keepDone)

				// Check memo.Sources consistency whenever cached.
				if cachedSources, ok := memo.Sources(len(items)); ok {
					var wantSources assistantwire.InboxStoredSources
					for _, it := range items {
						inboxview.IncludeSource(&wantSources, it.Source)
					}
					if cachedSources != wantSources {
						rt.Fatalf("Sources cache drift: got %+v, want %+v", cachedSources, wantSources)
					}
					sourceCacheHits++
				}

				// Verify no stale bytes exist in ListMemo before serving.
				var verify inboxview.Verification
				memo.VerifyKept(items, func(it *propItem, raw, leanRaw []byte) {
					inboxview.VerifyListed(&verify, it.ID, raw, leanRaw, clonePropItem(it), leanPropItem)
				})
				if notes := verify.Taken(); len(notes) > 0 {
					rt.Fatalf("VerifyKept found stale memo bytes: %v", notes[0])
				}

				r := inboxview.StartRead(first)
				var hints inboxview.Hints
				var hintsPtr *inboxview.Hints
				if owner || rapid.Bool().Draw(rt, "passHints") {
					hintsPtr = &hints
				}
				raws, ids, hit := memo.LookupList(r, shape, len(items), cutoff, hintsPtr)
				if hit {
					currentListHits++
				} else {
					var cut inboxview.DoneCut
					subset := inboxview.SingleEdit(r, items, func(it *propItem) (string, bool) {
						return it.Source, it.DoneAt == nil && cut.Shows(it.ID, it.MergedInto, it.DoneAt, it.HasConnector, cutoff, all) && (!omitFolded || !it.FoldedNoise)
					}, func(it *propItem) time.Time { return it.UpdatedAt })
					if subset != nil {
						singleEditHits++
					} else {
						subset = items
						cut = inboxview.ComputeDoneCut(items, cutoff, all, doneLimit, func(it *propItem) (string, *time.Time, bool) {
							return it.ID, it.DoneAt, it.HasConnector
						})
						if !cut.IsZero() {
							doneCutApplied++
						}
					}
					visible := func(it *propItem) bool {
						return cut.Shows(it.ID, it.MergedInto, it.DoneAt, it.HasConnector, cutoff, all)
					}
					subset = inboxview.SelectInitial(r, subset, visible, func(it *propItem) (time.Time, bool) {
						return it.UpdatedAt, it.Action
					})
					batch := memo.BeginBatch(len(items), len(subset), lean)
					for _, it := range subset {
						r.Observe(it.ID, it.Source, it.DoneAt)
						if !visible(it) {
							continue
						}
						if omitFolded && it.FoldedNoise {
							continue
						}
						if owner && hintsPtr != nil && it.ForwardTodo != "" {
							hintsPtr.Capture(it.ID, inboxview.NewItem(nil, it.ForwardTodo, ""))
						}
						memo.Reserve(batch, it.ID, it, it.UpdatedAt, clonePropItem, nil)
					}
					memo.Sweep(items)
					var ok bool
					var encoded []inboxview.EncodedRow[propItem]
					ids, raws, encoded, ok = batch.Encode(true, r, hintsPtr, leanPropItem)
					if !ok {
						rt.Fatal("Encode failed")
					}
					if batch.NeedsCommit(r) {
						memo.Commit(encoded, batch.Misses(), r, ids, raws, hintsPtr)
						committedAll, committedLean, committedOwner, committedOmit = all, lean, owner, omitFolded
						committedCount = len(items)
						committedIDs = slices.Clone(ids)
						haveCommit = true
						listingLive = true
					}
				}
				editPending = false
				r.Listed()

				// Build live projections based on current ForwardTodo values.
				proj := map[string]assistantwire.InboxItemProjection{}
				if owner {
					for id, it := range items {
						if it.ForwardTodo != "" {
							proj[id] = assistantwire.InboxItemProjection{
								LinkedTasks: []assistantwire.InboxLinkedTask{{ID: assistantwire.TaskID(it.ForwardTodo), Title: assistantwire.TaskTitle("T-" + id)}},
							}
						}
					}
					r.Projected(proj, true)
				}

				// Pick a cursor (either "0" or a previously saved client cursor).
				since := "0"
				var baseClient *clientView
				if len(savedClients) > 0 && rapid.Bool().Draw(rt, "useSavedCursor") {
					idx := rapid.IntRange(0, len(savedClients)-1).Draw(rt, "clientIdx")
					since = savedClients[idx].cursor
					if savedClients[idx].shape == shape && !first {
						baseClient = &savedClients[idx]
					}
				}

				rec := httptest.NewRecorder()
				r.Answer(rec, &snaps, shape, since, ids, raws, now, json.RawMessage(`{"pending":0}`), nil)
				if rec.Code != http.StatusOK {
					rt.Fatalf("Answer status = %d", rec.Code)
				}
				var resp struct {
					Cursor  string            `json:"cursor"`
					Delta   bool              `json:"delta"`
					Partial bool              `json:"partial"`
					Items   []json.RawMessage `json:"items"`
					Removed []struct {
						ID string `json:"id"`
					} `json:"removed"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					rt.Fatalf("invalid Answer JSON: %v\n%s", err, rec.Body.String())
				}

				wantIDs, wantRows := reference(shape, all, lean, owner, omitFolded, cutoff, proj)
				if first {
					firstSubsetReads++
					if resp.Delta {
						rt.Fatalf("first-subset Answer emitted delta=true")
					}
					gotRows := map[string]string{}
					for _, raw := range resp.Items {
						var head struct {
							ID string `json:"id"`
						}
						if err := json.Unmarshal(raw, &head); err != nil {
							rt.Fatal(err)
						}
						if want, ok := wantRows[head.ID]; !ok || want != string(raw) {
							rt.Fatalf("first subset row %s mismatch:\ngot  %s\nwant %s", head.ID, raw, want)
						}
						gotRows[head.ID] = string(raw)
					}
					if !resp.Partial && !maps.Equal(gotRows, wantRows) {
						rt.Fatalf("non-partial first read missed rows: got %d, want %d", len(gotRows), len(wantRows))
					}
					if len(savedClients) < 6 {
						savedClients = append(savedClients, clientView{shape: shape, cursor: resp.Cursor, rows: gotRows})
					}
					continue
				}

				rebuilt := map[string]string{}
				if resp.Delta {
					if baseClient == nil {
						rt.Fatalf("received delta=true without matching prior client cursor %q", since)
					}
					maps.Copy(rebuilt, baseClient.rows)
					for _, rm := range resp.Removed {
						delete(rebuilt, rm.ID)
					}
					deltaMatches++
				}
				gotOrder := make([]string, 0, len(resp.Items))
				for _, raw := range resp.Items {
					var head struct {
						ID string `json:"id"`
					}
					if err := json.Unmarshal(raw, &head); err != nil {
						rt.Fatal(err)
					}
					rebuilt[head.ID] = string(raw)
					gotOrder = append(gotOrder, head.ID)
				}
				if !maps.Equal(rebuilt, wantRows) {
					rt.Fatalf("state mismatch (delta=%v, hit=%v, shape=%+v):\ngot  %v\nwant %v", resp.Delta, hit, shape, rebuilt, wantRows)
				}
				if !resp.Delta && !slices.Equal(gotOrder, wantIDs) {
					rt.Fatalf("full list order mismatch: got %v, want %v", gotOrder, wantIDs)
				}
				if len(savedClients) < 6 {
					savedClients = append(savedClients, clientView{shape: shape, cursor: resp.Cursor, rows: rebuilt})
				} else {
					savedClients[rapid.IntRange(0, len(savedClients)-1).Draw(rt, "evictClient")] = clientView{
						shape: shape, cursor: resp.Cursor, rows: rebuilt,
					}
				}
			}
		}
	})

	if singleEditHits == 0 || currentListHits == 0 || deltaMatches == 0 ||
		staleCommitsBlocked == 0 || firstSubsetReads == 0 || doneCutApplied == 0 || sourceCacheHits == 0 {
		t.Fatalf("insufficient state-machine coverage: singleEdit=%d currentHit=%d delta=%d staleBlocked=%d first=%d doneCut=%d sources=%d",
			singleEditHits, currentListHits, deltaMatches, staleCommitsBlocked, firstSubsetReads, doneCutApplied, sourceCacheHits)
	}
}

func TestRapidEntityIndexRecallAndMatchProperties(t *testing.T) {
	var (
		supersededHits   int
		wokenHits        int
		uppercaseURLHits int
		hostIsolated     int
	)

	rapid.Check(t, func(rt *rapid.T) {
		type entityRow struct {
			id      string
			kind    string
			tier    string
			open    bool
			path    []assistantwire.ExternalRef
			follow  *assistantwire.InboxFollow
			pending bool
		}

		ghPub := inboxview.GitHubRef(connector.InboxThing{URL: "https://github.com/Org/Repo/pull/19"})
		ghEnt := inboxview.GitHubRef(connector.InboxThing{URL: "https://ghe.example.org/Org/Repo/pull/19"})
		glPub := inboxview.GitLabRef(connector.InboxThing{URL: "https://gitlab.com/Group/Sub/Repo/-/merge_requests/19"})
		glPriv := inboxview.GitLabRef(connector.InboxThing{URL: "https://gitlab.example.org/Group/Sub/Repo/-/merge_requests/19"})
		glIssue := inboxview.GitLabRef(connector.InboxThing{URL: "https://gitlab.com/Group/Sub/Repo/-/issues/19"})
		targets := []assistantwire.ExternalRef{ghPub, ghEnt, glPub, glPriv, glIssue}

		followPool := []assistantwire.InboxFollowExternalRef{
			"https://github.com/org/repo/pull/19",
			"HTTPS://github.com/ORG/repo/pull/19",
			"https://ghe.example.org/org/repo/pull/19",
			"github:pr/org/repo#19",
			"github:org/repo#19",
			"https://gitlab.com/group/sub/repo/-/merge_requests/19",
			"HTTPS://gitlab.com/group/sub/repo/-/merge_requests/19/diffs",
			"https://gitlab.example.org/group/sub/repo/-/merge_requests/19",
			"gitlab:mr/group/sub/repo!19",
			"gitlab:group/sub/repo!19",
			"gitlab:group/sub/repo#19",
			"gitlab:issue/group/sub/repo#19",
		}

		n := rapid.IntRange(4, 12).Draw(rt, "rowCount")
		rows := make(map[string]*entityRow, n)
		for i := range n {
			id := fmt.Sprintf("r-%d", i)
			r := &entityRow{
				id:      id,
				kind:    rapid.SampledFrom([]string{"review_requested", "author", "mention"}).Draw(rt, fmt.Sprintf("kind%d", i)),
				tier:    rapid.SampledFrom([]string{"fyi", "action"}).Draw(rt, fmt.Sprintf("tier%d", i)),
				open:    rapid.Bool().Draw(rt, fmt.Sprintf("open%d", i)),
				pending: true,
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("hasPath%d", i)) {
				r.path = []assistantwire.ExternalRef{rapid.SampledFrom(targets).Draw(rt, fmt.Sprintf("path%d", i))}
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("hasFollow%d", i)) {
				ref := rapid.SampledFrom(followPool).Draw(rt, fmt.Sprintf("follow%d", i))
				r.follow = &assistantwire.InboxFollow{TargetKind: assistantwire.FollowTargetExternalEntity, ExternalRef: ref}
			}
			rows[id] = r
		}

		idx := inboxview.NewEntityIndex(rows, func(r *entityRow) ([]assistantwire.ExternalRef, *assistantwire.InboxFollow) {
			if !r.open {
				return nil, nil
			}
			return r.path, r.follow
		})

		planFor := func(target assistantwire.ExternalRef, subset map[string]*entityRow) inboxview.EntityReconciliationPlan {
			cands := make([]inboxview.EntityCandidate, 0, len(subset))
			for _, r := range subset {
				var fk assistantwire.InboxFollowTargetKind
				var fref string
				if r.follow != nil {
					fk, fref = r.follow.TargetKind, string(r.follow.ExternalRef)
				}
				cands = append(cands, inboxview.NewEntityCandidate(
					r.id, r.kind, r.tier, r.open, false, false, false, false,
					r.path, fk, fref, r.pending, false,
				))
			}
			return inboxview.PlanEntityStateReconciliation(nil, target, assistantwire.ExternalEntityMerged, cands)
		}

		// Verify index matches full scan before and after dynamic Note() mutation.
		for pass := range 2 {
			for _, target := range targets {
				got := planFor(target, idx.Candidates(target))
				want := planFor(target, rows)
				if !slices.Equal(got.SupersedeIDs(), want.SupersedeIDs()) || !slices.Equal(got.WakeIDs(), want.WakeIDs()) {
					rt.Fatalf("pass %d target %+v: indexed=%+v full=%+v", pass, target, got, want)
				}
				supersededHits += len(got.SupersedeIDs())
				wokenHits += len(got.WakeIDs())
			}
			// Mutate one row and notify the index.
			rows["r-0"].open = true
			rows["r-0"].follow = &assistantwire.InboxFollow{
				TargetKind:  assistantwire.FollowTargetExternalEntity,
				ExternalRef: rapid.SampledFrom(followPool).Draw(rt, "mutFollow"),
			}
			idx.Note("r-0")
		}

		// Explicit properties on uppercase schemes and host isolation.
		if inboxview.MatchesExternalEntityRef("HTTPS://github.com/org/repo/pull/19", ghPub) {
			uppercaseURLHits++
		} else {
			rt.Fatal("uppercase HTTPS GitHub URL failed to match")
		}
		if !inboxview.MatchesExternalEntityRef("github:pr/org/repo#19", ghEnt) &&
			!inboxview.MatchesExternalEntityRef("gitlab:mr/group/sub/repo!19", glPriv) &&
			!inboxview.MatchesExternalEntityRef("gitlab:group/sub/repo#19", glPub) {
			hostIsolated++
		} else {
			rt.Fatal("host or MR/Issue isolation violated")
		}
	})

	if supersededHits == 0 || wokenHits == 0 || uppercaseURLHits == 0 || hostIsolated == 0 {
		t.Fatalf("insufficient entity property coverage: superseded=%d woken=%d upperURL=%d hostIsolated=%d",
			supersededHits, wokenHits, uppercaseURLHits, hostIsolated)
	}
}

func TestRapidLineOwnerBatchStartAndOwnerDirectoryProperties(t *testing.T) {
	var (
		explicitIDHits    int
		prefixedIDIgnored int
		batchClamped      int
		aliasBlocked      int
	)

	rapid.Check(t, func(rt *rapid.T) {
		// 1. LineOwner order-independence and word-boundary safety.
		ids := []string{"m1", "m2", "m10", "m20"}
		perm := slices.Clone(ids)
		for i := len(perm) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("swap%d", i))
			perm[i], perm[j] = perm[j], perm[i]
		}
		a := rapid.SampledFrom(ids).Draw(rt, "idA")
		b := rapid.SampledFrom(ids).Draw(rt, "idB")
		prefix := rapid.SampledFrom([]string{"reply_id=", "parent_id=", "id=", ""}).Draw(rt, "prefix")
		tailExplicit := rapid.Bool().Draw(rt, "tailExplicit")

		var line string
		if tailExplicit {
			line = fmt.Sprintf("[1] user: %s%s (id=%s)", prefix, a, b)
		} else {
			line = fmt.Sprintf("[1] user: %s%s (%s)", prefix, a, b)
		}
		got1 := inboxview.LineOwner(line, ids)
		got2 := inboxview.LineOwner(line, perm)
		if got1 != got2 {
			rt.Fatalf("LineOwner order-dependent on %q: %q vs %q", line, got1, got2)
		}
		if tailExplicit {
			if got1 != b {
				rt.Fatalf("LineOwner(%q) = %q, want rightmost explicit %q", line, got1, b)
			}
			explicitIDHits++
			if strings.HasSuffix(prefix, "_id=") && a != b {
				prefixedIDIgnored++
			}
		}

		// 2. LarkBatchStart bounds & overflow safety.
		before := rapid.Int64Range(-1000, 1000).Draw(rt, "before")
		delta := rapid.Int64Range(1, 500).Draw(rt, "delta")
		last := before + delta
		n := rapid.SampledFrom([]int{-10, 0, 1, 2, 5, 100, math.MaxInt}).Draw(rt, "batchN")
		gotStr := inboxview.LarkBatchStart("", strconv.FormatInt(last, 10), strconv.FormatInt(before, 10), n, false)
		gotVal, err := strconv.ParseInt(gotStr, 10, 64)
		if err != nil {
			rt.Fatalf("LarkBatchStart returned non-int %q: %v", gotStr, err)
		}
		if gotVal <= before || gotVal > last {
			rt.Fatalf("LarkBatchStart(%d, %d, n=%d) = %d out of (%d, %d]", last, before, n, gotVal, before, last)
		}
		if n <= 0 || int64(n) >= delta {
			batchClamped++
		}

		// 3. OwnerDirectory half-pair invariant and sameMachine alias blocking.
		sameMachine := func(x, y string) bool {
			norm := func(s string) string {
				if s == "m-alias" {
					return "m-canon"
				}
				return s
			}
			return norm(x) == norm(y)
		}
		mainM := wireids.MachineID(rapid.SampledFrom([]string{"", "   ", "m-main"}).Draw(rt, "mainM"))
		mainS := wireids.SessionID(rapid.SampledFrom([]string{"", "   ", "s-main"}).Draw(rt, "mainS"))
		// Bias coordinated lane/agent pairs toward the alias-deleted session so
		// the blocking branch is sampled under short runs; the random scenario
		// still covers every other combination.
		aliasScenario := rapid.SampledFrom([]string{
			"lane-block", "lane-block", "agent-block", "agent-block", "random", "random",
		}).Draw(rt, "aliasScenario")
		var laneM, laneS string
		var agentM wireids.MachineID
		var agentS wireids.SessionID
		switch aliasScenario {
		case "lane-block":
			laneM, laneS = "m-canon", "s-del"
			agentM = wireids.MachineID(rapid.SampledFrom([]string{"", "   ", "m-canon"}).Draw(rt, "agentM"))
			agentS = wireids.SessionID(rapid.SampledFrom([]string{"", "   ", "s-del", "s-ag"}).Draw(rt, "agentS"))
		case "agent-block":
			agentM, agentS = "m-canon", "s-del"
			laneM = rapid.SampledFrom([]string{"", "   ", "m-canon", "m-other"}).Draw(rt, "laneM")
			laneS = rapid.SampledFrom([]string{"", "   ", "s-lane", "s-del"}).Draw(rt, "laneS")
		default:
			laneM = rapid.SampledFrom([]string{"", "   ", "m-canon", "m-other"}).Draw(rt, "laneM")
			laneS = rapid.SampledFrom([]string{"", "   ", "s-lane", "s-del"}).Draw(rt, "laneS")
			agentM = wireids.MachineID(rapid.SampledFrom([]string{"", "   ", "m-canon"}).Draw(rt, "agentM"))
			agentS = wireids.SessionID(rapid.SampledFrom([]string{"", "   ", "s-del", "s-ag"}).Draw(rt, "agentS"))
		}

		dir := inboxview.PopulateOwnerDirectory(
			"Main", mainM, "m-canon", mainS,
			nil,
			[][2]string{{"s-del", "m-alias"}},
			sameMachine,
			nil, nil,
		)
		_, outM, outS := dir.Resolve(
			inboxview.NewTaskOwnerHints("", "", "", agentM, agentS),
			db.TaskWorkspaceProgressRow{LaneMachineID: laneM, LaneSessionID: laneS},
		)
		if (outM == "") != (outS == "") {
			rt.Fatalf("OwnerDirectory.Resolve emitted half-pair: (%q, %q)", outM, outS)
		}
		if strings.TrimSpace(string(outM)) != string(outM) || strings.TrimSpace(string(outS)) != string(outS) {
			rt.Fatalf("OwnerDirectory.Resolve emitted untrimmed IDs: (%q, %q)", outM, outS)
		}
		if outS == "s-del" && sameMachine(string(outM), "m-alias") {
			rt.Fatalf("OwnerDirectory.Resolve routed to alias-deleted session: (%q, %q)", outM, outS)
		}
		if (laneM == "m-canon" && laneS == "s-del") || (agentM == "m-canon" && agentS == "s-del") {
			aliasBlocked++
		}
	})

	if explicitIDHits == 0 || prefixedIDIgnored == 0 || batchClamped == 0 || aliasBlocked == 0 {
		t.Fatalf("insufficient property coverage: explicit=%d prefixedIgnored=%d batchClamped=%d aliasBlocked=%d",
			explicitIDHits, prefixedIDIgnored, batchClamped, aliasBlocked)
	}
}
