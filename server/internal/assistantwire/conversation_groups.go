package assistantwire

// ConversationGroup is one group of Persona chats in the sidebar (#25940): a tag the user groups by and its color. A
// chat is in the group exactly when it carries the tag; a chat carrying several group tags is in the first of them in
// the list's order (convtags.GroupOf).
type ConversationGroup struct {
	Tag   string `json:"tag"`
	Color string `json:"color"`
}

// ConversationGroupColors are the colors a group may take, named as the web's --hue-* tokens, in the order the clients
// show them. A group without one takes the first one no other group has, starting from the second (convtags).
var ConversationGroupColors = []string{"gray", "blue", "green", "amber", "orange", "pink", "purple", "teal"}

// The routes that change conversation groups (#25940); the order and the colors are written with PUT /api/v1/assistant.
const (
	RouteConversationGroup       = "PUT /api/v1/assistant/conversations/{id}/group"
	RouteConversationGroupRename = "POST /api/v1/assistant/conversation-groups/rename"
)

func init() { Routes = append(Routes, RouteConversationGroup, RouteConversationGroupRename) }

// ConversationGroupMove is RouteConversationGroup's body: the group the chat goes into ("" takes it out of its group)
// and, for a group that does not exist yet, its color ("" takes the next free one).
type ConversationGroupMove struct {
	Group string `json:"group"`
	Color string `json:"color,omitempty"`
}

// ConversationGroupRename is RouteConversationGroupRename's body.
type ConversationGroupRename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ConversationGroupAnswer is what RouteConversationGroup and RouteConversationGroupRename answer: whether anything
// changed (moving a chat into the group it is in changes nothing).
type ConversationGroupAnswer struct {
	OK      bool `json:"ok"`
	Changed bool `json:"changed"`
}
