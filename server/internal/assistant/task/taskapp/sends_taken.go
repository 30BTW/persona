package taskapp

import (
	"slices"
	"sync"
	"time"
)

// TakenSends is when the node took each noted send that is out: a send of more to a task's agent is noted before it
// goes (Out), its computer answers (Took), and only after the bookkeeping of that answer, which waits for locks and
// writes, is the send's outcome settled (Done). What the send's supervisor dealt with is what the agent said before
// its computer took the message, so that moment is kept here and not read off the clock when the bookkeeping is over:
// a report the agent's new turn makes meanwhile is not from before the message (#48903). The zero value is ready.
type TakenSends struct {
	mu  sync.Mutex
	out map[[2]string][]*TakenSend
}

// TakenSend is one noted send that is out. A nil TakenSend was never noted as out: Done answers with the time it is
// asked at.
type TakenSend struct {
	owner *TakenSends
	agent [2]string
	noted time.Time // when it was noted, before it went: no later than its computer can have taken it
	at    time.Time
}

// Out notes at at that a send to session on machine is about to go.
func (t *TakenSends) Out(machine, session string, at time.Time) *TakenSend {
	s := &TakenSend{owner: t, agent: [2]string{machine, session}, noted: at}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.out == nil {
		t.out = map[[2]string][]*TakenSend{}
	}
	t.out[s.agent] = append(t.out[s.agent], s)
	return s
}

// Took notes that machine answered a call with params at at without an error, when that call brought an agent a
// message: a session send, which names the session under session_id, or the start that resumes a stopped agent with
// the message as its first prompt (ResumeParams: resume_session_id and prompt, #49047). A start without a prompt
// brought nothing: the message follows in a send of its own, whose answer is the moment. Every send to that agent
// that is out and has no such moment yet was taken then. Two sends to one agent that are out together both get the
// earlier answer's moment, which never makes a cutoff later than it is.
func (t *TakenSends) Took(machine string, params any, at time.Time) {
	p, _ := params.(map[string]any)
	session, _ := p["session_id"].(string)
	if prompt, _ := p["prompt"].(string); session == "" && prompt != "" {
		session, _ = p["resume_session_id"].(string)
	}
	if session == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.out[[2]string{machine, session}] {
		if s.at.IsZero() {
			s.at = at
		}
	}
}

// Done is the end of a noted send: it is out no longer, and the answer is when its computer took it. When no answer
// without an error was heard (it failed, or its answer was lost and it was found delivered another way), that is
// when it was noted: its computer cannot have taken it earlier, and a later moment would count what the agent said
// since as said before the message (#49047). now is the answer for a send that was never noted.
func (s *TakenSend) Done(now time.Time) time.Time {
	if s == nil {
		return now
	}
	t := s.owner
	t.mu.Lock()
	defer t.mu.Unlock()
	if left := slices.DeleteFunc(t.out[s.agent], func(o *TakenSend) bool { return o == s }); len(left) == 0 {
		delete(t.out, s.agent)
	} else {
		t.out[s.agent] = left
	}
	switch {
	case !s.at.IsZero():
		return s.at
	case !s.noted.IsZero():
		return s.noted
	}
	return now
}
