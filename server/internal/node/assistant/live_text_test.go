package assistant

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"pgregory.net/rapid"
)

// liveProc is one process of the conversation: said is its answer so far.
type liveProc struct {
	*Process
	name, said string
	exited     bool
	outlived   bool // the conversation ran a later process
}

func newLiveProc(name string) *liveProc {
	return &liveProc{Process: newProcess(agentexec.ProcessStart{ID: liveID, Agent: "claude"}), name: name}
}

// show notes that text of p's goes out.
func (p *liveProc) show(text string) {
	if text != "" {
		p.deltaSent = text
	}
}

// liveConversation is the conversation on a resident node, the text its clients see, and the processes it ever had.
type liveConversation struct {
	now  seated
	out  *sessionexec.Output
	last *liveProc // that had it
}

const liveID = "conversation"

func (c *liveConversation) publish(p *liveProc) {
	if !p.exited {
		c.now.Publish(p.Process)
		if c.last != nil {
			c.last.outlived = true
		}
		c.last = p
	}
}

// send goes out on the connection at: the present one, or one that has ended meanwhile.
func (c *liveConversation) send(at seated, p *liveProc, text string) {
	p.show(text)
	if at.Shows(p.Process, text) {
		c.out.RememberDelta(liveID, text)
	}
}

// However starts, starts that end before they are published, words, late sends, turn ends, exits and reconnects of one
// conversation's processes follow each other: an exited process is in no table, only the present process's words appear,
// nothing an earlier one sends changes them once there are any, nor after the present one is gone too, and a clear with
// nobody else's words up always clears.
func TestLiveTextFollowsTheConversationsProcess(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := newTestResident()
		c := &liveConversation{now: seatAt(r, "now"), out: &sessionexec.Output{}}
		var procs []*liveProc
		var current *liveProc
		ended := seatAt(r, "ended") // a connection that handed its conversations over
		steps := []string{"start", "start that exits first", "say", "clear", "say on the old connection", "clear on the old connection", "exit", "reconnect"}
		for i, step := range rapid.SliceOfN(rapid.SampledFrom(steps), 1, 40).Draw(rt, "steps") {
			before := c.out.Delta(liveID)
			if step == "start" || step == "start that exits first" {
				p := newLiveProc(fmt.Sprintf("p%d:", i))
				p.exited = step != "start"
				procs = append(procs, p)
				c.publish(p)
				if !p.exited {
					current = p
				}
			} else if step == "reconnect" {
				c.now.HandOver()
				c.now = seatAt(r, "next")
				c.now.TakeOver()
			} else if len(procs) > 0 {
				p := rapid.SampledFrom(procs).Draw(rt, "process")
				others := current != nil && current != p // the conversation runs another process
				on := c.now
				switch step {
				case "say on the old connection", "clear on the old connection":
					on = ended
				case "exit":
					p.exited = true
					c.now.owner.ForgetProc(liveID, p.Process)
					c.now.Forget(p.Process, false)
					if current == p {
						current = nil
					}
					others = current != nil
				}
				text := ""
				if step == "say" || step == "say on the old connection" {
					p.said += "."
					text = p.name + p.said
				}
				c.send(on, p, text)
				after := c.out.Delta(liveID)
				switch {
				case others && (current.HasShownText() || text != ""):
					if after != before {
						rt.Fatalf("step %d, %s by %s: %q became %q while %s has the conversation", i, step, p.name, before, after, current.name)
					}
				case p.outlived && text != "":
					if after != before {
						rt.Fatalf("step %d, %s by %s: %q became %q though the conversation went on in another process", i, step, p.name, before, after)
					}
				case after != text:
					rt.Fatalf("step %d, %s by %s: shown %q, want %q", i, step, p.name, after, text)
				}
			}
			inView := c.now.owner.Session(liveID)
			var want *Process
			if current != nil {
				want = current.Process
			}
			if inKept, _ := r.kept.Get(liveID); inView != want || inKept != want {
				rt.Fatalf("step %d, %s: the tables hold %p and %p, want %p", i, step, inView, inKept, want)
			}
		}
	})
}

// Someone stops an answer halfway and sends the next message at once: the stopped process exits only after the next one
// has the conversation. Its clear goes out as long as that one is silent, or the half answer would stand under the new
// message until its first word; from that word on the clear is dropped.
func TestAHalfAnswerIsClearedUntilTheNextProcessSpeaks(t *testing.T) {
	at := seatAt(nil, "only")
	stopped, next := newLiveProc("stopped"), newLiveProc("next")
	at.Publish(stopped.Process)
	stopped.show("half")
	at.owner.ForgetProc(liveID, stopped.Process)
	at.Publish(next.Process)
	if !at.Shows(stopped.Process, "") {
		t.Error("the half answer stays under the new message")
	}
	if at.Shows(stopped.Process, "half") {
		t.Error("the stopped process writes under the new message")
	}
	next.show("new")
	if at.Shows(stopped.Process, "") {
		t.Error("the stopped process's exit takes the new answer down")
	}
}

// A connection hands over as its context ends and again as Serve returns, by then with nothing left. The process that had
// the conversation last is still known after that: its late words do not appear once a later one had the conversation.
func TestLateTextStaysOutAfterARepeatedHandOver(t *testing.T) {
	r := newTestResident()
	first, next := seatAt(r, "first"), seatAt(r, "next")
	ended := func(s seated, name string) *liveProc {
		p := newLiveProc(name)
		s.Publish(p.Process)
		s.owner.ForgetProc(liveID, p.Process)
		s.Forget(p.Process, false)
		return p
	}
	earlier := ended(first, "earlier")
	first.HandOver()
	first.HandOver()
	next.TakeOver()
	ended(next, "later")
	if next.Shows(earlier.Process, "late words") {
		t.Fatal("the words of the process before last appear")
	}
}
