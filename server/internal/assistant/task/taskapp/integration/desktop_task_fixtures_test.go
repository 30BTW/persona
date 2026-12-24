package integration_test

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// newService is assistant.New for this package's tests. When the hub is one of the shared fakes (it embeds
// resumeFakeHub), the owner approves, as in an app, the card a new task for an existing desktop chat waits on since
// #36086: these tests hand tasks to Codex app-server agents that Persona did not start (rr5Codex) to exercise what
// follows, not that decision, which relaypriority/integration tests. Every other card is left as it is.
func newService(opts assistant.Options) *assistant.Service {
	s := assistant.New(opts)
	if h, ok := opts.Hub.(interface{ resumeFake() *resumeFakeHub }); ok {
		ownerApprovesNewDesktopTasks(h.resumeFake(), s)
	}
	return s
}

func (h *resumeFakeHub) resumeFake() *resumeFakeHub { return h }

// ownerApprovesNewDesktopTasks has the owner approve new-desktop-task cards of s that reach h (newService).
func ownerApprovesNewDesktopTasks(h *resumeFakeHub, s *assistant.Service) {
	h.mu.Lock()
	h.ownerApproves = s
	h.mu.Unlock()
}

func (h *resumeFakeHub) approveNewDesktopTask(ix proto.Interaction) {
	h.mu.Lock()
	s := h.ownerApproves
	h.mu.Unlock()
	if s == nil || ix.ID == "" || !ix.OwnerProposal || !strings.Contains(ix.Reason, "send a new task to this existing desktop chat") {
		return
	}
	allow := true
	answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
	go func() {
		_, _ = s.Action(context.Background(), assistant.Action{Op: "answer", InteractionID: ix.ID, Answer: answer})
	}()
}

// sessionIn is the row named sid in a list a fake's devices give (Sessions), as a manager's devices answer session.get
// from the last list each node sent: #36086 looks a task's recipient up by its id before handing it the task.
func sessionIn(rows []proto.Session, _ bool, sid string) (proto.Session, bool) {
	for _, row := range rows {
		if row.SessionID == sid {
			return row, true
		}
	}
	return proto.Session{}, false
}
