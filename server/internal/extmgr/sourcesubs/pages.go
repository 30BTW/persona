package sourcesubs

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/subscriptions"
	"github.com/nwverse/persona/server/internal/subscriptionsui"
)

// The subscription pages (#2041, docs/extensions/subscriptions.md "Pages"): drawn here as declarative UI with the
// same request and answer as an extension page, so the apps reuse their renderers. Unlike an extension page, every
// device may look; only a full-access device may press anything that changes a subscription.

// pageRequest is a page request's body: an extension page's, of which the pages leave some fields unread. Those are
// declared all the same, so a body one of them does not fit is refused here as there.
type pageRequest struct {
	Context struct {
		Launcher                  string   `json:"launcher,omitempty"`
		Machine                   string   `json:"machine,omitempty"`
		Item                      string   `json:"item,omitempty"`
		TZ                        string   `json:"tz,omitempty"`
		Locale                    string   `json:"locale,omitempty"`
		Platform                  string   `json:"platform,omitempty"`
		Size                      string   `json:"size,omitempty"`
		UIVersion                 int      `json:"ui_version,omitempty"`
		ConversationPresentations []string `json:"conversation_presentations,omitempty"`
		Unsupported               []string `json:"unsupported,omitempty"`
		Assistant                 *string  `json:"assistant,omitempty"`
		Graph                     bool     `json:"graph,omitempty"`
	} `json:"context"`
	State   string            `json:"state,omitempty"`
	Action  string            `json:"action,omitempty"`
	Values  map[string]string `json:"values,omitempty"`
	Uploads []string          `json:"uploads,omitempty"`
}

// fallbackLang is the language of a page whose request names none: the locale the app says, else the user's.
func (h Sources) fallbackLang(ctx context.Context, locale string) i18n.Lang {
	if locale == "" {
		return h.host.ContextLang(ctx)
	}
	return i18n.Resolve(locale)
}

func (h Sources) subscriptionUI(w http.ResponseWriter, r *http.Request) {
	var in pageRequest
	if !h.host.ReadPage(w, r, &in) {
		return
	}
	ctx := r.Context()
	// Older clients may send their system locale in the body. The request's UI language wins when supplied.
	lang := i18n.FromRequest(r)
	if !i18n.Valid(lang) {
		lang = h.fallbackLang(ctx, in.Context.Locale)
	}
	loc := h.host.Location()
	if in.Context.TZ != "" {
		if l, err := time.LoadLocation(in.Context.TZ); err == nil {
			loc = l
		}
	}
	by, _, full := h.host.Caller(ctx)
	version := min(max(in.Context.UIVersion, 1), extension.UIVersion)
	env := subscriptionsui.Env{
		UIVersion: version,
		Lang:      lang,
		Loc:       loc,
		CanEdit:   full,
		By:        by,
		Name:      h.subscriptionConnectorName,
		Native:    h.subscriptionNative,
		Builtin:   builtinSources{h},
		Ask:       in.Context.Assistant != nil,
		Graph:     in.Context.Graph,
		Triage:    h.TriagePreview,
		Platform:  in.Context.Platform,
	}
	if env.Ask {
		env.Assistant = *in.Context.Assistant
	}
	res, err := subscriptionsui.Handle(ctx, h.subs.Service(), env, subscriptionsui.Request{State: in.State, Action: in.Action, Values: in.Values})
	switch {
	case errors.Is(err, subscriptionsui.ErrReadOnly):
		apierr.WriteCode(w, http.StatusForbidden, subscriptions.CodeReadOnlyDevice, errors.New("this device can read subscriptions but not change them"))
		return
	case err != nil:
		writeSubscriptionErr(w, err)
		return
	}
	// Drawn for the app's UI version as an extension page is: the view itself (an older app gets a switch as a row it
	// taps, version 6's icons as older ones), then the result's lines and items.
	slot, _ := extension.Slot("extension_page")
	unsupported := h.host.Unsupported(in.Context.Unsupported)
	err = extension.FitResultFor(&res, slot, version, unsupported, lang)
	if res.View != nil && err == nil {
		_, err = extension.FitFor(res.View, slot, version, unsupported, lang)
	}
	if err != nil {
		h.host.Logf("subscriptions: page does not fit ui_version %d: %v", version, err)
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, res)
}

// subscriptionGraph answers GET /api/v1/subscriptions/-/graph (#5741): Inbox Sources as relations for the apps to
// draw, in the words of the pages (?locale=, else the request's language) and the user's time zone (?tz= overrides).
// Every device may read it, as every device may look at the pages.
func (h Sources) subscriptionGraph(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	lang := h.fallbackLang(ctx, q.Get("locale"))
	if l := i18n.FromRequest(r); q.Get("locale") == "" && l != "" {
		lang = l
	}
	loc := h.host.Location()
	if tz := q.Get("tz"); tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			loc = l
		}
	}
	// The UI version the app draws, as a page request's context says it: its icons are the ones it knows. The web draws
	// all of them and says nothing.
	version := extension.UIVersion
	if v, err := strconv.Atoi(q.Get("ui_version")); err == nil {
		version = min(max(v, 1), extension.UIVersion)
	}
	by, _, full := h.host.Caller(ctx)
	g, err := subscriptionsui.DrawGraph(ctx, h.subs.Service(), subscriptionsui.Env{
		UIVersion: version,
		Lang:      lang,
		Loc:       loc,
		CanEdit:   full,
		By:        by,
		Name:      h.subscriptionConnectorName,
		Native:    h.subscriptionNative,
		Builtin:   builtinSources{h},
	})
	if err != nil {
		writeSubscriptionErr(w, err)
		return
	}
	apierr.WriteJSON(w, g)
}

// subscriptionConnectorName is a connector as people know it on the pages: its own name, else its id.
func (h Sources) subscriptionConnectorName(id string) string {
	if c := h.host.Registry().Get(id); c != nil && c.Name() != "" {
		return c.Name()
	}
	return id
}

// subscriptionNative says where Persona already reads a catalog source's service ("mail:example.com") itself: the
// mail account on that domain, or the connector whose links live on that host; "" when nothing does. Only a hint for
// the pages: subscribing stays possible.
func (h Sources) subscriptionNative(service string) string {
	_, where := builtinSources{h}.Native(service)
	return where
}
