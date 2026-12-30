package turnresume

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestSweepHistoryWindowOwner(t *testing.T) {
	// The last case adds the delivery ID to the same 19-turn transcript.
	for _, engine := range strings.Fields("agy claude codex pi opencode omp dsh grok gemini qwen kimi droid cursor traex kiro") {
		for _, n := range []int{18, 19, 20} {
			t.Run(fmt.Sprintf("%s-%d", engine, n), func(t *testing.T) {
				now := time.Now()
				h := longTurn(now, 2*time.Minute, time.Minute)
				seg := &h.conv.Segments[0]
				seg.Engine, seg.Launcher = engine, engine
				h.fh.execution.Harness = engine
				if engine == "agy" {
					seg.Engine = "agy|runtime:antigravity"
					h.fh.execution.Source = "runtime"
					h.fh.execution.RuntimeConnected = true
				}
				h.fs.rows[rapidOwnerID].ConfigFingerprint = turnConfigFingerprint(h.conv, h.fs.rows[rapidOwnerID].ExecutionConfig)
				var b strings.Builder
				for i := 1; i <= min(n, 19); i++ {
					q := fmt.Sprintf("old %d", i)
					if i == min(n, 19) {
						q = "check logs"
					}
					fmt.Fprintf(&b, `{"type":"user","uuid":"u%d","message":{"role":"user","content":"%s"}}`+"\n", i, q)
					if i < min(n, 19) {
						fmt.Fprintf(&b, `{"type":"assistant","uuid":"a%d","message":{"role":"assistant","content":"ok"}}`+"\n", i)
					}
				}
				b.WriteString(`{"type":"assistant","uuid":"a","message":{"role":"assistant","content":[{"type":"tool_use","id":"r","name":"Read","input":{}}]}}` + "\n" + `{"type":"user","uuid":"r","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"r","content":"ok"}]}}` + "\n")
				path := t.TempDir() + "/history.jsonl"
				if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
					t.Fatal(err)
				}
				f := transcript.NewFile(path)
				if _, err := f.Refresh(); err != nil {
					t.Fatal(err)
				}
				p := &historyPageHost{rapidFenceHost: h.host}
				p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
					a, more, sp := f.PageTurns(before, 3, 2000)
					if before == 0 {
						if a[len(a)-3].Text != "check logs" || a[len(a)-3].ClientMsgID != "" {
							t.Fatal(a)
						}
						if n == 20 {
							a[len(a)-3].ClientMsgID = rapidOwnerID
						}
					}
					return a, more, sp
				}
				c := New(p, WithFinishRestart(h.fh.FinishRestart))
				c.Sweep(t.Context(), now)
				t.Logf("reads=%v state=%s sends=%d notices=%d", p.reads, h.row().State, h.sends(), len(h.fh.restartNotices))
				h.expect(t, db.TurnResuming, 1, 0)
			})
		}
	}
}

func TestSweepHistoryReadDeadline(t *testing.T) {
	for _, k := range strings.Fields("gap noCursor stall flip limit null empty resuming claimedGap legacy rewrite stopped") {
		t.Run(k, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				h := longTurn(now, 2*time.Minute, time.Minute)
				r := h.fs.rows[rapidOwnerID]
				if k == "resuming" || k == "claimedGap" {
					claimRow(r, "c")
					exp := now.Add(2 * time.Minute)
					r.ClaimExpiresAt = &exp
				}
				if k == "stopped" {
					h.fs.stopGen++
				}
				p := &historyPageHost{rapidFenceHost: h.host}
				p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
					sp := transcript.Span{}
					empty := []proto.Item{}
					tail := []proto.Item{{ID: "a", Seq: 13, Role: "assistant", Kind: proto.KindThinking, Text: "Working"}}
					switch k {
					case "gap", "claimedGap":
						if before == 0 {
							sp.NextBefore = 13
							return empty, true, sp
						}
					case "noCursor":
						return empty, true, sp
					case "stall":
						return tail, true, sp
					case "limit":
						if before == 0 {
							before = 100
						}
						tail[0].Seq = before - 1
						tail[0].ID = fmt.Sprint(before)
						return tail, true, sp
					case "flip":
						sp.History = fmt.Sprint(before)
						return tail, true, sp
					case "null":
						return nil, false, sp
					case "empty", "resuming":
						return empty, false, sp
					case "legacy", "rewrite":
						if k == "rewrite" {
							sp.History = "v2"
							if len(p.reads) == 1 {
								sp.History = "v1"
							}
						}
						if before == 0 {
							if len(p.reads) > 1 {
								tail[0].Kind = proto.KindText
								tail[0].Text = "Finished."
							}
							return tail, true, sp
						}
					}
					return h.fh.items, false, sp
				}
				for _, dt := range []time.Duration{0, time.Minute, 3 * time.Minute, 25 * time.Hour} {
					if dt > 0 {
						<-time.After(dt)
					}
					startRead := len(p.reads)
					New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), time.Now())
					if len(p.reads)-startRead > turnResumeScopePages {
						t.Fatal(p.reads)
					}
					t.Logf("age=%v reads=%v state=%s sends=%d notices=%d reason=%q", time.Since(now), p.reads[startRead:], h.row().State, h.sends(), len(h.fh.restartNotices), h.row().Reason)
					if time.Since(now) == time.Minute && k == "resuming" {
						h.expect(t, db.TurnResuming, 0, 0)
					}
					if time.Since(now) >= 4*time.Minute {
						switch k {
						case "stopped":
							h.expect(t, db.TurnCancelled, 0, 0)
						case "rewrite", "legacy":
							h.expect(t, db.TurnDone, 0, 0)
						default:
							h.expect(t, db.TurnNeedsManual, 0, 1)
						}
					}
				}
			})
		})
	}
}

func TestSweepRefusalAcrossMissingHistory(t *testing.T) {
	for _, gap := range []string{"empty", "other"} {
		t.Run(gap, func(t *testing.T) {
			start := time.Now()
			h := refusedOnce(t, start, launcherPending)
			h.expect(t, db.TurnRecoverable, 1, 0)
			good := h.fh.items
			h.fh.sendErr = nil
			h.fh.items = []proto.Item{}
			if gap == "other" {
				h.fh.items = []proto.Item{{ID: "old", Seq: 1, Role: "user", Kind: proto.KindText, Text: "old"}}
			}
			h.sweep(t, start)
			t.Logf("after gap reason=%q", h.row().Reason)
			h.fh.items = good
			h.sweep(t, start)
			t.Logf("state=%s sends=%d notices=%d reason=%q", h.row().State, h.sends(), len(h.fh.restartNotices), h.row().Reason)
			h.expect(t, db.TurnResuming, 2, 0)
		})
	}
}

type failedHistoryHost struct {
	*rapidFenceHost
	mode  string
	reads int
}

func (p *failedHistoryHost) ReadOnlyPhysical(ctx context.Context, m, method string, params any) (json.RawMessage, error) {
	if method != assistantwire.DeviceSessionItems {
		return p.rapidFenceHost.ReadOnlyPhysical(ctx, m, method, params)
	}
	p.reads++
	if p.mode == "rpc" {
		return nil, context.DeadlineExceeded
	}
	return json.RawMessage(p.mode), nil
}

func TestSweepHistoryReadErrors(t *testing.T) {
	for _, mode := range []string{"rpc", "{", "{}"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				h := longTurn(start, 2*time.Minute, time.Minute)
				p := &failedHistoryHost{h.host, mode, 0}
				for _, dt := range []time.Duration{0, 4 * time.Minute, 25 * time.Hour} {
					if dt > 0 {
						<-time.After(dt)
					}
					New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), time.Now())
					if dt == 0 {
						h.expect(t, db.TurnPending, 0, 0)
					} else {
						h.expect(t, db.TurnNeedsManual, 0, 1)
					}
				}
			})
		})
	}
}

func TestSweepHistoryVersionTransitions(t *testing.T) {
	for _, mode := range []string{"absent", "appears", "disappears", "both"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			h := longTurn(now, 2*time.Minute, time.Minute)
			p := &historyPageHost{rapidFenceHost: h.host}
			p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
				first := len(p.reads) == 1
				sp := transcript.Span{}
				if first && (mode == "both" || mode == "disappears") {
					sp.History = "v1"
				}
				if !first && (mode == "both" || mode == "appears") {
					sp.History = "v2"
				}
				if before == 13 {
					return h.fh.items, false, sp
				}
				tail := make([]proto.Item, transcript.TurnPageRawLimit(nil))
				for i := range tail {
					tail[i] = proto.Item{ID: fmt.Sprint(i), Seq: 13 + i, Role: "assistant", Kind: proto.KindThinking, Text: "Working", TS: now.Add(-time.Second)}
				}
				if !first {
					tail[len(tail)-1].Kind = proto.KindText
					tail[len(tail)-1].Text = "Finished."
				}
				return tail, true, sp
			}
			c := New(p, WithFinishRestart(h.fh.FinishRestart))
			for range 2 {
				c.Sweep(t.Context(), now)
				t.Logf("reads=%v state=%s sends=%d notices=%d", p.reads, h.row().State, h.sends(), len(h.fh.restartNotices))
			}
			h.expect(t, db.TurnDone, 0, 0)
		})
	}
}

func TestSweepHistoryDeadlineYieldsToCurrentEvidence(t *testing.T) {
	for _, action := range []string{"stop", "new input", "answered", "restored", "live", "offline", "active claim"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				h := longTurn(now, 2*time.Minute, time.Minute)
				if action == "active claim" {
					row := h.fs.rows[rapidOwnerID]
					claimRow(row, "claim")
					expires := now.Add(10 * time.Minute)
					row.ClaimExpiresAt = &expires
				}
				items := h.fh.items
				h.fh.items = nil
				h.sweepTwice(t, now)
				<-time.After(turnResumeInputGrace + time.Second)
				want, sends := db.TurnPending, 0
				switch action {
				case "stop":
					h.fs.stopGen++
					want = db.TurnCancelled
				case "new input":
					h.fs.ownerGen++
					h.fs.latest = "next"
					want = db.TurnCancelled
				case "answered":
					h.fh.items = append(items, proto.Item{ID: "answer", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "Finished."})
					want = db.TurnDone
				case "restored":
					h.fh.items = items
					want, sends = db.TurnResuming, 1
				case "live":
					h.fh.execution.State = proto.ExecutionRunning
				case "offline":
					h.fh.execution.State = proto.ExecutionOffline
				case "active claim":
					want = db.TurnResuming
				}
				h.sweepTwice(t, time.Now())
				h.expect(t, want, sends, 0)
			})
		})
	}
}

func TestSweepLegacyStableTailAndAmbiguousWindow(t *testing.T) {
	for _, mode := range []string{"stable", "old", "duplicate", "older repeat", "newer input"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				h := longTurn(now, 2*time.Minute, time.Minute)
				h.fh.items[0].ClientMsgID = ""
				p := &historyPageHost{rapidFenceHost: h.host}
				p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
					if before == 0 {
						items := append([]proto.Item(nil), h.fh.items...)
						other := items[0]
						other.ID, other.Seq = "earlier", 9
						switch mode {
						case "old":
							items[0].TS = now.Add(-time.Hour)
						case "duplicate", "older repeat":
							if mode == "older repeat" {
								other.TS = now.Add(-time.Hour)
							}
							items = append([]proto.Item{other}, items...)
						case "newer input":
							other.ID, other.Seq, other.Text = "next", 13, "Another question"
							items = append(items, other)
						}
						return items, true, transcript.Span{}
					}
					return []proto.Item{{ID: fmt.Sprint(before), Seq: before - 1, Role: "assistant", Kind: proto.KindText, Text: "Earlier answer"}}, true, transcript.Span{}
				}
				scan := func() { New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), time.Now()) }
				scan()
				if len(p.reads) != turnResumeScopePages || p.reads[len(p.reads)-1] != 0 {
					t.Fatal(p.reads)
				}
				if mode == "stable" || mode == "older repeat" {
					h.expect(t, db.TurnResuming, 1, 0)
					return
				}
				h.expect(t, db.TurnPending, 0, 0)
				<-time.After(turnResumeInputGrace + time.Second)
				scan()
				h.expect(t, db.TurnNeedsManual, 0, 1)
			})
		})
	}
}
