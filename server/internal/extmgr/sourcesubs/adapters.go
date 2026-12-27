package sourcesubs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

// Connectors are the registered connectors as the subscriptions read them.
func (h Sources) Connectors() subscriptions.Connectors { return subscriptionConnectors{h} }

// subscriptionConnectors finds the registered connectors and the extension that brings each.
type subscriptionConnectors struct{ h Sources }

// info is c as subscriptions see it: its own status only (a list of every connector's would ask each of them).
func (sc subscriptionConnectors) info(ctx context.Context, c connector.Connector) subscriptions.ConnectorInfo {
	r := sc.h.host.Registry()
	status := connector.StatusOf(ctx, c)
	refused := status.LoginRefused || status.State == connector.StateNotSignedIn && slices.ContainsFunc(status.SyncHealth, func(health connectorwire.SyncHealth) bool {
		return health.State == connectorwire.SyncReconnect
	})
	out := subscriptions.ConnectorInfo{ID: c.ID(), Conn: c, Status: status.State, Enabled: r.Enabled(c.ID()), LoginRefused: refused,
		Direct: subscriptions.Direct{
			Inbox:   c.Manifest().Has(connector.CapInbox) && r.Feeds(c.ID(), connector.FeedInbox),
			Archive: c.Manifest().Has(connector.CapArchive) && r.Feeds(c.ID(), connector.FeedArchive),
		}}
	if sc.h.host.Blocked(c.ID()) {
		// Only the selected backing connector is paused. Per-subscription selections are fenced by ReadAllowed before
		// this connector's catalog or source bodies can be read.
		out.Enabled = false
	}
	out.Extension = sc.h.host.ExtensionOf(c)
	return out
}

func (sc subscriptionConnectors) Find(ctx context.Context, id string) (subscriptions.ConnectorInfo, bool) {
	c := sc.h.host.Registry().Get(id)
	if c == nil {
		return subscriptions.ConnectorInfo{}, false
	}
	return sc.info(ctx, c), true
}

// All is every registered connector without asking any for its status: the summary needs only who brings it.
func (sc subscriptionConnectors) All(ctx context.Context) []subscriptions.ConnectorInfo {
	var out []subscriptions.ConnectorInfo
	for _, c := range sc.h.host.Registry().All() {
		info := subscriptions.ConnectorInfo{ID: c.ID(), Conn: c, Enabled: sc.h.host.Registry().Enabled(c.ID()) && !sc.h.host.Blocked(c.ID())}
		info.Extension = sc.h.host.ExtensionOf(c)
		out = append(out, info)
	}
	return out
}

// Model drafts recipes.
func (h Sources) Model() subscriptions.Model { return subscriptionModel{h} }

// subscriptionModel makes the drafting calls on the purpose subscription.recipe, through the assistant
// (models.purpose_complete): the manager never holds a model's key.
type subscriptionModel struct{ h Sources }

// ModelInfo is what a model purpose runs on now, as the assistant resolves it (models.usable): not usable when
// it cannot be asked.
func (h Sources) ModelInfo(ctx context.Context, purpose string) subscriptions.ModelInfo {
	res, err := buswire.Call(ctx, h.host, assistantwire.ModelsUsableMethod,
		assistantwire.ModelsUsableParams{Purpose: purpose})
	if err != nil || !res.Usable {
		return subscriptions.ModelInfo{}
	}
	return subscriptions.ModelInfo{OK: true, Provider: res.Provider, Model: res.Model}
}

// ModelWait bounds one drafting call, its second try for the schema included.
const ModelWait = 60

func (m subscriptionModel) JSON(ctx context.Context, c subscriptions.ModelCall) (json.RawMessage, error) {
	turns := make([]assistantwire.ModelMessage, len(c.Turns))
	for i, t := range c.Turns {
		turns[i] = assistantwire.ModelMessage{Role: t.Role, Content: t.Content}
	}
	out, err := buswire.Call(ctx, m.h.host, assistantwire.ModelsPurposeCompleteMethod, assistantwire.PurposeComplete{
		Purpose: assistantwire.PurposeSubscriptionRecipe,
		Params: assistantwire.ModelCompleteParams{System: c.System, Messages: turns, MaxTokens: c.MaxTokens, JSONSchema: c.Schema,
			TimeoutSeconds: ModelWait, Label: c.Label},
	})
	var re *rpc.Error
	switch {
	case errors.As(err, &re) && re.Code == assistantwire.CodeModelUnavailable:
		return nil, subscriptions.ErrNoModel
	case errors.As(err, &re) && re.Code == assistantwire.CodeModelPaused:
		var p assistantwire.ModelPause
		_ = json.Unmarshal(re.Data, &p)
		e := &subscriptions.Error{Status: http.StatusServiceUnavailable, Code: subscriptions.CodeModelFailed,
			Message: "The model's connection is held for now; try again later."}
		if until, perr := time.Parse(time.RFC3339, p.Until); perr == nil {
			e.RetryAfter = max(1, time.Until(until).Seconds())
		}
		return nil, e
	case err != nil:
		return nil, err
	case len(out.JSON) == 0:
		return nil, errors.New("the reply has no JSON")
	}
	return out.JSON, nil
}

// subscriptionArchive is a subscription as the knowledge base reads a connector's archive.
type subscriptionArchive struct {
	subs *subscriptions.Service
	id   string
}

func (a subscriptionArchive) Changes(ctx context.Context, cursor string, limit int) ([]connector.ChatBatch, string, bool, error) {
	return a.subs.Changes(ctx, a.id, cursor, limit)
}

// ReadInbox adds the subscriptions to an Inbox round as sources a plugin's connector would be (their new items
// are triaged before they enter, and wait without a model unless they carry a fallback tier): every round names them,
// so the Inbox keeps their held-back counts; a round that reads the connectors reads their things too.
func (h Sources) ReadInbox(ctx context.Context, r *assistantwire.InboxRound, things bool) {
	if !h.subs.Running() {
		return
	}
	if !things { // a round of the Feishu chats (a Lark event): the names only, no items read
		list, _, err := h.subs.Service().List(ctx, subscriptions.Filter{})
		if err != nil {
			h.host.Logf("inbox: subscriptions: %v", err)
		}
		for _, s := range list {
			r.Names[s.ID] = s.Label
		}
		return
	}
	srcs, err := h.subs.Service().InboxSources(ctx)
	if err != nil {
		h.host.Logf("inbox: subscriptions: %v", err)
		return
	}
	for _, src := range srcs {
		r.Names[src.ID] = src.Name
		if src.Switched {
			// A built-in read through its default subscription (#6381): its round entry is the built-in's, with the
			// subscription's rows and read error.
			if in, ok := h.host.SourceEntry(ctx, src.ID); ok {
				in.Counts, in.Things, in.ReadError, in.Off = !src.ConnectorRows, src.Things, src.ReadError, src.Off
				r.Names[src.ID] = in.Name
				r.Sources = append(r.Sources, in)
				continue
			}
		}
		r.Sources = append(r.Sources, assistantwire.InboxSource{ID: src.ID, Name: src.Name, Extension: true, Counts: true, Kinds: src.Kinds,
			Things: src.Things, ReadError: src.ReadError, Via: src.Connector, ViaSource: src.SourceName, Chats: src.Chats, Off: src.Off})
	}
}
