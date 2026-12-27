package recordingext

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"pgregory.net/rapid"
)

// Whatever happens to a meeting and in whatever order, it has one room, the room is given each line once at most and
// none is passed over in silence, and nothing starts a turn there while Persona does not attend, or once the meeting
// is over for the room or deleted. What is expected is kept here, not asked of the program.
func TestAMeetingsRoomLifecycle(t *testing.T) {
	rapid.Check(t, func(r *rapid.T) {
		x := newRoomTest(t, rapid.SampledFrom([]string{"notes", "listener", "participant", ""}).Draw(r, "role"))
		var (
			attends = x.host.stored(botMeeting).attended()
			endedAt time.Time // the first upload that said so
			whole   bool      // … and that it is complete
			deleted bool
			closed  bool      // the room was seen ended
			closing time.Time // its end was seen to have begun
			checked int
			given   = map[int]int{}
			lost    = map[int]bool{} // in a batch that did not go, and nobody could say so
			last    time.Time        // the last batch that was not the end's
			first   = map[string]string{}
		)
		check := func() {
			calls := x.host.calls("")
			for _, c := range calls[checked:] {
				switch {
				case !attends:
					r.Fatalf("%s %s although Persona does not attend", c.kind, c.id)
				case deleted:
					r.Fatalf("%s %s although the recording is deleted", c.kind, c.id)
				case closed:
					r.Fatalf("%s %s although the room's meeting is over", c.kind, c.id)
				case !closing.IsZero() && c.at.Sub(closing) >= 3*time.Minute:
					r.Fatalf("%s %s %v after the end batch was due", c.kind, c.id, c.at.Sub(closing))
				case !endedAt.IsZero() && whole && c.kind != "send":
					r.Fatalf("%s after the meeting's end", c.kind)
				}
				if !c.noted && (c.kind == "ensure" || strings.HasPrefix(c.id, "feed-")) {
					r.Fatalf("%s %s before it was stored", c.kind, c.id)
				}
				if c.busy && c.kind != "ensure" {
					r.Fatalf("%s %s into a working room", c.kind, c.id)
				}
				if before, again := first[c.id]; again && c.kind == "send" && !slices.Equal(linesIn(before), linesIn(c.text)) {
					r.Fatalf("message %s was sent with other lines: %q, then %q", c.id, before, c.text)
				}
				first[c.id] = c.text
				if !strings.HasPrefix(c.id, "feed-") {
					continue
				}
				for _, n := range linesIn(c.text) {
					if c.went {
						given[n]++
					}
					if given[n] > 1 {
						r.Fatalf("line %d was given again by %s", n, c.id)
					}
					lost[n] = lost[n] || c.lost
				}
				if c.went && !strings.HasSuffix(c.id, "-end") {
					if gap := c.at.Sub(last); gap < 2*time.Minute {
						r.Fatalf("batch %s came %v after the one before", c.id, gap)
					}
					last = c.at
				}
			}
			checked = len(calls)
			room := x.room()
			if closed = closed || room.State == "ended"; closing.IsZero() {
				closing = room.EndingAt
			}
			if n := len(x.host.rooms); n > 1 {
				r.Fatalf("%d rooms", n)
			}
			if made := x.host.rooms[botMeeting]; room.State == "ready" && (room.SessionID != made.session || room.MachineID != made.machine) {
				r.Fatalf("registered %s on %s, the room is %+v", room.SessionID, room.MachineID, made)
			}
		}
		changeable := func() {
			if deleted || !endedAt.IsZero() || x.host.storeDown {
				r.Skip("over")
			}
		}
		r.Repeat(map[string]func(*rapid.T){
			"": func(*rapid.T) { check() },
			"say": func(r *rapid.T) {
				changeable()
				x.say(rapid.IntRange(1, 3).Draw(r, "lines"))
			},
			"time passes": func(r *rapid.T) {
				x.wait(rapid.SampledFrom([]time.Duration{5 * time.Second, 20 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute}).Draw(r, "for"))
			},
			"the turn ends": func(*rapid.T) { x.host.turnEnds() },
			"restart": func(*rapid.T) {
				x.host.set(func() { x.host.storeDown, x.host.downAfter = false, false })
				x.restart()
			},
			"dies once the next message went": func(*rapid.T) { x.host.set(func() { x.host.downAfter = true }) },
			"the next message": func(r *rapid.T) {
				outcome := rapid.SampledFrom([]string{"not_sent", "unknown", "lost"}).Draw(r, "is")
				x.host.set(func() { x.host.outcome = outcome })
			},
			"an answer is lost": func(*rapid.T) { x.host.set(func() { x.host.lose = true }) },
			"the assistant moves": func(r *rapid.T) {
				x.host.set(func() { x.host.machine = rapid.SampledFrom([]string{"m1", "m2"}).Draw(r, "to") })
			},
			"the computer": func(r *rapid.T) {
				off := rapid.Bool().Draw(r, "offline")
				x.host.set(func() { x.host.offline = off })
			},
			"the role": func(r *rapid.T) {
				changeable()
				role := rapid.SampledFrom([]string{"notes", "listener", "participant", "", "off"}).Draw(r, "is")
				x.upload(role, nil)
				attends = role != "" && role != "off"
			},
			"the meeting ends": func(r *rapid.T) {
				changeable()
				whole, endedAt = rapid.Bool().Draw(r, "complete"), x.now()
				role := "off"
				if attends {
					role = "listener"
				}
				x.upload(role, map[string]any{"ended_at": x.now().UTC().Format(time.RFC3339), "complete": whole})
				x.looks() // within seconds
			},
			"deleted": func(r *rapid.T) {
				if rapid.IntRange(0, 9).Draw(r, "rarely") > 0 {
					r.Skip()
				}
				x.host.captureHost.mu.Lock()
				delete(x.host.recs, kbdoc.DomainID(botMeeting))
				x.host.captureHost.mu.Unlock()
				deleted = true
			},
		})
		if deleted {
			x.restart()
			x.app.kickRoom(botMeeting)
			if x.looks(); len(x.app.looks.due) != 0 {
				r.Fatal("a deleted recording is looked at again")
			}
			check()
			return
		}
		// Everything works again: what is left comes through.
		x.host.set(func() {
			x.host.storeDown, x.host.downAfter, x.host.lose, x.host.outcome, x.host.offline = false, false, false, "", false
		})
		x.restart()
		for range 40 {
			x.wait(20 * time.Second)
			x.host.turnEnds()
			check()
		}
		room := x.room()
		if !endedAt.IsZero() {
			if room.State != "ended" && room.State != "none" {
				r.Fatalf("the room is %s %v after the end", room.State, x.now().Sub(endedAt))
			}
			return
		}
		if !attends {
			return
		}
		if room.State != "ready" {
			r.Fatalf("the room is %s (%s), want ready", room.State, room.Problem)
		}
		for n := range x.lines {
			if given[n] == 0 && !lost[n] {
				r.Fatalf("line %d was never given", n)
			}
		}
	})
}

// Shared documents come, change and cannot go in any order. The room is given each version once at most and never an older
// one after a newer. One that failed three times in a row lets everything else go first. In the end the room has the last
// version of each. What is expected is kept here, not asked of the program.
func TestSharedDocumentsReachTheRoom(t *testing.T) {
	type document struct {
		contents []string
		had      int // how many of them the room has been given, by the last one it got
		changed  time.Time
	}
	rapid.Check(t, func(r *rapid.T) {
		x := newRoomTest(t, "listener")
		x.ready()
		var (
			docs    = map[string]*document{}
			fails   = map[string]int{}  // of a message in a row, since the program started
			went    = map[string]bool{} // by message
			attends = true
			checked int
			given   = map[int]bool{}
			batch   time.Time // the last one
		)
		// of tells the document and which of its contents a message has.
		of := func(c roomCall) (string, int) {
			for id, d := range docs {
				for n, content := range d.contents {
					if strings.Contains(c.text, content) {
						return id, n + 1
					}
				}
			}
			r.Fatalf("%s has no document: %s", c.id, c.text)
			return "", 0
		}
		check := func() {
			calls := x.host.calls("send")
			for i, c := range calls {
				if i < checked {
					continue
				}
				if strings.HasPrefix(c.id, "feed-") {
					for _, n := range linesIn(c.text) {
						given[n] = given[n] || c.went
					}
					batch = c.at // also when it was only asked about again: the next one is counted from the answer
					continue
				}
				if !strings.HasPrefix(c.id, "artifact-") {
					continue
				}
				if !attends {
					r.Fatalf("%s although Persona does not attend", c.id)
				}
				id, version := of(c)
				if c.went {
					if went[c.id] || version <= docs[id].had {
						r.Fatalf("%s: version %d of %s, the room has %d", c.id, version, id, docs[id].had)
					}
					went[c.id], docs[id].had = true, version
				}
				var state string
				dead := false // the program could note nothing any more, and does nothing until it starts again
				if x.host.set(func() { state, dead = x.host.ids[c.id], x.host.storeDown }); state == "sent" {
					delete(fails, c.id)
					continue
				}
				if fails[c.id]++; fails[c.id] < 3 || dead {
					continue
				}
				// It holds nothing back any more: a batch that is due goes at the same look …
				due := false
				for n := range x.lines {
					due = due || !given[n]
				}
				if next := i + 1; due && c.at.Sub(batch) >= 2*time.Minute &&
					(next == len(calls) || !strings.HasPrefix(calls[next].id, "feed-") || !calls[next].at.Equal(c.at)) {
					r.Fatalf("a batch is due and waits for %s, which failed %d times", c.id, fails[c.id])
				}
				// … and it is not tried before a document that failed less.
				for other, d := range docs {
					msg := fmt.Sprintf("artifact-%s-%d-v%d", botMeeting, slices.Index([]string{"d1", "d2", "d3"}, other)+1, len(d.contents))
					if fails[c.id] > 3 && other != id && d.had == 0 && fails[msg] == 0 && !went[msg] && c.at.After(d.changed) {
						r.Fatalf("%s failed %d times and goes before %s", c.id, fails[c.id], other)
					}
				}
			}
			checked = len(calls)
		}
		up := func() {
			if x.host.storeDown {
				r.Skip("down")
			}
		}
		r.Repeat(map[string]func(*rapid.T){
			"": func(*rapid.T) { check() },
			"shared": func(r *rapid.T) {
				up()
				// The number the meeting gives a document is the order it came in, so the next new one is the next id.
				id := fmt.Sprintf("d%d", rapid.IntRange(1, min(len(docs)+1, 3)).Draw(r, "document"))
				if docs[id] == nil {
					docs[id] = &document{}
				}
				d := docs[id]
				d.contents, d.changed = append(d.contents, fmt.Sprintf("content %s.%d.", id, len(d.contents)+1)), x.now()
				x.share(id, d.contents[len(d.contents)-1])
			},
			"shared once more": func(r *rapid.T) {
				up()
				if len(docs) > 0 {
					id := fmt.Sprintf("d%d", rapid.IntRange(1, len(docs)).Draw(r, "document"))
					x.share(id, docs[id].contents[len(docs[id].contents)-1])
				}
			},
			"say": func(*rapid.T) {
				if up(); attends {
					x.say(1)
				}
			},
			"a look": func(*rapid.T) { x.looksFor(1) },
			"minutes pass": func(r *rapid.T) {
				x.wait(rapid.SampledFrom([]time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute}).Draw(r, "for"))
				x.host.turnEnds()
			},
			"the next document": func(r *rapid.T) {
				outcome := rapid.SampledFrom([]string{"not_sent", "unknown"}).Draw(r, "is")
				x.host.set(func() { x.host.docs = outcome })
			},
			"one cannot go": func(r *rapid.T) {
				blocked := rapid.SampledFrom([]string{"", "1-", "2-"}).Draw(r, "is")
				x.host.set(func() {
					if x.host.blocked = blocked; blocked != "" {
						x.host.blocked = "artifact-" + botMeeting + "-" + blocked
					}
				})
			},
			"dies once the next message went": func(*rapid.T) { x.host.set(func() { x.host.downAfter = true }) },
			"restart": func(*rapid.T) {
				check()
				x.host.set(func() { x.host.storeDown, x.host.downAfter = false, false })
				x.restart()
				clear(fails)
			},
			"the role": func(r *rapid.T) {
				up()
				check()
				attends = rapid.Bool().Draw(r, "attends")
				role := "off"
				if attends {
					role = "listener"
				}
				x.upload(role, nil)
			},
		})
		x.host.set(func() { x.host.storeDown, x.host.downAfter, x.host.docs, x.host.blocked = false, false, "", "" })
		x.restart()
		clear(fails)
		x.upload("listener", nil)
		attends = true
		for range 20 {
			x.looksFor(1)
			check()
		}
		for id, d := range docs {
			if d.had != len(d.contents) {
				r.Fatalf("the room has version %d of %s, want %d", d.had, id, len(d.contents))
			}
		}
	})
}
