package sessionlist

// Property tests for the session list transport index: row ordering
// determinism, cursor monotonicity and pagination consistency, delta
// idempotence, and the absence of duplicate or phantom rows. Pure in-memory,
// fixed clock, no goroutines or IO.

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type rapidRow struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Seq   int    `json:"seq"`
}

type rapidItemSpec struct {
	id, machine, project, group, state, source, provider, pane, search, title string
	seq                                                                       int
	updated                                                                   time.Time
}

var rapidBaseTime = time.Unix(1_700_000_000, 0).UTC()

func (s rapidItemSpec) item() Item {
	return Item{
		ID: s.id, Machine: s.machine, Project: s.project, Group: s.group, State: s.state,
		Source: s.source, Provider: s.provider, PaneSource: s.pane, UpdatedAt: s.updated,
		SearchText: s.search,
		Full:       rapidRow{ID: s.id, Title: s.title, Seq: s.seq},
		Summary:    rapidRow{ID: s.id, Title: "summary-" + s.title, Seq: s.seq},
	}
}

func rapidSpecEqual(a, b rapidItemSpec) bool {
	return a.id == b.id && a.machine == b.machine && a.project == b.project && a.group == b.group &&
		a.state == b.state && a.source == b.source && a.provider == b.provider && a.pane == b.pane &&
		a.search == b.search && a.title == b.title && a.seq == b.seq && a.updated.Equal(b.updated)
}

func rapidDrawSpec(t *rapid.T, tag, id, source string, seq int) rapidItemSpec {
	return rapidItemSpec{
		id: id, machine: rapid.SampledFrom([]string{"m-a", "m-b"}).Draw(t, tag+"_machine"),
		project:  rapid.SampledFrom([]string{"p-a", "p-b"}).Draw(t, tag+"_project"),
		group:    rapid.SampledFrom([]string{"g-a", "g-b"}).Draw(t, tag+"_group"),
		state:    rapid.SampledFrom([]string{"working", "idle", "needs_you", "unread"}).Draw(t, tag+"_state"),
		source:   source,
		provider: rapid.SampledFrom([]string{"prov-a", "prov-b"}).Draw(t, tag+"_provider"),
		pane:     rapid.SampledFrom([]string{"", "terminal", "desktop"}).Draw(t, tag+"_pane"),
		search:   fmt.Sprintf("title %s %d", id, seq),
		title:    fmt.Sprintf("title %s %d", id, seq),
		seq:      seq,
		updated:  rapidBaseTime.Add(time.Duration(rapid.IntRange(0, 30).Draw(t, tag+"_updated")) * time.Second),
	}
}

func rapidPageRows(rt *rapid.T, page Page) []rapidRow {
	rt.Helper()
	rows := make([]rapidRow, 0, len(page.Sessions))
	for _, v := range page.Sessions {
		row, ok := v.(rapidRow)
		if !ok {
			rt.Fatalf("session payload type = %T, want rapidRow", v)
		}
		rows = append(rows, row)
	}
	return rows
}

func rapidPageIDs(rt *rapid.T, page Page) []string {
	rt.Helper()
	rows := rapidPageRows(rt, page)
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

func rapidRequireCode(rt *rapid.T, err error, code string) {
	rt.Helper()
	var typed *Error
	if !errors.As(err, &typed) || typed.Code != code {
		rt.Fatalf("error = %v, want typed code %q", err, code)
	}
}

func rapidRevisionCounter(rt *rapid.T, token string) uint64 {
	rt.Helper()
	_, n, err := parseRevision(token)
	if err != nil {
		rt.Fatalf("malformed revision token %q: %v", token, err)
	}
	return n
}

func rapidSortedEvents(specs map[string]rapidItemSpec) []rapidItemSpec {
	out := make([]rapidItemSpec, 0, len(specs))
	for _, spec := range specs {
		out = append(out, spec)
	}
	slices.SortFunc(out, func(a, b rapidItemSpec) int {
		if a.updated.Equal(b.updated) {
			return strings.Compare(a.id, b.id)
		}
		if a.updated.After(b.updated) {
			return -1
		}
		return 1
	})
	return out
}

// sortEvents is a deterministic total order: updated descending, then id
// ascending. Sorting is independent of input order and idempotent.
func TestRapidSortEventsTotalOrderDeterministic(t *testing.T) {
	pool := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, len(pool)).Draw(rt, "n")
		ids := make([]string, 0, n)
		for len(ids) < n {
			id := rapid.SampledFrom(pool).Draw(rt, "id")
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		events := make([]event, len(ids))
		for i, id := range ids {
			events[i] = event{
				id:      id,
				updated: rapidBaseTime.Add(time.Duration(rapid.IntRange(0, 3).Draw(rt, "second")) * time.Second),
			}
		}
		sorted := slices.Clone(events)
		sortEvents(sorted, false)
		if len(sorted) != len(events) {
			rt.Fatalf("sort changed event count: %d -> %d", len(events), len(sorted))
		}
		for i := 1; i < len(sorted); i++ {
			prev, cur := sorted[i-1], sorted[i]
			if prev.updated.Before(cur.updated) || prev.updated.Equal(cur.updated) && prev.id >= cur.id {
				rt.Fatalf("order violated at %d: %q@%v then %q@%v", i-1, prev.id, prev.updated, cur.id, cur.updated)
			}
		}
		// Every input event appears exactly once.
		seen := map[string]bool{}
		for _, e := range sorted {
			if seen[e.id] {
				rt.Fatalf("duplicate event id %q after sort", e.id)
			}
			seen[e.id] = true
		}
		for _, e := range events {
			if !seen[e.id] {
				rt.Fatalf("event %q dropped by sort", e.id)
			}
		}
		// Idempotent.
		resorted := slices.Clone(sorted)
		sortEvents(resorted, false)
		if !reflect.DeepEqual(resorted, sorted) {
			rt.Fatal("sortEvents is not idempotent")
		}
		// A random permutation produces the same total order.
		shuffled := slices.Clone(events)
		for i := len(shuffled) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "swap")
			shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
		}
		sortEvents(shuffled, false)
		if !reflect.DeepEqual(shuffled, sorted) {
			rt.Fatalf("sort depends on input order: %v vs %v", shuffled, sorted)
		}
	})
}

// DeltaMessage, SessionsMessage and RowMachineID emit well-formed frames that
// preserve machine, upserts, removals and order.
func TestRapidRowMachineAndDeltaFrames(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		machine := rapid.SampledFrom([]string{"", "m1", "mac-2", "host\"quoted", "主机"}).Draw(rt, "machine")
		upsertN := rapid.IntRange(0, 5).Draw(rt, "upserts")
		rows := make([]json.RawMessage, upsertN)
		wantRows := make([]rapidRow, upsertN)
		for i := range rows {
			row := rapidRow{ID: fmt.Sprintf("r-%d", i), Title: rapid.SampledFrom([]string{"", "hello", "你好"}).Draw(rt, "title"), Seq: rapid.IntRange(0, 9).Draw(rt, "seq")}
			raw, err := json.Marshal(row)
			if err != nil {
				rt.Fatalf("marshal row: %v", err)
			}
			rows[i], wantRows[i] = raw, row
		}
		removePool := []string{"a", "b", "c", "r-0", "r-1", "x\"y", "清除"}
		removeN := rapid.IntRange(0, 4).Draw(rt, "removes")
		remove := make([]string, 0, removeN)
		for len(remove) < removeN {
			candidate := rapid.SampledFrom(removePool).Draw(rt, "remove")
			if !slices.Contains(remove, candidate) {
				remove = append(remove, candidate)
			}
		}
		frame := DeltaMessage(machine, rows, remove)
		var delta struct {
			MachineID string            `json:"machine_id"`
			Remove    []string          `json:"remove"`
			Type      string            `json:"type"`
			Upsert    []json.RawMessage `json:"upsert"`
		}
		if err := json.Unmarshal(frame, &delta); err != nil {
			rt.Fatalf("DeltaMessage emitted invalid JSON: %v (%s)", err, frame)
		}
		if delta.Type != "sessions_delta" || delta.MachineID != machine {
			rt.Fatalf("delta header = type %q machine %q, want sessions_delta and %q", delta.Type, delta.MachineID, machine)
		}
		if !slices.Equal(delta.Remove, remove) {
			rt.Fatalf("delta removes = %v, want %v", delta.Remove, remove)
		}
		if len(delta.Upsert) != len(wantRows) {
			rt.Fatalf("delta upserts = %d, want %d", len(delta.Upsert), len(wantRows))
		}
		for i, raw := range delta.Upsert {
			var got rapidRow
			if err := json.Unmarshal(raw, &got); err != nil || got != wantRows[i] {
				rt.Fatalf("delta upsert %d = %s", i, raw)
			}
		}

		sessionN := rapid.IntRange(0, 5).Draw(rt, "sessions")
		sessionRows := make([]rapidRow, sessionN)
		encoded := make([][]byte, sessionN)
		for i := range sessionRows {
			sessionRows[i] = rapidRow{ID: fmt.Sprintf("s-%d", i), Title: "t", Seq: i}
			encoded[i], _ = json.Marshal(sessionRows[i])
		}
		frame = SessionsMessage(machine, sessionN, func(i int) []byte { return encoded[i] })
		var sessions struct {
			MachineID string            `json:"machine_id"`
			Sessions  []json.RawMessage `json:"sessions"`
			Type      string            `json:"type"`
		}
		if err := json.Unmarshal(frame, &sessions); err != nil {
			rt.Fatalf("SessionsMessage emitted invalid JSON: %v (%s)", err, frame)
		}
		if sessions.Type != "sessions" || sessions.MachineID != machine || len(sessions.Sessions) != sessionN {
			rt.Fatalf("sessions header = %+v", sessions)
		}
		for i, raw := range sessions.Sessions {
			var got rapidRow
			if err := json.Unmarshal(raw, &got); err != nil || got != sessionRows[i] {
				rt.Fatalf("sessions row %d = %s", i, raw)
			}
		}

		// RowMachineID agrees across map, raw JSON, bytes and a struct value.
		mid := rapid.SampledFrom([]string{"", "m1", "mac-2"}).Draw(rt, "mid")
		row := map[string]any{"machine_id": mid, "id": "s-1"}
		raw, _ := json.Marshal(row)
		values := []any{
			row, json.RawMessage(raw), raw,
			struct {
				MachineID string `json:"machine_id"`
				ID        string `json:"id"`
			}{MachineID: mid, ID: "s-1"},
		}
		for _, v := range values {
			got, ok := RowMachineID(v)
			if !ok || got != mid {
				rt.Fatalf("RowMachineID(%#v) = (%q, %v), want (%q, true)", v, got, ok, mid)
			}
		}
		for _, bad := range []any{json.RawMessage("{bad"), []byte("[1,2]"), make(chan int)} {
			if got, ok := RowMachineID(bad); ok || got != "" {
				rt.Fatalf("RowMachineID(%#v) = (%q, %v), want (\"\", false)", bad, got, ok)
			}
		}
	})
}

// Full list ordering is deterministic; pagination through cursors yields the
// same rows in the same order, offsets strictly increase, cursors are bound to
// their query and integrity-protected, and continuations are frozen against
// later index updates.
func TestRapidCursorPaginationOrderingAndFrozenSnapshot(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 35).Draw(rt, "n")
		specs := make([]rapidItemSpec, n)
		for i := range specs {
			specs[i] = rapidDrawSpec(rt, "spec", fmt.Sprintf("s-%02d", i), "batch", i)
		}
		items := make([]Item, n)
		for i, spec := range specs {
			items[i] = spec.item()
		}
		// Feed the batch in a random permutation: ordering must not depend on it.
		for i := len(items) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "swap")
			items[i], items[j] = items[j], items[i]
		}
		stateFilter := rapid.SampledFrom([]string{"", "working", "idle", "needs_you", "unread"}).Draw(rt, "state_filter")
		machineFilter := rapid.SampledFrom([]string{"", "m-a", "m-b", "m-z"}).Draw(rt, "machine_filter")
		matches := func(spec rapidItemSpec) bool {
			return (stateFilter == "" || spec.state == stateFilter) && (machineFilter == "" || spec.machine == machineFilter)
		}
		expectedSpecs := make([]rapidItemSpec, 0, n)
		for _, spec := range specs {
			if matches(spec) {
				expectedSpecs = append(expectedSpecs, spec)
			}
		}
		slices.SortFunc(expectedSpecs, func(a, b rapidItemSpec) int {
			if a.updated.Equal(b.updated) {
				return strings.Compare(a.id, b.id)
			}
			if a.updated.After(b.updated) {
				return -1
			}
			return 1
		})
		expectedIDs := make([]string, len(expectedSpecs))
		for i, spec := range expectedSpecs {
			expectedIDs[i] = spec.id
		}

		now := rapidBaseTime.Add(time.Hour)
		var idx Index
		idx.now = func() time.Time { return now }
		idx.Replace("batch", items)

		filter := Options{State: stateFilter, Machine: machineFilter}
		full, err := idx.Query(Options{Limit: 200, State: stateFilter, Machine: machineFilter})
		if err != nil {
			rt.Fatalf("full query error = %v", err)
		}
		if got := rapidPageIDs(rt, full); !slices.Equal(got, expectedIDs) {
			rt.Fatalf("full order = %v, want %v", got, expectedIDs)
		}
		if full.Total != len(expectedIDs) || full.HasMore || full.NextCursor != "" || len(full.Remove) != 0 ||
			len(full.Added) != 0 || full.Revision != idx.Revision() {
			rt.Fatalf("full page metadata = %+v", full)
		}
		for i, row := range rapidPageRows(rt, full) {
			want := expectedSpecs[i].item().Full.(rapidRow)
			if row != want {
				rt.Fatalf("full row %d = %+v, want %+v", i, row, want)
			}
		}
		counts, err := idx.Counts(filter)
		if err != nil || counts.Total != len(expectedIDs) || counts.Revision != full.Revision {
			rt.Fatalf("counts = %+v, %v", counts, err)
		}

		limit := rapid.IntRange(1, 7).Draw(rt, "limit")
		opts := Options{Limit: limit, State: stateFilter, Machine: machineFilter}
		page, err := idx.Query(opts)
		if err != nil {
			rt.Fatalf("first page error = %v", err)
		}
		var gotIDs []string
		prevOffset := 0
		firstCursor := ""
		pages := 0
		frozenMutation := false
		for {
			pages++
			if pages > 100 {
				rt.Fatal("pagination did not terminate")
			}
			if page.Revision != full.Revision || page.Total != full.Total {
				rt.Fatalf("page metadata drifted: revision %q total %d, want %q/%d", page.Revision, page.Total, full.Revision, full.Total)
			}
			if len(page.Remove) != 0 || len(page.Added) != 0 {
				rt.Fatalf("full pagination emitted remove/added: %v/%v", page.Remove, page.Added)
			}
			if page.HasMore != (page.NextCursor != "") {
				rt.Fatalf("has_more=%v with cursor %q", page.HasMore, page.NextCursor)
			}
			if len(page.Sessions) > limit {
				rt.Fatalf("page size %d exceeds limit %d", len(page.Sessions), limit)
			}
			ids := rapidPageIDs(rt, page)
			if len(gotIDs)+len(ids) <= len(expectedIDs) && !slices.Equal(ids, expectedIDs[len(gotIDs):len(gotIDs)+len(ids)]) {
				rt.Fatalf("page %d rows = %v, want next slice of %v", pages, ids, expectedIDs)
			}
			gotIDs = append(gotIDs, ids...)
			if !page.HasMore {
				break
			}
			parts, err := parseCursor(page.NextCursor)
			if err != nil {
				rt.Fatalf("next cursor malformed: %v", err)
			}
			if parts.offset <= prevOffset {
				rt.Fatalf("cursor offset did not advance: %d -> %d", prevOffset, parts.offset)
			}
			if parts.offset != len(gotIDs) {
				rt.Fatalf("cursor offset = %d, consumed %d rows", parts.offset, len(gotIDs))
			}
			prevOffset = parts.offset
			if firstCursor == "" {
				firstCursor = page.NextCursor
			}
			// Re-querying the same cursor is deterministic.
			repeatOpts := opts
			repeatOpts.Cursor = page.NextCursor
			repeatA, errA := idx.Query(repeatOpts)
			repeatB, errB := idx.Query(repeatOpts)
			if errA != nil || errB != nil || !reflect.DeepEqual(repeatA, repeatB) {
				rt.Fatalf("cursor continuation is not deterministic: %v %v", errA, errB)
			}
			// Freeze test: mutate the live index after the first page; the
			// continuation must keep serving the original snapshot.
			if pages == 1 && !frozenMutation {
				frozenMutation = true
				mutated := make([]Item, 0, len(specs)+1)
				for i, spec := range specs {
					changed := spec
					changed.title = "mutated " + spec.title
					changed.updated = rapidBaseTime.Add(time.Duration(1000+i) * time.Second)
					mutated = append(mutated, changed.item())
				}
				newState := stateFilter
				if newState == "" {
					newState = "working"
				}
				newMachine := machineFilter
				if newMachine == "" || newMachine == "m-z" {
					newMachine = "m-a"
				}
				mutated = append(mutated, rapidItemSpec{
					id: "new-0", machine: newMachine, state: newState, source: "batch", updated: rapidBaseTime.Add(time.Hour),
					title: "newest", seq: 999,
				}.item())
				idx.Replace("batch", mutated)
				if idx.Revision() == full.Revision {
					rt.Fatal("mutated batch did not advance the live revision")
				}
			}
			opts.Cursor = page.NextCursor
			page, err = idx.Query(opts)
			if err != nil {
				rt.Fatalf("continuation error = %v", err)
			}
		}
		if !slices.Equal(gotIDs, expectedIDs) {
			rt.Fatalf("paginated rows = %v, want %v", gotIDs, expectedIDs)
		}
		for i := 1; i < len(gotIDs); i++ {
			if gotIDs[i] == gotIDs[i-1] {
				rt.Fatalf("duplicate row %q across pages", gotIDs[i])
			}
		}
		if frozenMutation {
			fresh, err := idx.Query(Options{Limit: 200, State: stateFilter, Machine: machineFilter})
			if err != nil {
				rt.Fatalf("fresh query after mutation error = %v", err)
			}
			if fresh.Revision == full.Revision {
				rt.Fatal("fresh query kept the old revision after mutation")
			}
			freshIDs := rapidPageIDs(rt, fresh)
			if len(freshIDs) == 0 || freshIDs[0] != "new-0" {
				rt.Fatalf("mutated fresh order = %v, want new-0 first", freshIDs)
			}
		}

		// A tampered, mismatched or expired cursor fails closed; limit is not
		// bound to the cursor.
		var tamper Index
		tamper.now = func() time.Time { return now }
		specA := rapidDrawSpec(rt, "tamper_a", "t-0", "b", 0)
		specA.updated = rapidBaseTime
		specB := rapidDrawSpec(rt, "tamper_b", "t-1", "b", 1)
		specB.updated = rapidBaseTime.Add(-time.Second)
		tamper.Replace("b", []Item{specA.item(), specB.item()})
		first, err := tamper.Query(Options{Limit: 1})
		if err != nil || !first.HasMore || first.NextCursor == "" {
			rt.Fatalf("tamper fixture first page = (%+v, %v)", first, err)
		}
		last := first.NextCursor[len(first.NextCursor)-1]
		flipped := byte('A')
		if last == 'A' {
			flipped = 'B'
		}
		tamperedCursor := first.NextCursor[:len(first.NextCursor)-1] + string(flipped)
		if _, err := tamper.Query(Options{Limit: 1, Cursor: tamperedCursor}); err == nil {
			rt.Fatal("tampered cursor was accepted")
		} else {
			rapidRequireCode(rt, err, "invalid_query")
		}
		if _, err := tamper.Query(Options{Limit: 1, Cursor: first.NextCursor, State: "working"}); err == nil {
			rt.Fatal("cursor reused with a different filter was accepted")
		} else {
			rapidRequireCode(rt, err, "invalid_query")
		}
		if _, err := tamper.Query(Options{Limit: 1, Cursor: "c1.bad"}); err == nil {
			rt.Fatal("malformed cursor was accepted")
		} else {
			rapidRequireCode(rt, err, "invalid_query")
		}
		// limit is not part of the binding: a different page size slices the
		// same frozen snapshot.
		rest, err := tamper.Query(Options{Limit: 5, Cursor: first.NextCursor})
		if err != nil || len(rest.Sessions) != 1 || rest.HasMore {
			rt.Fatalf("limit rebind rest = (%+v, %v)", rest, err)
		}
		tamper.EndCursors()
		if _, err := tamper.Query(Options{Limit: 1, Cursor: first.NextCursor}); err == nil {
			rt.Fatal("ended cursor was accepted")
		} else {
			rapidRequireCode(rt, err, "cursor_expired")
		}
		if firstCursor != "" {
			// The main index' frozen cursor survived the batch mutation above.
			if _, err := idx.Query(Options{Limit: limit, State: stateFilter, Machine: machineFilter, Cursor: firstCursor}); err != nil {
				rt.Fatalf("frozen cursor failed after mutation: %v", err)
			}
		}
	})
}

// Delta queries are idempotent, collapse to one event per row, never emit
// duplicate or phantom rows, and match the exact set of changed rows between
// the baseline and the current index; Changed reports exactly those ids.
func TestRapidDeltaIdempotenceNoPhantomAndChanged(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := rapidBaseTime.Add(time.Hour)
		var idx Index
		idx.now = func() time.Time { return now }
		sources := map[string]map[string]rapidItemSpec{}
		nextID := 0
		newSpec := func(tag, source string) rapidItemSpec {
			id := fmt.Sprintf("new-%03d", nextID)
			nextID++
			return rapidDrawSpec(rt, tag, id, source, nextID)
		}
		installSource := func(source string, specs []rapidItemSpec) {
			byID := map[string]rapidItemSpec{}
			items := make([]Item, 0, len(specs))
			for _, spec := range specs {
				byID[spec.id] = spec
				items = append(items, spec.item())
			}
			if len(byID) > 0 {
				sources[source] = byID
				idx.Replace(source, items)
			}
		}
		flat := func() map[string]rapidItemSpec {
			out := map[string]rapidItemSpec{}
			for _, byID := range sources {
				for id, spec := range byID {
					out[id] = spec
				}
			}
			return out
		}
		sourceIDs := func(source string) []string {
			ids := make([]string, 0, len(sources[source]))
			for id := range sources[source] {
				ids = append(ids, id)
			}
			slices.Sort(ids)
			return ids
		}
		replaceSource := func(source string, next map[string]rapidItemSpec) {
			if len(next) == 0 {
				delete(sources, source)
				idx.RemoveSource(source)
				return
			}
			sources[source] = next
			ids := make([]string, 0, len(next))
			for id := range next {
				ids = append(ids, id)
			}
			slices.Sort(ids)
			items := make([]Item, 0, len(ids))
			for _, id := range ids {
				items = append(items, next[id].item())
			}
			idx.Replace(source, items)
		}
		diffIDs := func(before, after map[string]rapidItemSpec) []string {
			var ids []string
			for id, a := range after {
				b, ok := before[id]
				if !ok || !rapidSpecEqual(a, b) {
					ids = append(ids, id)
				}
			}
			for id := range before {
				if _, ok := after[id]; !ok {
					ids = append(ids, id)
				}
			}
			slices.Sort(ids)
			return ids
		}

		// Initial batches in two sources.
		for _, source := range []string{"b1", "b2"} {
			count := rapid.IntRange(0, 8).Draw(rt, "initial_count")
			specs := make([]rapidItemSpec, count)
			for i := range specs {
				id := fmt.Sprintf("init-%s-%02d", source, i)
				specs[i] = rapidDrawSpec(rt, "initial", id, source, i)
			}
			installSource(source, specs)
		}
		baselineModel := flat()
		baselineRev := idx.Revision()
		revTokens := []string{baselineRev}
		var changedSets [][]string

		for step := 0; step < rapid.IntRange(1, 5).Draw(rt, "steps"); step++ {
			source := rapid.SampledFrom([]string{"b1", "b2", "b3"}).Draw(rt, "source")
			before := flat()
			beforeRev := idx.Revision()
			switch rapid.SampledFrom([]string{"replace", "replace", "add", "remove", "remove_unknown"}).Draw(rt, "op") {
			case "replace":
				next := map[string]rapidItemSpec{}
				for _, id := range sourceIDs(source) {
					spec := sources[source][id]
					switch rapid.SampledFrom([]string{"keep", "change", "remove"}).Draw(rt, "keep") {
					case "keep":
						next[id] = spec
					case "change":
						next[id] = rapidDrawSpec(rt, "changed", id, source, spec.seq+1)
					}
				}
				for range rapid.IntRange(0, 2).Draw(rt, "adds") {
					spec := newSpec("added", source)
					next[spec.id] = spec
				}
				replaceSource(source, next)
			case "add":
				next := map[string]rapidItemSpec{}
				for id, spec := range sources[source] {
					next[id] = spec
				}
				for range rapid.IntRange(0, 2).Draw(rt, "adds") {
					spec := newSpec("added", source)
					next[spec.id] = spec
				}
				replaceSource(source, next)
			case "remove":
				replaceSource(source, nil)
			default:
				idx.RemoveSource("unknown-source")
			}
			after := flat()
			changed := diffIDs(before, after)
			afterRev := idx.Revision()
			if len(changed) == 0 {
				if afterRev != beforeRev {
					rt.Fatalf("step %d: no-op revision advanced %s -> %s", step, beforeRev, afterRev)
				}
			} else if rapidRevisionCounter(rt, afterRev) != rapidRevisionCounter(rt, beforeRev)+1 {
				rt.Fatalf("step %d: revision advanced %s -> %s for %d changed ids", step, beforeRev, afterRev, len(changed))
			}
			revTokens = append(revTokens, afterRev)
			changedSets = append(changedSets, changed)
		}
		current := flat()
		currentRev := idx.Revision()

		// Expected collapsed delta from baseline.
		type deltaEvent struct {
			id, payload string
			remove      bool
			added       bool
			updated     time.Time
		}
		var events []deltaEvent
		seen := map[string]bool{}
		for _, spec := range baselineModel {
			seen[spec.id] = true
		}
		for _, spec := range current {
			seen[spec.id] = true
		}
		for id := range seen {
			before, inBefore := baselineModel[id]
			after, inAfter := current[id]
			if inBefore && inAfter && rapidSpecEqual(before, after) {
				continue
			}
			if inAfter {
				events = append(events, deltaEvent{id: id, payload: after.item().Full.(rapidRow).Title, updated: after.updated, added: !inBefore})
			} else {
				events = append(events, deltaEvent{id: id, remove: true, updated: before.updated})
			}
		}
		slices.SortFunc(events, func(a, b deltaEvent) int {
			if a.updated.Equal(b.updated) {
				return strings.Compare(a.id, b.id)
			}
			if a.updated.After(b.updated) {
				return -1
			}
			return 1
		})
		var wantSessions, wantRemove, wantAdded []string
		wantPayloads := map[string]string{}
		for _, ev := range events {
			if ev.remove {
				wantRemove = append(wantRemove, ev.id)
			} else {
				wantSessions = append(wantSessions, ev.id)
				wantPayloads[ev.id] = ev.payload
				if ev.added {
					wantAdded = append(wantAdded, ev.id)
				}
			}
		}

		deltaOpts := Options{Since: baselineRev, Limit: 200}
		delta, err := idx.Query(deltaOpts)
		if err != nil {
			rt.Fatalf("delta query error = %v", err)
		}
		gotSessions := rapidPageIDs(rt, delta)
		if !slices.Equal(gotSessions, wantSessions) || !slices.Equal(delta.Remove, wantRemove) || !slices.Equal(delta.Added, wantAdded) {
			rt.Fatalf("delta sessions=%v remove=%v added=%v, want %v / %v / %v", gotSessions, delta.Remove, delta.Added, wantSessions, wantRemove, wantAdded)
		}
		if delta.Revision != currentRev || delta.Total != len(current) || delta.HasMore || delta.NextCursor != "" {
			rt.Fatalf("delta metadata = %+v, want revision %s total %d", delta, currentRev, len(current))
		}
		for _, row := range rapidPageRows(rt, delta) {
			if row.Title != wantPayloads[row.ID] {
				rt.Fatalf("delta payload for %s = %q, want %q", row.ID, row.Title, wantPayloads[row.ID])
			}
			if _, ok := current[row.ID]; !ok {
				rt.Fatalf("delta emitted phantom session %q", row.ID)
			}
		}
		gs, gr, ga := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, id := range gotSessions {
			if gs[id] {
				rt.Fatalf("duplicate delta session %q", id)
			}
			gs[id] = true
		}
		for _, id := range delta.Remove {
			if gr[id] {
				rt.Fatalf("duplicate delta remove %q", id)
			}
			if _, ok := current[id]; ok {
				rt.Fatalf("delta removed a row still present: %q", id)
			}
			gr[id] = true
		}
		for id := range gs {
			if gr[id] {
				rt.Fatalf("delta emitted %q as both upsert and remove", id)
			}
		}
		for _, id := range delta.Added {
			if ga[id] {
				rt.Fatalf("duplicate delta added id %q", id)
			}
			if !gs[id] {
				rt.Fatalf("delta added %q without an upsert", id)
			}
			ga[id] = true
		}

		// Idempotent: the same delta query twice is byte-for-byte the same.
		deltaAgain, err := idx.Query(deltaOpts)
		if err != nil || !reflect.DeepEqual(delta, deltaAgain) {
			rt.Fatalf("delta query is not idempotent: %v", err)
		}
		fullOpts := Options{Limit: 200}
		full, err := idx.Query(fullOpts)
		if err != nil {
			rt.Fatalf("full query error = %v", err)
		}
		expectedFull := rapidSortedEvents(current)
		wantFullIDs := make([]string, len(expectedFull))
		for i, spec := range expectedFull {
			wantFullIDs[i] = spec.id
		}
		if got := rapidPageIDs(rt, full); !slices.Equal(got, wantFullIDs) {
			rt.Fatalf("full ids = %v, want %v", got, wantFullIDs)
		}
		if full.Total != len(current) || full.Revision != currentRev {
			rt.Fatalf("full metadata = %+v, want total %d revision %s", full, len(current), currentRev)
		}
		fullRows := rapidPageRows(rt, full)
		for i, row := range fullRows {
			if want := expectedFull[i].item().Full.(rapidRow); row != want {
				rt.Fatalf("full row %d = %+v, want %+v", i, row, want)
			}
		}
		seenFull := map[string]bool{}
		for _, row := range fullRows {
			if seenFull[row.ID] {
				rt.Fatalf("duplicate full row %q", row.ID)
			}
			seenFull[row.ID] = true
		}
		fullAgain, err := idx.Query(fullOpts)
		if err != nil || !reflect.DeepEqual(full, fullAgain) {
			rt.Fatalf("full query is not idempotent: %v", err)
		}

		// Delta pagination splits the frozen delta without changing its
		// contents, order, total or revision.
		pageLimit := rapid.IntRange(1, 4).Draw(rt, "page_limit")
		var gotSess, gotRem, gotAdd []string
		prevOffset := 0
		page, err := idx.Query(Options{Since: baselineRev, Limit: pageLimit})
		if err != nil {
			rt.Fatalf("delta first page error = %v", err)
		}
		for pages := 0; ; pages++ {
			if pages > 100 {
				rt.Fatal("delta pagination did not terminate")
			}
			if page.Revision != delta.Revision || page.Total != delta.Total {
				rt.Fatalf("delta page metadata drifted: %+v", page)
			}
			if page.HasMore != (page.NextCursor != "") {
				rt.Fatalf("delta has_more=%v cursor=%q", page.HasMore, page.NextCursor)
			}
			if len(page.Sessions)+len(page.Remove) > pageLimit {
				rt.Fatalf("delta page consumed %d slots, limit %d", len(page.Sessions)+len(page.Remove), pageLimit)
			}
			gotSess = append(gotSess, rapidPageIDs(rt, page)...)
			gotRem = append(gotRem, page.Remove...)
			gotAdd = append(gotAdd, page.Added...)
			if !page.HasMore {
				break
			}
			parts, err := parseCursor(page.NextCursor)
			if err != nil || parts.offset <= prevOffset || parts.offset > len(events) {
				rt.Fatalf("delta cursor offset = %d (prev %d), err=%v", parts.offset, prevOffset, err)
			}
			prevOffset = parts.offset
			page, err = idx.Query(Options{Since: baselineRev, Limit: pageLimit, Cursor: page.NextCursor})
			if err != nil {
				rt.Fatalf("delta continuation error = %v", err)
			}
		}
		if !slices.Equal(gotSess, wantSessions) || !slices.Equal(gotRem, wantRemove) || !slices.Equal(gotAdd, wantAdded) {
			rt.Fatalf("paginated delta sessions=%v remove=%v added=%v", gotSess, gotRem, gotAdd)
		}

		// Re-replacing every batch unchanged (in reverse order) neither bumps
		// the revision nor changes the delta.
		revBefore := idx.Revision()
		sourceNames := make([]string, 0, len(sources))
		for source := range sources {
			sourceNames = append(sourceNames, source)
		}
		slices.Sort(sourceNames)
		for _, source := range sourceNames {
			ids := sourceIDs(source)
			slices.Reverse(ids)
			items := make([]Item, 0, len(ids))
			for _, id := range ids {
				items = append(items, sources[source][id].item())
			}
			idx.Replace(source, items)
		}
		idx.RemoveSource("absent-source")
		if idx.Revision() != revBefore {
			rt.Fatalf("unchanged re-replace advanced revision %s -> %s", revBefore, idx.Revision())
		}
		deltaAfter, err := idx.Query(deltaOpts)
		if err != nil || !reflect.DeepEqual(deltaAfter, delta) {
			rt.Fatalf("unchanged re-replace changed the delta: %v", err)
		}

		// Changed(from, to, max) is sorted, exact, bounded and direction-safe.
		for a := range revTokens {
			for b := a; b < len(revTokens); b++ {
				set := map[string]bool{}
				for step := a; step < b; step++ {
					for _, id := range changedSets[step] {
						set[id] = true
					}
				}
				want := make([]string, 0, len(set))
				for id := range set {
					want = append(want, id)
				}
				slices.Sort(want)
				max := rapid.IntRange(0, len(want)+2).Draw(rt, "max")
				got, ok := idx.Changed(revTokens[a], revTokens[b], max)
				if len(want) > max {
					if ok {
						rt.Fatalf("Changed(%d,%d,max=%d) accepted %v", a, b, max, got)
					}
				} else if !ok || !slices.Equal(got, want) {
					rt.Fatalf("Changed(%d,%d,max=%d) = (%v,%v), want %v", a, b, max, got, ok, want)
				}
				if b > a && revTokens[a] != revTokens[b] {
					if _, ok := idx.Changed(revTokens[b], revTokens[a], 64); ok {
						rt.Fatalf("Changed with to before from (%d,%d) was ok", b, a)
					}
				}
			}
		}

		// Malformed, other-epoch and ahead from tokens are refused at once.
		var other Index
		epoch, counter, err := parseRevision(currentRev)
		if err != nil {
			rt.Fatalf("parse current revision %q: %v", currentRev, err)
		}
		ahead := fmt.Sprintf("v1.%s.%d", epoch, counter+1)
		for _, badFrom := range []string{"", "nonsense", "v1.bad.1", other.Revision(), ahead} {
			if got, ok := idx.Changed(badFrom, currentRev, 64); ok {
				rt.Fatalf("Changed(from=%q, to=current) = (%v, %v), want fail closed", badFrom, got, ok)
			}
		}
	})

	// A from token evicted from the journal is expired and refused too.
	var expired Index
	expired.now = func() time.Time { return rapidBaseTime.Add(time.Hour) }
	expiredFrom := expired.Revision()
	for n := 0; n < maxJournalRevisions+1; n++ {
		expired.Replace("churn", []Item{rapidItemSpec{
			id: "c", source: "churn", state: fmt.Sprintf("s%d", n), updated: rapidBaseTime,
		}.item()})
	}
	if got, ok := expired.Changed(expiredFrom, expired.Revision(), 64); ok {
		t.Fatalf("Changed(from=expired,to=current) = (%v, %v), want fail closed", got, ok)
	}
}
