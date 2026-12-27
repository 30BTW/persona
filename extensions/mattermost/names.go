package main

import (
	"context"
	"reflect"
	"strings"
	"time"
	_ "time/tzdata" // the hub names the user's zone; its machine may have no zoneinfo database

	"github.com/nwverse/persona/sdk/go/wire"
)

// Mattermost's channel types, as the API's one-letter codes.
const (
	kindPublic  = "O"
	kindPrivate = "P"
	kindDirect  = "D"
	kindGroup   = "G"
)

// unknownUser is what a person is called when Mattermost no longer has them.
const unknownUser = "Mattermost user"

// namer titles channels for one view or tool call, looking each person up at most once.
//
// A direct channel has no display name: its name is its two members' IDs joined by "__". The namer titles it with the
// other member's name, the way post authors are shown. A lookup that fails or outlasts the view's name budget never
// fails the list; the channel is then titled direct, the caller's words for a direct message.
type namer struct {
	app    *app
	client *client
	users  map[string]user
	direct string
	me     string
	asked  bool
	until  time.Time // when this view's name lookups stop; zero before the first one
}

// nameBudget is how long one view's name lookups may take together. The names are an extra: the list is already
// fetched, and a slow profile endpoint must not turn it into a timeout.
var nameBudget = 4 * time.Second

func (a *app) namer(c *client, direct string) *namer {
	return &namer{app: a, client: c, users: map[string]user{}, direct: direct}
}

// lookup is ctx bounded by what is left of the view's name budget; ok is false once the budget is spent.
func (n *namer) lookup(ctx context.Context) (bounded context.Context, cancel context.CancelFunc, ok bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if n.until.IsZero() {
		n.until = time.Now().Add(nameBudget)
	}
	if !time.Now().Before(n.until) {
		return nil, nil, false
	}
	bounded, cancel = context.WithDeadline(ctx, n.until)
	return bounded, cancel, true
}

func (n *namer) title(ctx context.Context, item channel) string {
	if n == nil || n.app == nil || n.client == nil {
		return channelName(item)
	}
	if item.Type != kindDirect || sanitizeSingleLine(item.DisplayName) != "" {
		return channelName(item)
	}
	first, second, ok := strings.Cut(item.Name, "__")
	if !ok || !validID(first) || !validID(second) {
		return n.direct
	}
	ctx, cancel, ok := n.lookup(ctx)
	if !ok {
		return n.direct
	}
	defer cancel()
	if !n.asked {
		n.asked = true
		if me, err := n.client.currentUser(ctx); err == nil && validID(me.ID) {
			n.me = me.ID
		}
	}
	if n.me == "" {
		return n.direct
	}
	peer := first
	if first == n.me {
		peer = second // a direct message to oneself has the same ID twice
	}
	name, err := n.app.postAuthor(ctx, n.client, n.users, peer)
	if err != nil || name == unknownUser {
		return n.direct
	}
	return name
}

// kindWords says a channel type in English for the assistant, keeping the code Mattermost uses.
func kindWords(kind string) string {
	switch kind {
	case kindPublic:
		return "public channel (O)"
	case kindPrivate:
		return "private channel (P)"
	case kindDirect:
		return "direct message (D)"
	case kindGroup:
		return "group message (G)"
	}
	return sanitizeSingleLine(kind)
}

// zoneSource is the hub call that names the user's current time zone (hub.context).
type zoneSource interface {
	RuntimeInfo(context.Context) (wire.HubInfo, error)
}

func isNilZoneSource(z zoneSource) bool {
	if z == nil {
		return true
	}
	v := reflect.ValueOf(z)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return v.IsNil()
	default:
		return false
	}
}

// zoneBudget is how long a tool call waits for the hub to name the zone. The posts are already fetched by then, and a
// hub that is slow to answer must not use up the time the author lookups still need.
var zoneBudget = 2 * time.Second

// zone is the user's time zone for one tool call: the hub's current one, so a change made after this program started
// is picked up, or the one given at start when the hub cannot be asked or does not answer within zoneBudget.
func (a *app) zone(ctx context.Context) string {
	if a == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.mu.RLock()
	hub, zone := a.hub, a.timezone
	a.mu.RUnlock()
	if !isNilZoneSource(hub) {
		ctx, cancel := context.WithTimeout(ctx, zoneBudget)
		defer cancel()
		if info, err := hub.RuntimeInfo(ctx); err == nil {
			return info.Timezone
		}
	}
	return zone
}

// stamp is one of Mattermost's times, Unix milliseconds, as RFC 3339 in the named zone. An empty or unknown zone is
// this machine's local zone, as the extension protocol asks.
func stamp(ms int64, zone string) string {
	if ms <= 0 {
		return "unknown time"
	}
	loc := time.Local
	if zone = strings.TrimSpace(zone); zone != "" {
		if named, err := time.LoadLocation(zone); err == nil {
			loc = named
		}
	}
	return time.UnixMilli(ms).In(loc).Format(time.RFC3339)
}
