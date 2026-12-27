// Package shaping turns a source subscription's recipe into a call's arguments, and the tool's answer into items
// (docs/extensions/subscriptions.md): the recipe's rules, its template variables and paths, its pagination, and each
// item's fields, id and content hash. It works on values alone, in the caller's goroutine: it calls no connector and
// keeps nothing (#44694). internal/subscriptions makes the calls, holds the tools to the read-only rule and keeps what
// is new.
//
//persona:layer library
package shaping

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Recipe is a pull recipe as the connector protocol defines it (#2037).
type Recipe = wire.ConnectorSubscriptionRecipe

// The codes of what cannot be shaped (Problem.Code).
const (
	CodeBadRecipe     = "bad_recipe"
	CodeBadArgs       = "bad_args"
	CodeNoList        = "no_list"
	CodeTextNeedsSnap = "text_needs_snapshot"
	CodePagination    = "invalid_pagination" // a cursor/page cannot make safe progress: the recipe must be edited
	CodeBadThing      = "bad_thing"          // a things recipe's answer has an item that is not an Inbox row
)

// Problem is a code and one English sentence. Clients localize the code; the sentence never carries source content.
type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Shape is what a result looked like: never a value.
type Shape struct {
	Type string   `json:"type"` // json or text
	Keys []string `json:"keys,omitempty"`
	// Arrays are the top-level keys whose values are lists: where items may be.
	Arrays []string `json:"arrays,omitempty"`
	Items  *int     `json:"items,omitempty"`
}

// PathValue is a leaf of the first item, for the field pickers.
type PathValue struct {
	Path    string `json:"path"`
	Example string `json:"example"`
}

// Item is one pulled item held for the destinations (subscription_items).
type Item struct {
	SubscriptionID string     `json:"-"`
	UID            string     `json:"uid"`
	Thread         string     `json:"thread,omitempty"`
	Title          string     `json:"title"`
	Sender         string     `json:"sender,omitempty"`
	Time           *time.Time `json:"time,omitempty"`
	Body           string     `json:"body,omitempty"`
	Link           string     `json:"link,omitempty"`
	DueDate        *time.Time `json:"due_date,omitempty"`
	Kind           string     `json:"kind"`
	Snapshot       bool       `json:"snapshot,omitempty"`
	// SenderID, Chat and ChatName say who and where for mutes and policies (deliverer.tags), not what the item says.
	SenderID string `json:"sender_id,omitempty"`
	Chat     string `json:"chat,omitempty"`
	ChatName string `json:"chat_name,omitempty"`
	// Seen: the item was seen in the source (#6176), when the pull that stored it or a later one read it so; never
	// turned off again.
	Seen bool `json:"seen,omitempty"`
	// ReplyTo says where a reply goes, for people (#6198): with it the row can be replied to (deliverer.replies).
	ReplyTo string `json:"reply_to,omitempty"`
	// Thing is a things recipe's row as the connector made it (#6296), handed to the Inbox as it is.
	Thing json.RawMessage `json:"thing,omitempty"`
}

// emptyObject is what a recipe's args default to.
var emptyObject = json.RawMessage(`{}`)
