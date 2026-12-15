package assistant

import (
	"context"
	"net/http"
	"sync/atomic"

	entriesapi "github.com/nwverse/persona/server/internal/assistant/entries"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// The memory ledger's API is internal/assistant/entries (#7891): its routes, its RPC answers, the hub's live read
// grant and the same-machine proof. This is the root's side: the Service field's type, the accessor, the Host
// adapter, and the hub's two ledger calls, which stay BusHub's. The package is imported as entriesapi because a root
// test declares a function named entries (inbox_chain_last_test.go).

// entriesRef is the Service field that holds the ledger's API (Service.entriesDial). The field keeps the name it had
// when it held only the node dial, which the API took with it: a new name would be a field the root ratchet names as
// gained while the root is over its field limit.
type entriesRef = atomic.Pointer[entriesapi.Component]

// entries is the Service's ledger API: made at its first use (New's routes), a Service a test builds as a literal too.
func (s *Service) entries() *entriesapi.Component {
	if c := s.entriesDial.Load(); c != nil {
		return c
	}
	s.entriesDial.CompareAndSwap(nil, entriesapi.New(&entriesHost{s}))
	return s.entriesDial.Load()
}

// entriesHost is the ledger API's Host: the Service it forwards to, held in a field (platform_host.go says why). Each
// method reads the Service when it is called, never when the component is made: tests set s.hub after New.
type entriesHost struct{ s *Service }

func (h *entriesHost) Handle(pattern string, fn http.HandlerFunc) { h.s.handle(pattern, fn) }
func (h *entriesHost) Store() platform.Store                      { return h.s.store() }
func (h *entriesHost) Logf(format string, args ...any)            { h.s.logf(format, args...) }
func (h *entriesHost) OwnerMachine(ctx context.Context) string    { return h.s.settings(ctx).MachineID }
func (h *entriesHost) Hub() Hub                                   { return h.s.hub }
func (h *entriesHost) WithExtensionReader(ctx context.Context, ext string) context.Context {
	return h.s.withExtensionReader(ctx, ext)
}

// ExtensionHidesEntry is extensionHidesEntryWith (extension_trust.go) over the grant ctx names, read now, and each
// origin space's track use, read at its first entry and kept for the listing.
func (h *entriesHost) ExtensionHidesEntry(ctx context.Context) func(proto.AssistantEntry) bool {
	grant := readerGrant(ctx)
	trackUses := map[string]infoUse{}
	return func(e proto.AssistantEntry) bool {
		u, ok := trackUses[e.OriginSpace]
		if !ok {
			u = h.s.trackUse(ctx, e.OriginSpace)
			trackUses[e.OriginSpace] = u
		}
		return extensionHidesEntryWith(grant, u, e)
	}
}

type entriesEventPublisher interface{ EntriesEvent(string, any) error }

func (b *BusHub) EntriesEvent(event string, params any) error { return b.notifyHub(event, params) }

// The hub supplies the authenticated extension ID; this live registry lookup is
// deliberately separate from the token's initial scope snapshot.
type entriesAuthorizer interface{ EntriesReadAccess(string) (bool, bool) }

func (b *BusHub) EntriesReadAccess(id string) (bool, bool) {
	if a, ok := b.opts.Extensions.(entriesAuthorizer); ok {
		return a.EntriesReadAccess(id)
	}
	return false, false
}
