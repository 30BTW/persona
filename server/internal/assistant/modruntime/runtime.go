// Package modruntime publishes a manager's effective built-in module contributions.
//
//persona:layer application
package modruntime

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/update"
)

// Runtime owns the loader, core route bindings and jobs of one manager. Bind, then Load during construction.
// After Load the settings coordinator is the only publisher. Requests take a snapshot without a lock.
type Runtime struct {
	active    atomic.Pointer[Snapshot]
	loader    *kernel.Loader
	core      []routeBinding
	coreTools map[string]bool
	wrap      func(string, http.HandlerFunc) http.HandlerFunc
	logf      func(string, ...any)
	jobs      kernel.Jobs

	// activations counts each live activation of a module across hot
	// disable/enable generations. It is read into every Snapshot.
	activationsMu sync.Mutex
	activations   map[string]uint64
	// commitMu serializes module record commits against the snapshot swap and
	// the tenure-ending settings write. A commit takes RLock for its whole
	// transaction; unload and tenure retirement take Lock at the host boundary.
	commitMu sync.RWMutex
}

// Snapshot is one generation of the manager HTTP router, admitted modules and advertised features.
type Snapshot struct {
	kernel   *kernel.Kernel
	mux      *http.ServeMux
	routes   []string
	features []string
	off      []string // cold choices at boot and hot choices applied to this snapshot

	// activations is the per-module live generation in this snapshot. It is
	// absent for modules not loaded here.
	activations map[string]uint64
}

// Activation returns the module's current activation epoch (1 on first load,
// bumped on every unload/reload), or 0 when it is not loaded.
func (s *Snapshot) Activation(id string) uint64 {
	if s == nil || s.activations == nil {
		return 0
	}
	return s.activations[id]
}

// CommitReadLock blocks a snapshot swap and tenure-end write for the duration
// of a host record commit. The caller must pair it with CommitReadUnlock.
func (r *Runtime) CommitReadLock() { r.commitMu.RLock() }

func (r *Runtime) CommitReadUnlock() { r.commitMu.RUnlock() }

// CommitWriteLock serializes the host lifecycle boundary (module unload or
// tenure end) against in-flight record commits.
func (r *Runtime) CommitWriteLock() { r.commitMu.Lock() }

// CommitWrite serializes the host lifecycle boundary (module unload or
// tenure end) against in-flight record commits and returns the unlock.
func (r *Runtime) CommitWrite() func() {
	r.CommitWriteLock()
	return r.CommitWriteUnlock
}

// OwnedActivation reports the current generation's activation epoch for id, or
// 0 when the module is absent. It is the narrow read surface the owned-schedule
// bridge uses without depending on Snapshot or the kernel types.
func (r *Runtime) OwnedActivation(id string) uint64 {
	s := r.Current()
	if s == nil {
		return 0
	}
	return s.Activation(id)
}

// OwnedModuleLoaded reports whether id is loaded in the current generation.
func (r *Runtime) OwnedModuleLoaded(id string) bool {
	s := r.Current()
	return s != nil && s.Kernel() != nil && s.Kernel().Loaded(id)
}

// OwnedScheduleConsumer returns the live consumer registered for one slot.
func (r *Runtime) OwnedScheduleConsumer(id, slot string) (modapi.ScheduleConsumer, bool) {
	s := r.Current()
	if s == nil || s.Kernel() == nil {
		return nil, false
	}
	return s.Kernel().ScheduleConsumer(id, slot)
}

// EventConsumer returns the live consumer registered for an internal event
// name in the current generation. It is absent while the module is unloaded.
func (r *Runtime) EventConsumer(name string) (modapi.EventConsumer, bool) {
	s := r.Current()
	if s == nil || s.Kernel() == nil {
		return nil, false
	}
	return s.Kernel().EventConsumer(name)
}

// RemovedModules returns module ids present in before but absent from after,
// i.e. modules withdrawn by a hot switch.
func RemovedModules(before, after *Snapshot) []string {
	if before == nil || before.Kernel() == nil || after == nil || after.Kernel() == nil {
		return nil
	}
	live := make(map[string]bool)
	for _, m := range after.Kernel().Modules() {
		live[m.ID] = true
	}
	var removed []string
	for _, m := range before.Kernel().Modules() {
		if !live[m.ID] {
			removed = append(removed, m.ID)
		}
	}
	return removed
}

func (r *Runtime) CommitWriteUnlock() { r.commitMu.Unlock() }

// Load publishes the startup snapshot. Only this call supplies ports and module instances to the loader.
func (r *Runtime) Load(mods []modapi.Module, off []string, ports modapi.Ports, coreTools map[string]bool,
	wrap func(string, http.HandlerFunc) http.HandlerFunc, logf func(string, ...any)) {
	if mods == nil {
		mods = kernel.Builtin()
	}
	r.loader = kernel.NewLoader(mods, ports, logf)
	r.coreTools = coreTools
	r.wrap = wrap
	r.logf = logf
	next := r.build(slices.Clone(off))
	r.active.Store(next)
	r.logf("modules: loaded %s", LoadedNames(next.kernel))
}

// Current returns the currently published generation.
func (r *Runtime) Current() *Snapshot { return r.active.Load() }

type snapshotKey struct{ runtime *Runtime }

// Capture pins the contributions used by nested reads for the life of one request.
func (r *Runtime) Capture(ctx context.Context) context.Context {
	key := snapshotKey{r}
	if _, captured := ctx.Value(key).(*Snapshot); captured {
		return ctx
	}
	return context.WithValue(ctx, key, r.Current())
}

// For returns a request's captured snapshot, or the current one for a standalone read.
func (r *Runtime) For(ctx context.Context) *Snapshot {
	if snapshot, captured := ctx.Value(snapshotKey{r}).(*Snapshot); captured {
		return snapshot
	}
	return r.Current()
}

// Kernel is the immutable contribution index. Before Load it is nil.
func (s *Snapshot) Kernel() *kernel.Kernel {
	if s == nil {
		return nil
	}
	return s.kernel
}

// Routes gives the admitted relay patterns, in registration order.
func (s *Snapshot) Routes() []string {
	if s == nil {
		return nil
	}
	return slices.Clone(s.routes)
}

// Features gives the effective module flags for manager.hello and manager.status.
func (s *Snapshot) Features() []string {
	if s == nil {
		return []string{"modules"}
	}
	return slices.Clone(s.features)
}

// SwitchedOff reports whether the module choice applied in this snapshot is off.
func (s *Snapshot) SwitchedOff(id string) bool { return slices.Contains(s.off, id) }

// Switch is the effective choice read by provider seams. Cold choices still reflect startup. A nil snapshot (before
// Load) yields the zero Set, which has every module on.
func (s *Snapshot) Switch() moduleswitch.Set {
	if s == nil {
		return moduleswitch.Set{}
	}
	return moduleswitch.Off(s.off...)
}

// SwitchView reports the saved choices and the contributions loaded in this generation.
func (s *Snapshot) SwitchView(sw settings.ModuleSwitch) assistantwire.ModuleSwitchView {
	loaded := []string{}
	for _, mod := range s.kernel.Modules() {
		loaded = append(loaded, mod.ID)
	}
	slices.Sort(loaded)
	hot := s.kernel.HotModules()
	slices.Sort(hot)
	return assistantwire.ModuleSwitchView{
		Enabled: append([]string{}, sw.Enabled...), Disabled: sw.Disabled, OptIn: settings.ModuleOptIns(s.kernel.OptIn()), Loaded: loaded,
		RestartRequired: s.RestartRequired(sw), HotReload: hot,
	}
}

// RestartRequired reports whether cold built-ins or startup-only provider and client choices are out of sync.
func (s *Snapshot) RestartRequired(sw settings.ModuleSwitch) bool {
	off := sw.OffFor(settings.ModuleOptIns(s.kernel.OptIn()))
	if !s.kernel.ColdMatchesSwitch(off) {
		return true
	}
	hot := s.kernel.HotModules()
	pending := func(id string) bool {
		return !slices.Contains(hot, id) && s.SwitchedOff(id) != slices.Contains(off, id)
	}
	for _, provider := range modapi.ExtensionModules() {
		if pending(string(provider.ID)) {
			return true
		}
	}
	for _, id := range modapi.ClientModules() {
		if clientModuleInEdition(id) && pending(id) {
			return true
		}
	}
	return false
}

// HotMatchesSwitch reports whether all saved hot choices have been applied.
func (s *Snapshot) HotMatchesSwitch(sw settings.ModuleSwitch) bool {
	return slices.Equal(s.off, s.withHotChoices(sw))
}

// Publish applies saved hot choices. The callback runs after publication and schedules change notifications.
// A switch that cannot be admitted leaves the current snapshot serving. The saved value remains available to retry.
func (r *Runtime) Publish(sw settings.ModuleSwitch, changed func(toolsChanged bool)) error {
	before := r.Current()
	off := before.withHotChoices(sw)
	if slices.Equal(off, before.off) {
		return nil
	}
	// Serialize the generation swap with host record commits and tenure-end
	// writes: a commit that observed the old generation must finish before the
	// module is withdrawn, and the new generation is visible only after store.
	r.commitMu.Lock()
	next := r.build(off)
	if !before.kernel.SameColdModules(next.kernel) {
		r.commitMu.Unlock()
		return i18n.Err("assistant-profile.module_switch_live_conflict")
	}
	for _, id := range before.kernel.HotModules() {
		if !slices.Contains(off, id) && (slices.Contains(before.off, id) || before.kernel.Loaded(id)) && !next.kernel.Loaded(id) {
			r.commitMu.Unlock()
			return i18n.Err("assistant-profile.module_switch_live_unavailable", i18n.Args{"id": id})
		}
	}
	r.active.Store(next)
	r.commitMu.Unlock()
	changed(!before.kernel.SameMCPTools(next.kernel))
	r.jobs.Reconcile()
	return nil
}

// PublishSettled runs Publish and then settled after Publish has stopped and
// joined removed modules' jobs. removed lists the module ids withdrawn by this
// generation swap. The settled callback is the host boundary for retiring
// owned tasks whose slot consumer can no longer run.
func (r *Runtime) PublishSettled(sw settings.ModuleSwitch, changed func(toolsChanged bool),
	settled func(removed []string)) error {
	before := r.Current()
	if err := r.Publish(sw, changed); err != nil {
		return err
	}
	if settled != nil {
		settled(RemovedModules(before, r.Current()))
	}
	return nil
}

func (s *Snapshot) withHotChoices(sw settings.ModuleSwitch) []string {
	desired := sw.OffFor(settings.ModuleOptIns(s.kernel.OptIn()))
	off := slices.Clone(s.off)
	hot := s.kernel.HotModules()
	if !slices.Contains(hot, healthhost.ModuleID) { // built out, its switch still governs the claimed extension
		hot = append(hot, healthhost.ModuleID)
	}
	for _, id := range hot {
		switch {
		case slices.Contains(desired, id) && !slices.Contains(off, id):
			off = append(off, id)
		case !slices.Contains(desired, id):
			off = slices.DeleteFunc(off, func(held string) bool { return held == id })
		}
	}
	return off
}

func (r *Runtime) build(off []string) *Snapshot {
	builder := routeBuilder{bindings: slices.Clone(r.core), wrap: r.wrap, coreTools: r.coreTools}
	k := r.loader.Load(func(id string) bool { return slices.Contains(off, id) }, builder.admit)
	routes := make([]string, 0, len(builder.bindings))
	for _, route := range builder.bindings {
		if route.relay {
			routes = append(routes, route.pattern)
		}
	}
	return &Snapshot{kernel: k, mux: builder.router(), routes: routes, features: features(k, off), off: off,
		activations: r.advanceActivations(k)}
}

// advanceActivations bumps the epoch for every module that transitions from
// absent to loaded and carries the current epoch for the rest.
func (r *Runtime) advanceActivations(k *kernel.Kernel) map[string]uint64 {
	r.activationsMu.Lock()
	defer r.activationsMu.Unlock()
	if r.activations == nil {
		r.activations = map[string]uint64{}
	}
	prev := r.active.Load()
	loadedBefore := map[string]bool{}
	if prev != nil && prev.kernel != nil {
		for _, m := range prev.kernel.Modules() {
			loadedBefore[m.ID] = true
		}
	}
	out := make(map[string]uint64)
	for _, m := range k.Modules() {
		if !loadedBefore[m.ID] {
			r.activations[m.ID]++
		}
		out[m.ID] = r.activations[m.ID]
	}
	return out
}

// LoadedNames names the loaded modules for startup logs. The core-only smoke check reads this line.
func LoadedNames(k *kernel.Kernel) string {
	var ids []string
	for _, info := range k.Modules() {
		ids = append(ids, info.ID)
	}
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

func features(k *kernel.Kernel, off []string) []string {
	out := []string{"modules"} // publishing marker, including when all modules are off or built out
	for _, m := range k.Modules() {
		if m.Feature != "" && !slices.Contains(out, m.Feature) {
			out = append(out, m.Feature)
		}
	}
	for _, id := range modapi.ClientModules() {
		if slices.Contains(off, id) || k.Loaded(id) || k.Skipped(id) != "" {
			continue
		}
		if !clientModuleInEdition(id) {
			continue
		}
		if f := "module." + id; !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

func clientModuleInEdition(id string) bool {
	return update.ThisEdition != nodeproto.EditionCore || !slices.Contains(modapi.FullEditionClientModules(), id)
}

// StartJobs runs the module jobs and the manager's one Core reminder loop. The reminder waits for startup recovery
// and keeps its owner through every module switch.
func (r *Runtime) StartJobs(ctx context.Context, recovered <-chan struct{}, remind func(context.Context)) func() {
	coreReminder := modapi.BackgroundJob{
		Name: "todo-reminders",
		Run: func(ctx context.Context) error {
			select {
			case <-ctx.Done():
			case <-recovered:
				remind(ctx)
			}
			return ctx.Err()
		},
	}
	return r.jobs.Start(ctx, func() []modapi.BackgroundJob {
		return append(r.Current().Kernel().BackgroundJobs(), coreReminder)
	}, r.logf)
}
