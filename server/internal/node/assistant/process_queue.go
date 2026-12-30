package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// QueueTexts is what a queue shows of its messages, in order.
func QueueTexts(q []agentexec.ProcessInput) []string {
	if len(q) == 0 {
		return nil
	}
	out := make([]string, len(q))
	for i, w := range q {
		out[i] = w.Text
	}
	return out
}

func queueImages(q []agentexec.ProcessInput) [][]proto.Image {
	if !slices.ContainsFunc(q, func(w agentexec.ProcessInput) bool { return len(w.Images) > 0 }) {
		return nil
	}
	out := make([][]proto.Image, len(q))
	for i, w := range q {
		out[i] = w.Images
	}
	return out
}

// QueueChanged says that keep was chosen on another queue than now. An app that names none (nil) is not checked.
func QueueChanged(expected, now []string) bool {
	return expected != nil && !slices.Equal(expected, now)
}

// QueueChangedRefusal answers an edit chosen on another queue. The hub words it by its reason.
func QueueChangedRefusal() error {
	return queueRefusal("queue_changed", "the queue changed meanwhile: look again", map[string]any{"reason": "queue_changed"})
}

// EditQueue leaves the messages keep names waiting for Claude Code, in that order, and takes the others out. keep indexes
// the queue as listed, which has to be expected when the app names one. edited: the queue may be another now. Its caller
// lets no message in meanwhile, and nothing take p or let it go: between the last cancel and the first write again
// nothing is queued, and p may look settled.
func (p *Process) EditQueue(ctx context.Context, keep []int, expected []string) (answer proto.QueueEdit, edited bool, err error) {
	queue := p.Queued()
	if len(queue) == 0 {
		return answer, false, queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	answer = proto.QueueEdit{Queue: QueueTexts(queue), Images: queueImages(queue)}
	if QueueChanged(expected, answer.Queue) {
		return answer, false, QueueChangedRefusal()
	}
	seen := map[int]bool{}
	for _, k := range keep {
		if k < 0 || k >= len(queue) || seen[k] {
			return answer, false, queueRefusal("queue_changed", "the queue changed meanwhile: look again", nil)
		}
		seen[k] = true
	}
	same := 0 // kept where they are
	for same < len(keep) && keep[same] == same {
		same++
	}
	moved := !slices.IsSorted(keep[same:]) // else only the ones left out go
	cancelled := map[int]bool{}
	taken := false
	for i := same; i < len(queue); i++ {
		if !moved && seen[i] {
			continue
		}
		ok, cancelErr := p.CancelQueued(ctx, string(queue[i].ID))
		if cancelErr != nil {
			err = cancelErr
			break
		}
		cancelled[i] = ok
		edited = edited || ok
		taken = taken || !ok && !seen[i]
	}
	if moved {
		for _, i := range keep[same:] {
			if !cancelled[i] {
				continue // it went in already: never twice
			}
			if writeErr := p.WriteQueuedAgain(queue[i]); writeErr != nil {
				if err == nil {
					err = writeErr
				}
				break
			}
			edited = true
		}
	}
	if err != nil {
		return answer, edited, err
	}
	if taken {
		err = queueRefusal("queue_taken", "Persona has taken that message in already", nil)
	}
	return answer, true, err
}

// CancelSupervision takes back the supervision messages Claude Code has not started, and tells how many.
func (p *Process) CancelSupervision(ctx context.Context) (cancelled int, err error) {
	if !p.Alive() || p.start.Agent != "claude" {
		return 0, nil
	}
	for _, w := range p.SupervisionInputs() {
		ok, err := p.CancelQueued(ctx, string(w.ID))
		if err != nil {
			return cancelled, err
		}
		if ok {
			cancelled++
		}
	}
	return cancelled, nil
}

// WriteUrgent writes in ahead of the messages that wait, but behind the urgent ones, and those it passed again behind it.
// requeued: other messages had to move for it.
func (p *Process) WriteUrgent(ctx context.Context, in agentexec.ProcessInput) (requeued bool, err error) {
	in.Urgent = true
	queue := p.Queued()
	first := slices.IndexFunc(queue, func(w agentexec.ProcessInput) bool { return !w.Urgent })
	if first < 0 {
		return false, p.WriteInput(in)
	}
	var displaced []agentexec.ProcessInput
	for _, w := range queue[first:] {
		ok, err := p.CancelQueued(ctx, string(w.ID))
		if err != nil {
			p.writeAllAgain(displaced)
			return false, err
		}
		if ok {
			displaced = append(displaced, w)
		}
	}
	if err := p.WriteInput(in); err != nil {
		p.writeAllAgain(displaced)
		return false, err
	}
	for _, err := range p.writeAllAgain(displaced) {
		if owner := p.Owner(); owner != nil {
			owner.AssistantLog("assistant %s: re-queue displaced normal input: %v", shortID(p.ID()), err)
		}
	}
	return true, nil
}

// writeAllAgain puts messages that were taken out back into the queue, as many as go in.
func (p *Process) writeAllAgain(messages []agentexec.ProcessInput) (failed []error) {
	for _, w := range messages {
		if err := p.WriteQueuedAgain(w); err != nil {
			failed = append(failed, err)
		}
	}
	return failed
}
