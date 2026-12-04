package extmgr

// Manager-side scope of the official iMessage package (#16271, slice T16271-4): who may supply the Messages reader
// on a Mac, which nodes may run the package's node program, and exactly which node RPCs the package's hub program may
// make. The node-side hand-off (the built-in reader yielding to a running package) is T16271-3 in internal/node; the
// package's connector registration, the Hand to Persona hold and the registry hand-off wiring are later slices
// (T16271-5, T16271-7, T16271-8).

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// approvedIMessageProvider says rec is the official Messages package: the row of id imessage installed on this
// machine from the official market, verified with the official signing key or a retired one (officialPackage). A
// local upload, a private market's package, an upload or a remote plugin of the same id is never the approved
// provider, even when it carries the id and a node program.
func approvedIMessageProvider(rec extension.Record, specOf func(string) (string, bool)) bool {
	return rec.ID == imessagewire.ID && officialPackage(rec, specOf)
}

// applyIMessageProvider reconciles the manager-side reader surface for an installed imessage row that owns the id
// (applyIMessage's non-built-in branch). In T16271-5 the package's connector is registered by the generic extension
// path (extensions.go builds its proc.Conn and addExtensionConnector atomically swaps the module Remote for it via
// Registry.Replace, retaining the Remote until the package connector is validated), so there is nothing else to
// register here. T16271-6 fills the providerReader (the /api/v1/imessage status and pages bridge to the package's
// scoped node reads) from the approved row and its picked Mac; T16271-7 adds the Hand to Persona hold.
func (h *Manager) applyIMessageProvider(p *extension.Extension) {
	_ = p // T16271-6: build or refresh the providerReader for this row
}

// builtinNodeHandoffs are the built-in program ids whose node program an installed package of the same id may replace
// on a node that announces them in node.info's builtin_handoffs (internal/node/builtin.go). The manager table mirrors
// the node's fixed table so both sides apply the hand-off and its scope to the same ids. Only imessage is handed
// off; cua, ego and iphone are never added.
var builtinNodeHandoffs = []string{imessagewire.ID}

// builtinNodeHandoff reports whether id is one of the built-in programs a package may take over.
func builtinNodeHandoff(id string) bool {
	return slices.Contains(builtinNodeHandoffs, id)
}

// handsOff reports whether m's node announced id in node.info's builtin_handoffs. An older node omits the additive
// field, so the manager never starts the package's node program there: the node keeps answering through its built-in
// reader and the machine row says its personad is too old.
func (m *Machine) handsOff(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.info.BuiltinHandoffs, id)
}

// imessageNodeCallScope is the scoped reader contract for the official package's hub program calling nodes.call for
// id imessage (design §3): connector.list is the status read and needs no keep mode; the content reads
// (connector.chats/older/changes/search) are allowed only with keep=contacts, the conversations with contacts the
// assistant may use. The host's own Messages view reads every conversation (keep all) through the module Remote's
// imessageCall path and never passes this gate. Every other method or keep mode is permission_denied.
//
// The additional content condition that Hand to Persona is on and Inbox visibility does not block imessage (the
// nodes.call error code not_handed) is enforced at the nodes.call gate in T16271-7; this slice scopes methods and
// parameters only.
func imessageNodeCallScope(method string, params json.RawMessage) error {
	var p struct {
		Keep string `json:"keep"`
	}
	_ = json.Unmarshal(params, &p)
	switch method {
	case imessagewire.MethodList:
		return nil
	case imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodChanges, imessagewire.MethodSearch:
		if p.Keep == imessagewire.KeepContacts {
			return nil
		}
	}
	return &rpc.Error{Code: extension.CodePermissionDenied, Message: "nodes.call: the Messages reader answers only connector.list, and connector.chats/older/changes/search with keep contacts"}
}
