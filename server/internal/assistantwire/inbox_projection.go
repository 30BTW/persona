package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// InboxItemProjection carries live associations and binding options on Inbox reads.
type InboxItemProjection struct {
	LinkedTasks         []InboxLinkedTask         `json:"linked_tasks,omitempty"`
	LinkedPersonalTodos []InboxLinkedPersonalTodo `json:"linked_personal_todos,omitempty"`
	ExternalEntities    []InboxExternalEntity     `json:"external_entities,omitempty"`
}

// InboxTaskVia identifies the association that is displayed for a linked task.
type InboxTaskVia string

const (
	InboxTaskViaLink    InboxTaskVia = "link"
	InboxTaskViaEntity  InboxTaskVia = "entity"
	InboxTaskViaForward InboxTaskVia = "forward"
	InboxTaskViaAgent   InboxTaskVia = "agent"
)

type InboxLinkedTask struct {
	ID        TaskID            `json:"id"`
	Title     TaskTitle         `json:"title"`
	Phase     CoreTaskPhase     `json:"phase"`
	Via       InboxTaskVia      `json:"via"`
	BindingID ExternalBindingID `json:"binding_id,omitempty"`
	Following bool              `json:"following,omitempty"`
}

type InboxLinkedPersonalTodo struct {
	ID    wireids.TodoID `json:"id"`
	Title string         `json:"title"`
	Done  bool           `json:"done"`
}

// InboxEntityDeliveryRoute previews where follow-up for a bindable entity will go.
type InboxEntityDeliveryRoute string

const (
	InboxEntityAgentIfLive     InboxEntityDeliveryRoute = "agent_if_live"
	InboxEntitySupervisorFirst InboxEntityDeliveryRoute = "supervisor_first"
)

type InboxExternalEntity struct {
	Ref           ExternalRef              `json:"ref"`
	Kind          ExternalRefKind          `json:"kind"`
	Label         string                   `json:"label"`
	DefaultBind   bool                     `json:"default_bind"`
	DeliveryRoute InboxEntityDeliveryRoute `json:"delivery_route"`
}
