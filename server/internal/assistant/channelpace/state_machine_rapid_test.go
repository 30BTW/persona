package channelpace_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidOccurrenceCatchUpStateMachine(t *testing.T) {
	var endedReplaysRejected, catchUpEndedSuppressed, reopenPreservedEnded, newAfterEndAccepted int

	rapid.Check(t, func(rt *rapid.T) {
		var l channelpace.Ledger
		l.CatchUp(nil, nil) // connected baseline

		ids := []string{"ix_0", "ix_1", "ix_2"}
		type occModel struct {
			hasLive  bool
			liveAt   time.Time
			hasEnded bool
			endedAt  time.Time
		}
		model := map[string]*occModel{}
		for _, id := range ids {
			model[id] = &occModel{}
		}
		now := rapidEpoch.Add(time.Hour)
		drawTS := func(label string) time.Time {
			return rapidEpoch.Add(time.Duration(rapid.IntRange(1, 10).Draw(rt, label)) * time.Second)
		}

		steps := rapid.IntRange(20, 50).Draw(rt, "steps")
		for range steps {
			now = now.Add(time.Second) // stays well within EndedSweepAge (10m)
			op := rapid.SampledFrom([]string{"announce", "announce", "end", "end", "reopen", "catchup"}).Draw(rt, "op")
			id := rapid.SampledFrom(ids).Draw(rt, "id")
			m := model[id]

			switch op {
			case "announce":
				ts := drawTS("ts")
				ix := proto.Interaction{ID: id, Kind: proto.IxPermission, CreatedAt: ts}
				got := l.AcceptAnnouncement(ix)
				want := true
				if m.hasLive && ts.Before(m.liveAt) {
					want = false
				}
				if want && m.hasEnded && !ts.After(m.endedAt) {
					want = false
					endedReplaysRejected++
				}
				if got != want {
					rt.Fatalf("AcceptAnnouncement(%s, %v) = %v, want %v (model=%+v)", id, ts, got, want, *m)
				}
				if want {
					if m.hasEnded && !ts.Equal(m.endedAt) {
						m.hasEnded = false
						m.endedAt = time.Time{}
						newAfterEndAccepted++
					}
					m.hasLive = true
					m.liveAt = ts
				}

			case "end":
				ts := drawTS("ts")
				ix := proto.Interaction{ID: id, Kind: proto.IxPermission, CreatedAt: ts}
				l.ApplyEnded(ix, now)
				if !m.hasLive || m.liveAt.Equal(ts) {
					m.hasLive = false
					m.liveAt = time.Time{}
				}
				if !m.hasEnded || !ts.Before(m.endedAt) {
					m.hasEnded = true
					m.endedAt = ts
				}

			case "reopen":
				var ts time.Time
				if rapid.Bool().Draw(rt, "nonZero") {
					ts = drawTS("ts")
				}
				l.ReopenScreenEnd(proto.Interaction{ID: id, Kind: proto.IxScreen, CreatedAt: ts})
				if m.hasEnded {
					if ts.IsZero() || ts.Before(m.endedAt) {
						reopenPreservedEnded++
					} else if !ts.Equal(m.endedAt) {
						m.hasEnded = false
						m.endedAt = time.Time{}
					}
				}

			case "catchup":
				n := rapid.IntRange(0, 4).Draw(rt, "snapCount")
				snaps := make([]proto.Interaction, n)
				for i := range snaps {
					sid := rapid.SampledFrom(ids).Draw(rt, fmt.Sprintf("snapID%d", i))
					snaps[i] = proto.Interaction{ID: sid, Kind: proto.IxPermission, CreatedAt: drawTS(fmt.Sprintf("snapTS%d", i))}
				}
				var asks []*channel.Ask
				for _, cid := range ids {
					cm := model[cid]
					if cm.hasEnded {
						asks = append(asks, channel.NewAsk("ch", proto.Interaction{ID: cid, Kind: proto.IxPermission, CreatedAt: cm.endedAt}, now))
					} else if cm.hasLive {
						asks = append(asks, channel.NewAsk("ch", proto.Interaction{ID: cid, Kind: proto.IxPermission, CreatedAt: cm.liveAt}, now))
					}
				}

				beforeLive := map[string]time.Time{}
				beforeEnded := map[string]time.Time{}
				for _, cid := range ids {
					if model[cid].hasLive {
						beforeLive[cid] = model[cid].liveAt
					}
					if model[cid].hasEnded {
						beforeEnded[cid] = model[cid].endedAt
					}
				}

				res := l.CatchUp(snaps, asks)
				pending := res.Pending()

				// Every missed interaction must not be an already-ended occurrence without a newer live announcement.
				for _, mx := range res.Missed() {
					if endAt, ended := beforeEnded[mx.ID]; ended && !mx.CreatedAt.After(endAt) {
						if liveAt, live := beforeLive[mx.ID]; !live || !liveAt.After(endAt) {
							rt.Fatalf("CatchUp re-announced ended occurrence %s@%v (endedAt=%v)", mx.ID, mx.CreatedAt, endAt)
						}
					}
				}

				// If an ID was ended (with no strictly newer live announcement) and every snapshot entry for it
				// is <= endedAt, it must stay absent from pending and any surviving ask must be reported gone.
				for _, cid := range ids {
					endAt, ended := beforeEnded[cid]
					if !ended {
						continue
					}
					if liveAt, live := beforeLive[cid]; live && liveAt.After(endAt) {
						continue
					}
					hadSnap, hadNewer := false, false
					for _, sx := range snaps {
						if sx.ID == cid {
							hadSnap = true
							if sx.CreatedAt.After(endAt) {
								hadNewer = true
							}
						}
					}
					if hadSnap && !hadNewer {
						catchUpEndedSuppressed++
						if _, ok := pending[cid]; ok {
							rt.Fatalf("CatchUp fabricated pending entry for ended %s (endedAt=%v)", cid, endAt)
						}
						foundGone := slices.ContainsFunc(res.Gone(), func(a *channel.Ask) bool { return a.ID == cid })
						if !foundGone {
							rt.Fatalf("CatchUp failed to close surviving ask for ended %s", cid)
						}
					}
				}

				// Update reference live state from CatchUp outcome and check no live downgrade.
				for _, cid := range ids {
					cm := model[cid]
					if px, ok := pending[cid]; ok {
						if cm.hasLive && px.CreatedAt.Before(cm.liveAt) {
							rt.Fatalf("CatchUp downgraded pending %s from %v to %v", cid, cm.liveAt, px.CreatedAt)
						}
						cm.hasLive = true
						cm.liveAt = px.CreatedAt
					} else {
						cm.hasLive = false
						cm.liveAt = time.Time{}
					}
				}
			}

			for _, cid := range ids {
				cm := model[cid]
				if l.Announced(cid) != cm.hasLive {
					rt.Fatalf("after %s: Announced(%s)=%v, want %v", op, cid, l.Announced(cid), cm.hasLive)
				}
				if cm.hasLive && !l.AnnouncedAt(cid).Equal(cm.liveAt) {
					rt.Fatalf("after %s: AnnouncedAt(%s)=%v, want %v", op, cid, l.AnnouncedAt(cid), cm.liveAt)
				}
				if l.Ended(cid) != cm.hasEnded {
					rt.Fatalf("after %s: Ended(%s)=%v, want %v", op, cid, l.Ended(cid), cm.hasEnded)
				}
				if cm.hasEnded && !l.EndedAt(cid).Equal(cm.endedAt) {
					rt.Fatalf("after %s: EndedAt(%s)=%v, want %v", op, cid, l.EndedAt(cid), cm.endedAt)
				}
			}
		}
	})

	if endedReplaysRejected == 0 || catchUpEndedSuppressed == 0 || reopenPreservedEnded == 0 || newAfterEndAccepted == 0 {
		t.Fatalf("insufficient state-machine coverage: replays=%d catchup=%d reopen=%d newAfterEnd=%d",
			endedReplaysRejected, catchUpEndedSuppressed, reopenPreservedEnded, newAfterEndAccepted)
	}
}

func TestRapidWindowClockMonotonicity(t *testing.T) {
	var backwardChecks, nonPositiveWindows, emptyRefChecks int

	rapid.Check(t, func(rt *rapid.T) {
		var l channelpace.Ledger
		base := rapidEpoch
		marked := rapid.Bool().Draw(rt, "marked")
		if marked {
			l.MarkPushed("ch", "m1", "s1", base)
			l.MarkAnswered("m1", "s1", base)
		}

		// Draw query timestamp including zero time, backward skew, exact boundaries, and forward offsets.
		offsets := []time.Duration{
			-2 * time.Hour,
			-time.Minute,
			-time.Nanosecond,
			0,
			time.Second,
			channelpace.PushedWindow - time.Nanosecond,
			channelpace.PushedWindow,
			channelpace.PushedWindow + time.Second,
		}
		var queryAt time.Time
		if rapid.IntRange(0, 8).Draw(rt, "zeroQuery") == 0 {
			queryAt = time.Time{}
		} else {
			off := rapid.SampledFrom(offsets).Draw(rt, "offset")
			if off < 0 {
				backwardChecks++
			}
			queryAt = base.Add(off)
		}

		gotPushed := l.PushedLately("ch", "m1", "s1", queryAt)
		wantPushed := marked && !queryAt.Before(base) && queryAt.Sub(base) < channelpace.PushedWindow
		if gotPushed != wantPushed {
			rt.Fatalf("PushedLately(marked=%v, base=%v, query=%v) = %v, want %v", marked, base, queryAt, gotPushed, wantPushed)
		}

		winChoices := []time.Duration{-time.Minute, -time.Nanosecond, 0, time.Second, time.Minute, time.Hour}
		win := rapid.SampledFrom(winChoices).Draw(rt, "window")
		if win <= 0 {
			nonPositiveWindows++
		}
		gotAns := l.AnsweredWithin("m1", "s1", win, queryAt)
		wantAns := marked && win > 0 && !queryAt.Before(base) && queryAt.Sub(base) < win
		if gotAns != wantAns {
			rt.Fatalf("AnsweredWithin(marked=%v, win=%v, base=%v, query=%v) = %v, want %v", marked, win, base, queryAt, gotAns, wantAns)
		}

		// Settling must always terminate within AnswerSettle even after arbitrary backward clock jumps.
		var since time.Time
		cur := base
		for range rapid.IntRange(1, 10).Draw(rt, "settleJumps") {
			jump := rapid.SampledFrom([]time.Duration{-time.Hour, -time.Minute, 0, time.Second}).Draw(rt, "jump")
			cur = cur.Add(jump)
			_ = channelpace.Settling(true, cur, &since)
			if since.After(cur) {
				rt.Fatalf("Settling anchor %v lies ahead of current time %v", since, cur)
			}
		}
		if channelpace.Settling(true, cur.Add(channel.AnswerSettle), &since) {
			rt.Fatalf("Settling remained true after full AnswerSettle elapsed (since=%v cur=%v)", since, cur)
		}

		// Empty reply ref or channel must never mark any run replied.
		ch := rapid.SampledFrom([]string{"", "ch"}).Draw(rt, "replyCh")
		ref := rapid.SampledFrom([]string{"", "r1", "r2"}).Draw(rt, "replyRef")
		l.NoteReplied(ch, ref, base)
		if ch == "" || ref == "" {
			emptyRefChecks++
		}
		runRef := rapid.SampledFrom([]string{"", "r1", "r2"}).Draw(rt, "runRef")
		foldedRef := rapid.SampledFrom([]string{"", "r1", "r2"}).Draw(rt, "foldedRef")
		r := &channel.Run{Channel: "ch", ReplyTo: runRef, Folded: []channel.Folded{{ReplyTo: foldedRef}}}
		gotReplied := l.Replied(r)
		wantReplied := ch == "ch" && ref != "" && (runRef == ref || foldedRef == ref)
		if gotReplied != wantReplied {
			rt.Fatalf("Replied(ch=%q ref=%q runRef=%q foldedRef=%q) = %v, want %v", ch, ref, runRef, foldedRef, gotReplied, wantReplied)
		}
	})

	if backwardChecks == 0 || nonPositiveWindows == 0 || emptyRefChecks == 0 {
		t.Fatalf("insufficient property coverage: backward=%d nonPos=%d emptyRef=%d",
			backwardChecks, nonPositiveWindows, emptyRefChecks)
	}
}

func TestRapidRunSnapshotsIsolation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 8).Draw(rt, "runs")
		channels := []string{"chA", "chB", "chC"}
		runs := make([]*channel.Run, n)
		type expected struct {
			id      string
			ch      string
			msgIDs  []string
			folded  []channel.Folded
			ext     map[string]string
			relIDs  []string
			relProb []string
		}
		filter := rapid.SampledFrom([]string{"", "chA", "chB", "chC"}).Draw(rt, "filter")
		var wants []expected
		for i := range n {
			ch := rapid.SampledFrom(channels).Draw(rt, fmt.Sprintf("ch%d", i))
			r := &channel.Run{
				ID:            fmt.Sprintf("r%d", i),
				Channel:       ch,
				MsgIDs:        []string{fmt.Sprintf("m%d", i)},
				Folded:        []channel.Folded{{ReplyTo: fmt.Sprintf("f%d", i), Ext: map[string]string{"k": fmt.Sprintf("fv%d", i)}}},
				Ext:           map[string]string{"card": fmt.Sprintf("c%d", i)},
				RelatedIDs:    []string{fmt.Sprintf("rel%d", i)},
				RelatedProbes: []string{fmt.Sprintf("p%d", i)},
			}
			runs[i] = r
			if filter == "" || ch == filter {
				wants = append(wants, expected{
					id:      r.ID,
					ch:      r.Channel,
					msgIDs:  slices.Clone(r.MsgIDs),
					folded:  []channel.Folded{{ReplyTo: r.Folded[0].ReplyTo, Ext: maps.Clone(r.Folded[0].Ext)}},
					ext:     maps.Clone(r.Ext),
					relIDs:  slices.Clone(r.RelatedIDs),
					relProb: slices.Clone(r.RelatedProbes),
				})
			}
		}

		snaps := channelpace.RunSnapshots(runs, filter)
		// Mutate every live run after taking the snapshot.
		for _, r := range runs {
			r.MsgIDs[0] = "mutated"
			r.Folded[0].ReplyTo = "mutated"
			r.Folded[0].Ext["k"] = "mutated"
			r.Ext["card"] = "mutated"
			r.Ext["new"] = "added"
			r.RelatedIDs[0] = "mutated"
			r.RelatedProbes[0] = "mutated"
		}

		if len(snaps) != len(wants) {
			rt.Fatalf("len(snaps) = %d, want %d", len(snaps), len(wants))
		}
		for i, w := range wants {
			s := snaps[i]
			if s.ID != w.id || s.Channel != w.ch ||
				!slices.Equal(s.MsgIDs, w.msgIDs) ||
				!maps.Equal(s.Ext, w.ext) ||
				!slices.Equal(s.RelatedIDs, w.relIDs) ||
				!slices.Equal(s.RelatedProbes, w.relProb) ||
				len(s.Folded) != 1 || s.Folded[0].ReplyTo != w.folded[0].ReplyTo || !maps.Equal(s.Folded[0].Ext, w.folded[0].Ext) {
				rt.Fatalf("snapshot %d corrupted: got %+v, want %+v", i, s, w)
			}
		}
	})
}

func TestRapidMultiStepQuestionStateMachine(t *testing.T) {
	var crashHealed, removedFailProtected, postSnapshotPreserved int

	synctest.Test(t, func(t *testing.T) {
		type virtualTB struct{ *testing.T }
		rapid.Check(virtualTB{t}, func(rt *rapid.T) {
			ctx := t.Context()
			qCount := rapid.IntRange(1, 3).Draw(rt, "questions")
			qs := make([]string, qCount)
			for i := range qCount {
				qs[i] = fmt.Sprintf("Q%d?", i)
			}
			chat := newPressChat(choices("ix_q", qs...))
			chat.ask(t)
			synctest.Wait()

			mode := rapid.SampledFrom([]string{"press_then_complete", "crash_heal_press", "failed_resolve_after_ended", "new_card_after_pending"}).Draw(rt, "mode")
			switch mode {
			case "press_then_complete":
				for step := 0; step < qCount; step++ {
					btn := "o0"
					if step > 0 {
						btn = fmt.Sprintf("q%d_o0", step)
					}
					if rapid.Bool().Draw(rt, fmt.Sprintf("usePress%d", step)) {
						res := channelpace.Press(ctx, chat, assistantwire.ChannelPress{
							Channel: buttonChat, MessageID: "m1", Token: chat.cards[0].ask.Token, Button: btn, Action: "act",
						})
						if res.Status != "answered" {
							rt.Fatalf("step %d press status = %s, want answered", step, res.Status)
						}
					} else {
						taken, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding(buttonChat, "", 0, 0, 0),
							channel.Message{Text: "1"}, "1", "act", func(string) {}, nil)
						if !taken || err != nil {
							rt.Fatalf("step %d typed: taken=%v err=%v", step, taken, err)
						}
					}
					synctest.Wait()
				}
				if len(chat.given) != 1 || len(chat.given[0].Answers) != qCount {
					rt.Fatalf("final answers = %+v, want %d answers", chat.given, qCount)
				}

			case "crash_heal_press":
				chat.Lock()
				a := chat.asks[0]
				a.Answers = map[string]string{}
				for i := range qCount {
					a.Answers[qs[i]] = "Red"
				}
				a.Step = qCount
				chat.Unlock()
				btn := "o1"
				if qCount > 1 {
					btn = fmt.Sprintf("q%d_o1", qCount-1)
				}
				res := channelpace.Press(ctx, chat, assistantwire.ChannelPress{
					Channel: buttonChat, MessageID: "m1", Token: chat.cards[0].ask.Token, Button: btn, Action: "act",
				})
				synctest.Wait()
				if res.Status != "answered" {
					rt.Fatalf("post-crash press status = %s, want answered", res.Status)
				}
				if len(chat.given) != 1 || chat.given[0].Answers[qs[qCount-1]] != "Blue" {
					rt.Fatalf("post-crash answers = %+v", chat.given)
				}
				crashHealed++

			case "failed_resolve_after_ended":
				for step := 0; step < qCount-1; step++ {
					taken, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding(buttonChat, "", 0, 0, 0),
						channel.Message{Text: "1"}, "1", "act", func(string) {}, nil)
					if !taken || err != nil {
						rt.Fatalf("step %d failed: %v", step, err)
					}
					synctest.Wait()
				}
				askPtr := chat.asks[0]
				ix := chat.up[0]
				failChat := &occurrenceRaceChat{
					askChat: chat.askChat,
					onResolve: func(*time.Time) (assistantwire.InteractionResolveReceipt, error) {
						chat.mu.Lock()
						chat.up = nil
						chat.mu.Unlock()
						channelpace.InteractionEnded(ctx, chat, ix, "Ended", false)
						return assistantwire.InteractionResolveReceipt{}, errors.New("offline")
					},
				}
				chat.askChat.pending = map[string]time.Time{"ix_q": ix.CreatedAt}
				if _, err := channelpace.AnswerAsk(ctx, failChat, channelpace.NewBinding(buttonChat, "", 0, 0, 0),
					channel.Message{Text: "2"}, "2", "act", func(string) {}, nil); err == nil {
					rt.Fatal("expected resolve error")
				}
				synctest.Wait()
				if len(chat.asks) != 0 || askPtr.Step != qCount {
					rt.Fatalf("after failed resolve on ended ask: asks=%d step=%d want 0 and %d", len(chat.asks), askPtr.Step, qCount)
				}
				removedFailProtected++

			case "new_card_after_pending":
				// Advance to final step first, then let a brand-new card arrive after PendingIDs.
				for step := 0; step < qCount-1; step++ {
					taken, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding(buttonChat, "", 0, 0, 0),
						channel.Message{Text: "1"}, "1", "act", func(string) {}, nil)
					if !taken || err != nil {
						rt.Fatalf("step %d failed: %v", step, err)
					}
					synctest.Wait()
				}
				newCard := permission("ix_new")
				newCard.CreatedAt = chat.now.Add(time.Second)
				chat.looked = func() {
					chat.mu.Lock()
					chat.up = append(chat.up, newCard)
					chat.mu.Unlock()
					channelpace.AskInChannel(ctx, chat, buttonChat, newCard)
				}
				taken, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding(buttonChat, "", 0, 0, 0),
					channel.Message{Text: "2"}, "2", "act", func(string) {}, nil)
				synctest.Wait()
				if !taken || err != nil {
					rt.Fatalf("final typed answer failed: taken=%v err=%v", taken, err)
				}
				if len(chat.given) != 1 || chat.givenTo[0].ID != "ix_q" {
					rt.Fatalf("wrong card answered: %+v", chat.givenTo)
				}
				if len(chat.asks) != 1 || chat.asks[0].ID != "ix_new" {
					rt.Fatalf("newly arrived card dropped: %+v", chat.asks)
				}
				postSnapshotPreserved++
			}

			// Every sent button card must be edited at most once.
			editCounts := map[string]int{}
			for _, e := range chat.edits {
				msgID, _, _ := strings.Cut(e, ":")
				editCounts[msgID]++
				if editCounts[msgID] > 1 {
					rt.Fatalf("card %s edited %d times: %q", msgID, editCounts[msgID], chat.edits)
				}
			}
		})
	})

	if crashHealed == 0 || removedFailProtected == 0 || postSnapshotPreserved == 0 {
		t.Fatalf("insufficient lifecycle coverage: crashHealed=%d removedFail=%d postSnapshot=%d",
			crashHealed, removedFailProtected, postSnapshotPreserved)
	}
}
