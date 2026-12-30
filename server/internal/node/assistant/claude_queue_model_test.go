//go:build unix

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

// A cancellation timeout leaves the item on this scripted CLI, but the
// node cannot know that. Pending reports are separate from the live order.
type queueModel struct {
	urgent, waiting, pending []string
}

func (m *queueModel) check(t *rapid.T, q *failedQueue) []string {
	want := slices.Concat(m.urgent, m.waiting)
	var ids []string
	for _, in := range q.p.Queued() {
		ids = append(ids, string(in.DeliveryID))
	}
	if !slices.Equal(q.tags, want) || !slices.Equal(ids, want) {
		t.Fatalf("CLI %v, process %v, want %v", q.tags, ids, want)
	}
	raw, err := os.ReadFile(q.path)
	if err != nil {
		t.Fatal(err)
	}
	return checkQueueFile(t, raw, m.pending)
}

func checkQueueFile(t *rapid.T, raw []byte, want []string) []string {
	var records []struct{ ID, Token, Sent, Status string }
	if err := json.Unmarshal(raw, &records); err != nil {
		t.Fatal(err)
	}
	var got, attempts []string
	for _, r := range records {
		if r.Status != string(devicewire.ModelInputUnconfirmed) {
			t.Fatalf("unexpected state %+v", r)
		}
		got = append(got, r.ID)
		attempts = append(attempts, r.Token+"@"+r.Sent)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("journal %v, want %v", got, want)
	}
	return attempts
}

// A move reverses the ordinary suffix. Before a timeout only the prefix
// has been removed, so the untouched tail precedes the reversed prefix.
// Insertion instead removes from the tail and preserves ordinary order.
func (m *queueModel) change(t *rapid.T, q *failedQueue, urgent, cancel, fail string) {
	before := m.waiting
	var staged []byte
	timeout := cancelTimesOutAt(cancel)
	q.cancel = func(tag string) error {
		if staged == nil {
			var err error
			staged, err = os.ReadFile(q.path)
			if err != nil {
				return err
			}
		}
		return timeout(tag)
	}
	q.failAt, q.failed, q.once = fail, false, true
	var err error
	if urgent != "" {
		_, err = q.p.writeUrgent(t.Context(), agentexec.ProcessInput{
			Text: urgent, DeliveryID: wireids.ClientMsgID(urgent), Content: tagged(urgent),
		}, q.path)
		if cancel == "" {
			m.urgent = append(m.urgent, urgent)
		}
	} else {
		keep := make([]int, len(m.urgent)+len(before))
		for i := range keep {
			keep[i] = i
		}
		slices.Reverse(keep[len(m.urgent):])
		err = q.edit(t.Context(), keep, nil)
		n := len(before)
		if cancel != "" {
			n = slices.Index(before, cancel)
		}
		head := slices.Clone(before[:n])
		slices.Reverse(head)
		m.waiting = slices.Concat(before[n:], head)
	}
	checkQueueFile(t, staged, slices.Concat(m.pending, before))
	if (err != nil) != (cancel != "" || fail != "") || UrgentAccepted(err) != (urgent != "" && fail != "") {
		t.Fatalf("urgent %q cancel %q fail %q: %v", urgent, cancel, fail, err)
	}
	if cancel != "" {
		m.pending = append(m.pending, cancel)
	}
	if fail != "" {
		m.pending = append(m.pending, fail)
		m.waiting = slices.DeleteFunc(m.waiting, func(id string) bool { return id == fail })
	}
	m.check(t, q)
}

// Each distinct pending delivery gets one report per snapshot. A new
// attempt during the RPC belongs to the next snapshot, even for the same ID.
func (m *queueModel) report(t *rapid.T, q *failedQueue, base string, overlap bool) {
	n := len(m.pending)
	var want, got, newer []string
	for _, id := range m.pending {
		if !slices.Contains(want, id) {
			want = append(want, id)
		}
	}
	notice, err := tuisubmit.FlushInputReports(t.Context(), base, func(_ context.Context, r devicewire.ModelInputReport) error {
		if r.State != devicewire.ModelInputUnconfirmed {
			t.Fatalf("unexpected report %+v", r)
		}
		if overlap && len(got) == 0 {
			m.change(t, q, "", m.waiting[0], "")
			newer = m.check(t, q)[n:]
		}
		got = append(got, string(r.ClientMsgID))
		return nil
	})
	if notice || err != nil || !slices.Equal(got, want) {
		t.Fatalf("reports %v, want %v, notice %v, error %v", got, want, notice, err)
	}
	m.pending = m.pending[n:]
	if left := m.check(t, q); !slices.Equal(left, newer) {
		t.Fatalf("retained attempts %v, want %v", left, newer)
	}
}

func TestClaudeQueueJournalModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := filepath.Join(t.TempDir(), "session.json")
		m := queueModel{waiting: []string{"A", "B", "C", "D"}}
		q := failureQueue(m.waiting...)
		q.path = tuisubmit.QueuePath(base)
		m.change(rt, q, "", rapid.SampledFrom(m.waiting).Draw(rt, "first timeout"), "")
		steps := rapid.SliceOfN(rapid.SampledFrom([]string{"move", "insert", "withdraw", "restart", "report", "overlap"}), 3, 7).Draw(rt, "steps")
		for i, op := range steps {
			switch op {
			case "move", "insert":
				urgent, cancel, fail := "", "", ""
				if op == "insert" {
					urgent = fmt.Sprintf("U%d", i)
				}
				switch rapid.IntRange(0, 2).Draw(rt, "fault") {
				case 1:
					cancel = rapid.SampledFrom(m.waiting).Draw(rt, "timeout")
				case 2:
					if len(m.waiting) > 2 {
						fail = rapid.SampledFrom(m.waiting).Draw(rt, "failed write")
					}
				}
				m.change(rt, q, urgent, cancel, fail)
			case "withdraw":
				at := rapid.IntRange(0, len(m.waiting)-1).Draw(rt, "remove")
				refused := len(m.waiting) == 2 || rapid.Bool().Draw(rt, "refused")
				q.cancel = nil
				if refused {
					q.cancel = cancelTimesOutAt(m.waiting[at])
				}
				var keep []int
				for j := range len(m.urgent) + len(m.waiting) {
					if j != len(m.urgent)+at {
						keep = append(keep, j)
					}
				}
				if err := q.edit(rt.Context(), keep, nil); (err != nil) != refused {
					rt.Fatalf("withdraw refused %v, got %v", refused, err)
				}
				if !refused {
					m.waiting = slices.Delete(m.waiting, at, at+1)
				}
			case "restart":
				var found []string
				tuisubmit.ForEachInputJournal(rt.Context(), filepath.Dir(base), func(id string) { found = append(found, id) })
				if !slices.Equal(found, []string{"session"}) {
					rt.Fatalf("restart discovered %v", found)
				}
				j, retry, _, err := tuisubmit.PrepareInputJournal(rt.Context(), q.path)
				if err != nil {
					rt.Fatal(err)
				}
				j.Close()
				if len(retry) != 0 {
					rt.Fatalf("replayed %d messages", len(retry))
				}
			case "report":
				m.report(rt, q, base, false)
			case "overlap":
				m.report(rt, q, base, false)
				m.change(rt, q, "", m.waiting[0], "")
				m.report(rt, q, base, true)
			}
			m.check(rt, q)
		}
		m.report(rt, q, base, false)
		m.report(rt, q, base, false)
	})
}
