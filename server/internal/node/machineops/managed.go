// Managed launchers the hub keeps for this computer. The manager names the launchers in this
// computer's scope on connect and on every change (launchers.catalog); secrets are withheld until
// this node needs them (launchers.pull). An older manager sends them all (launchers.managed). The
// keys stay in this process's memory only.
package machineops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// ManagedLaunchers privately owns the catalog and the secrets pulled for it. A zero value is ready
// to use; the connection supplies the peer when a withheld provider is fetched.
type ManagedLaunchers struct {
	mu    sync.Mutex
	byID  map[string]proto.ManagedLauncher // the catalog: a withheld entry has no secrets
	full  map[string]proto.ManagedLauncher // what was pulled of the withheld ones, at their Rev
	infer []proto.Launcher                 // sorted Claude launcher projection, rebuilt on catalog change
	// pull lets one pull of a name go out at a time (the others wait and use it).
	pull sync.Map // name → *sync.Mutex
}

// NewManagedLaunchers builds an empty owner.
func NewManagedLaunchers() *ManagedLaunchers {
	return &ManagedLaunchers{}
}

// SetManaged is launchers.managed (an older manager): every entry with its secrets.
func (m *ManagedLaunchers) SetManaged(list []proto.ManagedLauncher) {
	managed := map[string]proto.ManagedLauncher{}
	for _, l := range list {
		// An API provider (kind api) runs claude too, on its messages endpoint (#2455); the hub sends none on another.
		if l.Kind == "api" && l.API != "" && l.API != "messages" {
			continue
		}
		l.Withheld = false
		managed[l.Name] = l
	}
	infer := buildManagedInferLaunchers(managed)
	m.mu.Lock()
	m.byID, m.full, m.infer = managed, nil, infer
	m.mu.Unlock()
}

// SetCatalog is launchers.catalog: the providers in this computer's scope. What was pulled stays
// while the provider is still named at the same Rev. It returns the pushed providers that must be
// fetched right away, one after another in the background.
func (m *ManagedLaunchers) SetCatalog(list []proto.ManagedLauncher) []string {
	managed := map[string]proto.ManagedLauncher{}
	var prefetch []string
	for _, l := range list {
		if l.Kind == "api" && l.API != "" && l.API != "messages" {
			continue
		}
		managed[l.Name] = l
		// A pushed provider is kept ahead of a start. Managed agy providers follow the same on-demand policy as other
		// runtimes: catalog updates only refresh the in-memory index and rev, and credentials are pulled when a session
		// or probe uses that channel.
		if l.Withheld && l.Pushed() {
			prefetch = append(prefetch, l.Name)
		}
	}
	m.mu.Lock()
	full := map[string]proto.ManagedLauncher{}
	for name, f := range m.full {
		if c, ok := managed[name]; ok && c.Withheld && c.Rev == f.Rev {
			full[name] = f
		}
	}
	infer := buildManagedInferLaunchers(managed)
	m.byID, m.full, m.infer = managed, full, infer
	m.mu.Unlock()
	return prefetch
}

// Launcher is the managed launcher by name: with its secrets once they are here (a withheld one
// before its pull has none).
func (m *ManagedLaunchers) Launcher(name string) (proto.ManagedLauncher, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.byID[name]
	if ok && l.Withheld {
		if f, pulled := m.full[name]; pulled && f.Rev == l.Rev {
			return f, true
		}
	}
	return l, ok
}

// Catalog is the entry as the catalog has it (never what was pulled): what an execution's
// fingerprint is made of, the same before and after a pull.
func (m *ManagedLaunchers) Catalog(name string) (proto.ManagedLauncher, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.byID[name]
	return l, ok
}

// Known reports whether the manager has named this computer's launchers since the node started.
// Until then a name added in Persona looks like one nothing defines.
func (m *ManagedLaunchers) Known() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byID != nil
}

// Entries returns every catalog entry, with pulled secrets merged at the current Rev. The
// returned slice is independent; do not modify its entries' maps and slices (read-only).
func (m *ManagedLaunchers) Entries() []proto.ManagedLauncher {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]proto.ManagedLauncher, 0, len(m.byID))
	for name, l := range m.byID {
		if l.Withheld {
			if f, pulled := m.full[name]; pulled && f.Rev == l.Rev {
				l = f
			}
		}
		out = append(out, l)
	}
	return out
}

// CatalogEntries returns only the catalog entries as the manager sent them, without the
// pulled private settings. Directory-only scans and historical candidates use this.
func (m *ManagedLaunchers) CatalogEntries() []proto.ManagedLauncher {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]proto.ManagedLauncher, 0, len(m.byID))
	for _, l := range m.byID {
		out = append(out, l)
	}
	return out
}

// Infer returns a copy of the sorted Claude launcher projection for inferLauncher, rebuilt once.
func (m *ManagedLaunchers) Infer() []proto.Launcher {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.infer == nil && len(m.byID) > 0 {
		m.infer = buildManagedInferLaunchers(m.byID)
	}
	return slices.Clone(m.infer)
}

// ManagerAwayError says a withheld provider's secrets were never fetched and the manager cannot be asked now.
func ManagerAwayError(name string) error {
	return fmt.Errorf("cannot reach the hub to fetch the settings of %s; they come when it is back "+
		"(for launches while the hub is away, turn on “Keep a copy on each computer” in the provider's Devices)", name)
}

// PullConn is the connection-side facts a withheld launcher pull needs. The node supplies
// the peer and its own-service state without handing the owner any function or lock.
type PullConn interface {
	Peer() *rpc.Peer
	OwnService(ctx context.Context, agent string) proto.OwnServiceState
}

// Ensure fetches a withheld provider's secrets from the manager when this process does not
// have them at its Rev; nil for anything else (a launcher that is not managed, one that came with
// its secrets). The catalog entry is read once and its version is what the pull is checked against;
// a catalog replacement during the pull is not applied to the older entry.
func (m *ManagedLaunchers) Ensure(ctx context.Context, name string, conn PullConn) error {
	l, ok := m.Catalog(name)
	if !ok || !l.Withheld {
		return nil
	}
	mu, _ := m.pull.LoadOrStore(name, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	if got, _ := m.Launcher(name); !got.Withheld {
		return nil // another pull brought them meanwhile
	}
	peer := conn.Peer()
	if peer == nil {
		return ManagerAwayError(name)
	}
	params := map[string]any{"name": name}
	if l.SkipsOwnService() { // the manager decides with what this computer has of its own
		params["own_service"] = conn.OwnService(ctx, l.AgentType())
	}
	var res struct {
		Launcher proto.ManagedLauncher `json:"launcher"`
	}
	if err := peer.Call(ctx, "launchers.pull", params, &res); err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code != "" {
			return re // the manager's refusal (out of scope, own service), in the user's language
		}
		if errors.Is(err, rpc.ErrClosed) || errors.Is(err, context.DeadlineExceeded) {
			return ManagerAwayError(name)
		}
		return fmt.Errorf("fetch the settings of %s: %w", name, err)
	}
	f := res.Launcher
	if f.Name != name {
		return fmt.Errorf("fetch the settings of %s: the hub answered for %q", name, f.Name)
	}
	f.Withheld, f.Rev = false, l.Rev
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, still := m.byID[name]; still && c.Withheld && c.Rev == l.Rev {
		if m.full == nil {
			m.full = map[string]proto.ManagedLauncher{}
		}
		m.full[name] = f
	}
	return nil
}

// buildManagedInferLaunchers is the catalog projection used for manual `personad launch` inference.
func buildManagedInferLaunchers(byID map[string]proto.ManagedLauncher) []proto.Launcher {
	if len(byID) == 0 {
		return nil
	}
	home := light.Home()
	out := make([]proto.Launcher, 0, len(byID))
	for _, l := range byID {
		if a := l.AgentType(); a != "" && a != "claude" {
			continue
		}
		pm, _ := modelswitch.ProviderModel(l, l.Model)
		out = append(out, proto.Launcher{
			Name:      l.Name,
			BaseURL:   modelswitch.ManagedBaseURL(l),
			Model:     modelswitch.SdkModel(l, l.Model, pm),
			ConfigDir: shellcmd.LiteralPath(modelswitch.ProviderEnv(l, "", "", false)["CLAUDE_CONFIG_DIR"], home),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
