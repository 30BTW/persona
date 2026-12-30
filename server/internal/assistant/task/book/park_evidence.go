package book

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// ParkEvidence records the supervisor's source-backed account of an external wait. It is not a provider receipt
// fetched by the hub: the supervisor must inspect the linked source before recording it. nil means a legacy park
// without recorded evidence, not a verified contact. RecordedBy is set by task_review, never trusted from its input.
type ParkEvidence struct {
	Kind   string     `json:"kind"`
	Watch  *ParkWatch `json:"watch,omitempty"`
	Target string     `json:"target"`
	URL    string     `json:"url,omitempty"`
	Wake   string     `json:"wake"`
	// NextActor is required on admission. Old reviews can have typed evidence without it.
	NextActor string `json:"next_actor,omitempty"`
	// WatchFallback records a timed recheck whose command watch required approval.
	WatchFallback assistantwire.WatchFallbackReason `json:"watch_fallback,omitempty"`
	// InteractionID names an existing pending owner request.
	InteractionID string                        `json:"interaction_id,omitempty"`
	Deploy        *ParkDeployment               `json:"deploy_contains,omitempty"`
	PREvent       string                        `json:"pr_event,omitempty"`
	Contact       *ParkContact                  `json:"contact,omitempty"`
	Ready         bool                          `json:"ready,omitempty"`
	RecordedBy    string                        `json:"recorded_by,omitempty"`
	Reply         *connectorwire.LarkReplyWatch `json:"reply,omitempty"`
	WakeOn        *schedule.TaskWakeOn          `json:"wake_on,omitempty"`
	// SupervisorInitiated marks an explicit supervisor park (#33522); automatic parks keep the strict #15578 rule. Transient.
	SupervisorInitiated bool `json:"-"`
}

func (e *ParkEvidence) IsScheduledRecheck() bool {
	return e != nil && e.WatchFallback == assistantwire.WatchFallbackApprovalRequired
}

// ParkContact names an already sent request, not a draft, a proposed reminder or a send whose outcome is unknown.
type ParkContact struct {
	Channel string    `json:"channel"`
	URL     string    `json:"url"`
	Sender  string    `json:"sender"`
	SentAt  time.Time `json:"sent_at"`
	Request string    `json:"request"`
	Status  string    `json:"status"`
}

func (e *ParkEvidence) Clone() *ParkEvidence {
	if e == nil {
		return nil
	}
	out := *e
	if e.Watch != nil {
		w := *e.Watch
		w.MatchAny = slices.Clone(w.MatchAny)
		out.Watch = &w
	}
	out.WakeOn = e.WakeOn.Clone()
	if e.Contact != nil {
		c := *e.Contact
		out.Contact = &c
	}
	if e.Deploy != nil {
		d := *e.Deploy
		out.Deploy = &d
	}
	if e.Reply != nil {
		w := *e.Reply
		out.Reply = &w
	}
	return &out
}
