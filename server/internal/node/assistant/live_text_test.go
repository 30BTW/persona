package assistant

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"pgregory.net/rapid"
)

// liveProc is one process of the conversation: said is its answer so far.
type liveProc struct {
	*Process
	name, said string
	exited     bool
}

func newLiveProc(name string) *liveProc {
	return &liveProc{Process: newProcess(agentexec.ProcessStart{}), name: name}
}

// show notes that text of p's goes out.
func (p *liveProc) show(text string) {
	if text != "" {
		p.deltaSent = text
	}
}

// liveConversation is the conversation's tables, the text its clients see, and the processes it ever had, wired the way
// the node wires them: a connection's own table, which a reconnect starts empty, over the process-long one.
type liveConversation struct {
	view *Owner
	kept *resident.Sessions[*Process]
	out  *sessionexec.Output
}

const liveID = "conversation"

func (c *liveConversation) publish(p *liveProc) {
	if !p.exited {
		c.view.Register(liveID, "", p.Process)
		c.kept.Set(liveID, p.Process)
	}
}

// send goes out on the connection whose table view is: the present one's, or one that has ended meanwhile.
func (c *liveConversation) send(view *Owner, p *liveProc, text string) {
	holder := view.Session(liveID)
	if holder == nil {
		holder, _ = c.kept.Get(liveID)
	}
	p.show(text)
	if !LiveTextOutdated(holder, p.Process, text, (*Process).HasShownText) {
		c.out.RememberDelta(liveID, text)
	}
}

// However starts, starts that end before they are published, words, late sends, turn ends, exits and reconnects of one
// conversation's processes follow each other: an exited process is in no table, only the present process's words appear,
// nothing an earlier one sends changes them once there are any, and a clear with nobody else's words up always clears.
func TestLiveTextFollowsTheConversationsProcess(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		c := &liveConversation{view: &Owner{}, kept: resident.NewSessions[*Process](), out: &sessionexec.Output{}}
		var procs []*liveProc
		var current *liveProc
		ended := &Owner{} // the table of a connection that handed its conversations over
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
				c.view.Drain()
				c.view = &Owner{}
				if p, ok := c.kept.Get(liveID); ok {
					c.view.Register(liveID, "", p)
				}
			} else if len(procs) > 0 {
				p := rapid.SampledFrom(procs).Draw(rt, "process")
				others := current != nil && current != p // the conversation runs another process
				view := c.view
				switch step {
				case "say on the old connection", "clear on the old connection":
					view = ended
				case "exit":
					p.exited = true
					c.view.ForgetProc(liveID, p.Process)
					c.kept.DeleteIf(liveID, p.Process)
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
				c.send(view, p, text)
				after := c.out.Delta(liveID)
				switch {
				case others && (current.HasShownText() || text != ""):
					if after != before {
						rt.Fatalf("step %d, %s by %s: %q became %q while %s has the conversation", i, step, p.name, before, after, current.name)
					}
				case after != text:
					rt.Fatalf("step %d, %s by %s: shown %q, want %q", i, step, p.name, after, text)
				}
			}
			inView := c.view.Session(liveID)
			var want *Process
			if current != nil {
				want = current.Process
			}
			if inKept, _ := c.kept.Get(liveID); inView != want || inKept != want {
				rt.Fatalf("step %d, %s: the tables hold %p and %p, want %p", i, step, inView, inKept, want)
			}
		}
	})
}

// Someone stops an answer halfway and sends the next message at once: the stopped process exits only after the next one
// has the conversation. Its clear goes out as long as that one is silent, or the half answer would stand under the new
// message until its first word; from that word on the clear is dropped.
func TestAHalfAnswerIsClearedUntilTheNextProcessSpeaks(t *testing.T) {
	stopped, next := newLiveProc("stopped"), newLiveProc("next")
	stopped.show("half")
	if LiveTextOutdated(next.Process, stopped.Process, "", (*Process).HasShownText) {
		t.Error("the half answer stays under the new message")
	}
	if !LiveTextOutdated(next.Process, stopped.Process, "half", (*Process).HasShownText) {
		t.Error("the stopped process writes under the new message")
	}
	next.show("new")
	if !LiveTextOutdated(next.Process, stopped.Process, "", (*Process).HasShownText) {
		t.Error("the stopped process's exit takes the new answer down")
	}
}
