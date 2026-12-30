package personas

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"sync"
	"testing/fstest"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

type lookFetchFlight[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// LookCache caches opened extension look packages by content digest (LookRefs) or inline file hashes (legacy
// LookPackages) and deduplicates concurrent on-demand fetches for the same (manager, digest) key.
type LookCache[T any] struct {
	mu       sync.Mutex
	pkgs     map[string]T
	inflight map[string]*lookFetchFlight[T]
}

// GetOrFetchRef returns the cached package for (ref, lookID) or invokes load once per concurrent flight, storing the
// result under its digest-scoped cache key.
func (c *LookCache[T]) GetOrFetchRef(managerID string, ref extwire.LookRef, lookID string, load func() (T, error)) (T, error) {
	cacheKey := LookRefCacheKey(ref, lookID)
	if cacheKey == "" {
		return load()
	}
	flightKey := managerID + "\x00" + cacheKey
	c.mu.Lock()
	if hit, ok := c.pkgs[cacheKey]; ok {
		c.mu.Unlock()
		return hit, nil
	}
	if fl := c.inflight[flightKey]; fl != nil {
		c.mu.Unlock()
		<-fl.done
		return fl.val, fl.err
	}
	fl := &lookFetchFlight[T]{done: make(chan struct{})}
	if c.inflight == nil {
		c.inflight = map[string]*lookFetchFlight[T]{}
	}
	c.inflight[flightKey] = fl
	c.mu.Unlock()

	val, err := load()
	c.mu.Lock()
	delete(c.inflight, flightKey)
	if err == nil {
		if c.pkgs == nil {
			c.pkgs = map[string]T{}
		} else if len(c.pkgs) > 256 {
			clear(c.pkgs)
		}
		c.pkgs[cacheKey] = val
	}
	fl.val, fl.err = val, err
	close(fl.done)
	c.mu.Unlock()
	return val, err
}

// GetOrBuildPackage returns the cached package for a legacy inline LookPackage or invokes build once.
func (c *LookCache[T]) GetOrBuildPackage(lp extwire.LookPackage, l extension.LookItem, build func() (T, error)) (T, error) {
	var zero T
	key, err := ExtensionLookCacheKey(lp, l)
	if err != nil {
		return zero, err
	}
	c.mu.Lock()
	if hit, ok := c.pkgs[key]; ok {
		c.mu.Unlock()
		return hit, nil
	}
	c.mu.Unlock()

	val, err := build()
	if err != nil {
		return zero, err
	}
	c.mu.Lock()
	if c.pkgs == nil {
		c.pkgs = map[string]T{}
	} else if len(c.pkgs) > 256 {
		clear(c.pkgs)
	}
	c.pkgs[key] = val
	c.mu.Unlock()
	return val, nil
}

// lookCandidate is one manager's reported look entry (either an on-demand LookRef or a legacy inline LookPackage).
type lookCandidate struct {
	managerID string
	item      extension.LookItem
	ref       *extwire.LookRef
	pkg       *extwire.LookPackage
}

// lookGroup groups fallback candidates across managers for one (extension, lookID) pair.
type lookGroup struct {
	id    string
	cands []lookCandidate
}

// collectLookGroups gathers reported extension looks across managers in precedence order, skipping hub built-in IDs
// and keeping fallback candidates from the same owning extension when multiple managers report it.
func collectLookGroups(managers []string, reportOf func(string) *extwire.Report, builtinIDs []string) []lookGroup {
	var groups []lookGroup
	byKey := map[string]int{}
	seenIDExt := map[string]string{}
	for _, mgrID := range managers {
		r := reportOf(mgrID)
		if r == nil {
			continue
		}
		addCand := func(ext string, rawItem json.RawMessage, ref *extwire.LookRef, pkg *extwire.LookPackage) {
			var l extension.LookItem
			if err := json.Unmarshal(rawItem, &l); err != nil || l.ID == "" || slices.Contains(builtinIDs, l.ID) {
				return
			}
			if firstExt, taken := seenIDExt[l.ID]; taken && firstExt != ext {
				return
			}
			seenIDExt[l.ID] = ext
			key := ext + "\x00" + l.ID
			cand := lookCandidate{managerID: mgrID, item: l, ref: ref, pkg: pkg}
			if idx, ok := byKey[key]; ok {
				groups[idx].cands = append(groups[idx].cands, cand)
				return
			}
			byKey[key] = len(groups)
			groups = append(groups, lookGroup{id: l.ID, cands: []lookCandidate{cand}})
		}
		for i := range r.Looks {
			lp := r.Looks[i]
			addCand(lp.Extension, lp.Item, nil, &lp)
		}
		for i := range r.LookRefs {
			lr := r.LookRefs[i]
			addCand(lr.Extension, lr.Item, &lr, nil)
		}
	}
	return groups
}

// LookRefCacheKey returns the content-addressed cache key for an on-demand LookRef.
func LookRefCacheKey(ref extwire.LookRef, lookID string) string {
	if ref.Digest == "" {
		return ""
	}
	return fmt.Sprintf("ref\x00%s\x00%s\x00%s\x00%s\x00%s", ref.Extension, ref.Version, lookID, ref.Digest, string(ref.Item))
}

// GetCachedRef returns the cached package for (ref, lookID) without initiating a network fetch.
func (c *LookCache[T]) GetCachedRef(ref extwire.LookRef, lookID string) (T, bool) {
	var zero T
	cacheKey := LookRefCacheKey(ref, lookID)
	if cacheKey == "" {
		return zero, false
	}
	c.mu.Lock()
	hit, ok := c.pkgs[cacheKey]
	c.mu.Unlock()
	return hit, ok
}

// LookupReportedLookItem returns the declared LookItem metadata for lookID across managers in precedence order
// without fetching any on-demand look bundle over the bus.
func LookupReportedLookItem(
	id string,
	managers []string,
	reportOf func(string) *extwire.Report,
	builtinIDs []string,
) (extension.LookItem, bool) {
	for _, g := range collectLookGroups(managers, reportOf, builtinIDs) {
		if g.id == id && len(g.cands) > 0 {
			return g.cands[0].item, true
		}
	}
	return extension.LookItem{}, false
}

// ResolveCachedLookByID resolves one reported extension look by id using only in-memory cached bundles or legacy
// inline LookPackages, never invoking a remote fetch.
func ResolveCachedLookByID[T any](
	cache *LookCache[T],
	id string,
	managers []string,
	reportOf func(string) *extwire.Report,
	builtinIDs []string,
	open func(fsys fs.FS, id, extID, extName string) (T, error),
) (T, bool) {
	var zero T
	for _, g := range collectLookGroups(managers, reportOf, builtinIDs) {
		if g.id != id {
			continue
		}
		for _, cand := range g.cands {
			if cand.ref != nil {
				if hit, ok := cache.GetCachedRef(*cand.ref, cand.item.ID); ok {
					return hit, true
				}
				continue
			}
			if cand.pkg != nil {
				val, err := cache.GetOrBuildPackage(*cand.pkg, cand.item, func() (T, error) {
					_, fsys, err := BuildExtensionLookFS(*cand.pkg, cand.item)
					if err != nil {
						return zero, err
					}
					return open(fsys, cand.item.ID, cand.pkg.Extension, cand.pkg.ExtensionName)
				})
				if err == nil {
					return val, true
				}
			}
		}
		return zero, false
	}
	return zero, false
}

// BuildExtensionLookBundleFS verifies bundle's files against its own Digest and ref.Digest, then builds the
// in-memory persona package filesystem.
func BuildExtensionLookBundleFS(ref extwire.LookRef, bundle extwire.LookBundle, l extension.LookItem) (fstest.MapFS, error) {
	actualDigest := extension.LookPackageDigest(bundle.Files)
	if bundle.Digest != "" && bundle.Digest != actualDigest {
		return nil, fmt.Errorf("bundle digest mismatch")
	}
	if ref.Digest != "" && actualDigest != ref.Digest {
		return nil, fmt.Errorf("look digest mismatch: got %s want %s", actualDigest, ref.Digest)
	}
	lp := extwire.LookPackage{
		Extension:     ref.Extension,
		ExtensionName: ref.ExtensionName,
		Version:       ref.Version,
		Item:          ref.Item,
		Files:         bundle.Files,
	}
	_, fsys, err := BuildExtensionLookFS(lp, l)
	return fsys, err
}

// StripExtReportLooksForStore returns a copy of r with any legacy inline LookPackage file payloads removed so
// persisted hub.extensions_report settings stay lightweight without mutating the caller's in-memory report.
func StripExtReportLooksForStore(r extwire.Report) extwire.Report {
	if len(r.Looks) == 0 {
		return r
	}
	looks := make([]extwire.LookPackage, len(r.Looks))
	for i, lp := range r.Looks {
		lp.Files = nil
		looks[i] = lp
	}
	r.Looks = looks
	return r
}

// LooksReportSignature returns a sorted comparison key covering both legacy Looks and on-demand LookRefs (with
// digests) so report transitions detect additions, removals, version bumps, and content digest updates.
func LooksReportSignature(r extwire.Report) []string {
	var out []string
	for _, lp := range r.Looks {
		out = append(out, "pkg\x00"+lp.Extension+"\x00"+lp.Version+"\x00"+string(lp.Item))
	}
	for _, lr := range r.LookRefs {
		out = append(out, "ref\x00"+lr.Extension+"\x00"+lr.Version+"\x00"+lr.Digest+"\x00"+string(lr.Item))
	}
	slices.Sort(out)
	return out
}

// ReportHasTieredLook reports whether any reported look carries a tiered persona.json (inline or via LookRef.Tiered).
func ReportHasTieredLook(r extwire.Report) bool {
	for _, lp := range r.Looks {
		if _, hasManifest := lp.Files["persona.json"]; hasManifest {
			return true
		}
	}
	for _, lr := range r.LookRefs {
		if lr.Tiered {
			return true
		}
	}
	return false
}

// MergeReportLooks appends non-conflicting legacy Looks and on-demand LookRefs from r into out, keeping the first
// manager that reports each extension.
func MergeReportLooks(out *extwire.Report, r *extwire.Report) {
	beforeLooks := slices.Clone(out.Looks)
	beforeRefs := slices.Clone(out.LookRefs)
	hasExt := func(ext string) bool {
		return slices.ContainsFunc(beforeLooks, func(o extwire.LookPackage) bool { return o.Extension == ext }) ||
			slices.ContainsFunc(beforeRefs, func(o extwire.LookRef) bool { return o.Extension == ext })
	}
	for _, l := range r.Looks {
		if !hasExt(l.Extension) {
			out.Looks = append(out.Looks, l)
		}
	}
	for _, lr := range r.LookRefs {
		if !hasExt(lr.Extension) {
			out.LookRefs = append(out.LookRefs, lr)
		}
	}
}

// ResolveAllLooks resolves every reported extension look across managers in precedence order, falling back across
// managers on error and reporting unresolvable groups to onErr when non-nil.
func ResolveAllLooks[T any](
	cache *LookCache[T],
	managers []string,
	reportOf func(string) *extwire.Report,
	builtinIDs []string,
	fetch func(managerID string, ref extwire.LookRef, lookID string) (extwire.LookBundle, error),
	open func(fsys fs.FS, id, extID, extName string) (T, error),
	onErr func(id, extID string, err error),
) []T {
	var out []T
	for _, g := range collectLookGroups(managers, reportOf, builtinIDs) {
		val, extID, err := resolveLookGroup(cache, g, fetch, open)
		if err != nil {
			if onErr != nil {
				onErr(g.id, extID, err)
			}
			continue
		}
		out = append(out, val)
	}
	return out
}

// ResolveLookByID resolves one reported extension look by id without fetching unrelated look bundles.
func ResolveLookByID[T any](
	cache *LookCache[T],
	id string,
	managers []string,
	reportOf func(string) *extwire.Report,
	builtinIDs []string,
	fetch func(managerID string, ref extwire.LookRef, lookID string) (extwire.LookBundle, error),
	open func(fsys fs.FS, id, extID, extName string) (T, error),
	onErr func(id, extID string, err error),
) (T, bool) {
	var zero T
	for _, g := range collectLookGroups(managers, reportOf, builtinIDs) {
		if g.id != id {
			continue
		}
		val, extID, err := resolveLookGroup(cache, g, fetch, open)
		if err != nil {
			if onErr != nil {
				onErr(g.id, extID, err)
			}
			return zero, false
		}
		return val, true
	}
	return zero, false
}

func resolveLookGroup[T any](
	cache *LookCache[T],
	g lookGroup,
	fetch func(managerID string, ref extwire.LookRef, lookID string) (extwire.LookBundle, error),
	open func(fsys fs.FS, id, extID, extName string) (T, error),
) (T, string, error) {
	var zero T
	var lastErr error
	var lastExt string
	for _, cand := range g.cands {
		var (
			val T
			err error
		)
		if cand.ref != nil {
			lastExt = cand.ref.Extension
			val, err = cache.GetOrFetchRef(cand.managerID, *cand.ref, cand.item.ID, func() (T, error) {
				bundle, err := fetch(cand.managerID, *cand.ref, cand.item.ID)
				if err != nil {
					return zero, err
				}
				fsys, err := BuildExtensionLookBundleFS(*cand.ref, bundle, cand.item)
				if err != nil {
					return zero, err
				}
				return open(fsys, cand.item.ID, cand.ref.Extension, cand.ref.ExtensionName)
			})
		} else if cand.pkg != nil {
			lastExt = cand.pkg.Extension
			val, err = cache.GetOrBuildPackage(*cand.pkg, cand.item, func() (T, error) {
				_, fsys, err := BuildExtensionLookFS(*cand.pkg, cand.item)
				if err != nil {
					return zero, err
				}
				return open(fsys, cand.item.ID, cand.pkg.Extension, cand.pkg.ExtensionName)
			})
		}
		if err == nil {
			return val, lastExt, nil
		}
		lastErr = err
	}
	return zero, lastExt, lastErr
}
