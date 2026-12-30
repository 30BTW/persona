package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"hash"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	// cacheMaxEntries caps per-space cache maps so long-lived extension processes stay bounded.
	cacheMaxEntries = 64
	// trackStateMaxEntries caps recorded track signatures while retaining every cached slug's signature.
	trackStateMaxEntries = cacheMaxEntries * 4
)

var (
	// launchersCacheTTL bounds how long healthy launcher discovery results are reused for one space.
	launchersCacheTTL = 60 * time.Second
	// spaceMDCacheTTL bounds how long SPACE.md summaries are reused across space switches.
	spaceMDCacheTTL = 45 * time.Second
	// siblingCountCacheTTL bounds how long sibling space conversation counts are reused for tab badges.
	siblingCountCacheTTL = 20 * time.Second
	// bgWarmWait caps detached background warm fetches when a slow call exceeds its foreground budget.
	bgWarmWait = 8 * time.Second
)

type cachedLaunchers struct {
	value   TrackLaunchers
	expires time.Time
}

type cachedSpaceMD struct {
	content string
	expires time.Time
}

type cachedCount struct {
	total   int
	expires time.Time
}

type flight[T any] struct {
	done   chan struct{}
	cancel context.CancelFunc
	gen    uint64
	epoch  uint64
	sig    trackSig
	hasSig bool
	val    T
	err    error
	stale  bool
}

type spaceReadFence struct {
	slug         string
	sig          trackSig
	epoch        uint64
	mdGen        uint64
	countGen     uint64
	launchersGen uint64
	cacheable    bool
}

type trackSig [32]byte

func writeNormalizedJSON(h hash.Hash, raw json.RawMessage) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return
	}
	var decoded any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if dec.Decode(&decoded) == nil {
		var trailing json.RawMessage
		if dec.Decode(&trailing) == io.EOF {
			if canonical, err := json.Marshal(decoded); err == nil {
				_, _ = h.Write(canonical)
				return
			}
		}
	}
	var buf bytes.Buffer
	if json.Compact(&buf, trimmed) == nil {
		_, _ = h.Write(buf.Bytes())
		return
	}
	_, _ = h.Write(trimmed)
}

func writeSortedStrings(h hash.Hash, vals []string) {
	var buf [8]byte
	norm := slices.Clone(vals)
	for i := range norm {
		norm[i] = strings.TrimSpace(norm[i])
	}
	slices.Sort(norm)
	binary.BigEndian.PutUint64(buf[:], uint64(len(norm)))
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte{0})
	for _, v := range norm {
		_, _ = h.Write([]byte(v))
		_, _ = h.Write([]byte{0})
	}
}

func trackSignature(t Track) trackSig {
	h := sha256.New()
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(t.Revision))
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(t.Kind)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(t.Template)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(t.Config.Sidebar.Group)))
	_, _ = h.Write([]byte{0})
	if t.Config.SpacePrivacy {
		_, _ = h.Write([]byte{1, 0})
	} else {
		_, _ = h.Write([]byte{0, 0})
	}
	_, _ = h.Write([]byte(strings.TrimSpace(t.Config.Domain)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(t.Config.Template)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(t.Config.UserInstructions)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(t.Config.Context)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(t.Config.Assembly)))
	_, _ = h.Write([]byte{0})
	writeSortedStrings(h, t.DefaultCategories)
	writeSortedStrings(h, t.Config.DefaultCategories)
	writeSortedStrings(h, t.Config.Projects)
	writeSortedStrings(h, t.Config.TagFocus)
	writeNormalizedJSON(h, t.Config.Dispatch)
	_, _ = h.Write([]byte{0})
	writeNormalizedJSON(h, t.Config.Usage)
	var sum trackSig
	h.Sum(sum[:0])
	return sum
}

// genTracker provides bounded-memory monotonic generation fencing per key plus global reset.
// Any bump or reset strictly advances the key's generation so an older in-flight read can never commit.
type genTracker struct {
	seq    uint64
	floor  uint64
	perKey map[string]uint64
}

func (g *genTracker) current(key string) uint64 {
	if v, ok := g.perKey[key]; ok {
		return v
	}
	return g.floor
}

func (g *genTracker) bump(key string) uint64 {
	g.seq++
	if g.perKey == nil {
		g.perKey = make(map[string]uint64)
	}
	if _, exists := g.perKey[key]; !exists && len(g.perKey) >= cacheMaxEntries*2 {
		// Fold evicted keys into floor so map size stays bounded without ever losing an invalidation.
		g.floor = g.seq
		clear(g.perKey)
	}
	g.perKey[key] = g.seq
	return g.seq
}

func (g *genTracker) resetAll() {
	g.seq++
	g.floor = g.seq
	g.perKey = nil
}

func cancelAll(fns []context.CancelFunc) {
	for _, fn := range fns {
		if fn != nil {
			fn()
		}
	}
}

// pageCache keeps short-lived, per-space read caches with in-flight deduplication and generation fencing
// so switching spaces stays responsive without cross-space leakage or stale read-after-write corruption.
// All methods are safe on a zero value and safe for concurrent use.
type pageCache struct {
	mu           sync.Mutex
	sessionEpoch uint64
	drain        *ext.DrainGate
	runCtx       context.Context
	runCancel    context.CancelFunc
	stopRunWatch func() bool

	launchers        map[string]cachedLaunchers
	launchersFlights map[string]*flight[TrackLaunchers]
	launchersGen     genTracker

	spaceMD        map[string]cachedSpaceMD
	spaceMDFlights map[string]*flight[string]
	mdGen          genTracker

	counts   map[string]cachedCount
	countGen genTracker

	mutGen     genTracker
	trackState map[string]trackSig
}

func (c *pageCache) epoch() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionEpoch
}

func (c *pageCache) beginTracksReadForEpoch(epoch uint64) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionEpoch != epoch {
		return 0, false
	}
	return c.mutGen.seq, true
}

func (c *pageCache) reset() {
	c.resetSessionInternal(nil, false)
}

func (c *pageCache) resetForSession(parentCtx context.Context) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	c.resetSessionInternal(parentCtx, true)
}

func (c *pageCache) resetSessionInternal(parentCtx context.Context, bindCtx bool) {
	c.mu.Lock()
	c.sessionEpoch++
	epoch := c.sessionEpoch
	prevStop := c.stopRunWatch
	prevCancel := c.runCancel
	c.stopRunWatch = nil
	c.runCancel = nil
	c.runCtx = nil
	var toCancel []context.CancelFunc
	for _, fl := range c.launchersFlights {
		toCancel = append(toCancel, fl.cancel)
	}
	for _, fl := range c.spaceMDFlights {
		toCancel = append(toCancel, fl.cancel)
	}
	c.launchers = nil
	c.launchersFlights = nil
	c.launchersGen.resetAll()
	c.spaceMD = nil
	c.spaceMDFlights = nil
	c.mdGen.resetAll()
	c.counts = nil
	c.countGen.resetAll()
	c.mutGen.resetAll()
	c.trackState = nil
	if bindCtx {
		runCtx, runCancel := context.WithCancel(parentCtx)
		c.runCtx = runCtx
		c.runCancel = runCancel
		c.stopRunWatch = context.AfterFunc(runCtx, func() {
			c.cancelFlightsForEpoch(epoch)
		})
	}
	c.mu.Unlock()
	if prevStop != nil {
		prevStop()
	}
	if prevCancel != nil {
		prevCancel()
	}
	cancelAll(toCancel)
}

func (c *pageCache) cancelFlights() {
	c.mu.Lock()
	toCancel := c.cancelFlightsLocked()
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) cancelFlightsForEpoch(epoch uint64) {
	c.mu.Lock()
	if c.sessionEpoch != epoch {
		c.mu.Unlock()
		return
	}
	toCancel := c.cancelFlightsLocked()
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) cancelFlightsLocked() []context.CancelFunc {
	var toCancel []context.CancelFunc
	for slug, fl := range c.launchersFlights {
		c.launchersGen.bump(slug)
		toCancel = append(toCancel, fl.cancel)
		delete(c.launchersFlights, slug)
	}
	for slug, fl := range c.spaceMDFlights {
		c.mdGen.bump(slug)
		toCancel = append(toCancel, fl.cancel)
		delete(c.spaceMDFlights, slug)
	}
	return toCancel
}

func (c *pageCache) bgBaseLocked() context.Context {
	if c.runCtx != nil {
		return c.runCtx
	}
	return context.Background()
}

func (c *pageCache) invalidateSpaceLocked(slug string) []context.CancelFunc {
	var toCancel []context.CancelFunc
	c.mutGen.bump(slug)
	c.mdGen.bump(slug)
	c.countGen.bump(slug)
	c.launchersGen.bump(slug)
	delete(c.spaceMD, slug)
	delete(c.counts, slug)
	delete(c.launchers, slug)
	delete(c.trackState, slug)
	if fl, ok := c.spaceMDFlights[slug]; ok {
		delete(c.spaceMDFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	if fl, ok := c.launchersFlights[slug]; ok {
		delete(c.launchersFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	return toCancel
}

func (c *pageCache) invalidateSpace(slug string) {
	c.mu.Lock()
	toCancel := c.invalidateSpaceLocked(slug)
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) invalidateSpaceForEpoch(slug string, epoch uint64) {
	c.mu.Lock()
	if c.sessionEpoch != epoch {
		c.mu.Unlock()
		return
	}
	toCancel := c.invalidateSpaceLocked(slug)
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) hasCachedEntryLocked(slug string) bool {
	if _, ok := c.spaceMD[slug]; ok {
		return true
	}
	if _, ok := c.spaceMDFlights[slug]; ok {
		return true
	}
	if _, ok := c.counts[slug]; ok {
		return true
	}
	if _, ok := c.launchers[slug]; ok {
		return true
	}
	if _, ok := c.launchersFlights[slug]; ok {
		return true
	}
	return false
}

func (c *pageCache) setTrackStateLocked(slug string, sig trackSig) []context.CancelFunc {
	if c.trackState == nil {
		c.trackState = make(map[string]trackSig)
	}
	if _, exists := c.trackState[slug]; !exists && len(c.trackState) >= trackStateMaxEntries {
		for k := range c.trackState {
			if !c.hasCachedEntryLocked(k) {
				toCancel := c.invalidateSpaceLocked(k)
				c.trackState[slug] = sig
				return toCancel
			}
		}
		for k := range c.trackState {
			toCancel := c.invalidateSpaceLocked(k)
			c.trackState[slug] = sig
			return toCancel
		}
	}
	c.trackState[slug] = sig
	return nil
}

func (c *pageCache) trackTrack(t Track) {
	c.trackTrackWithEpoch(t, 0, false)
}

func (c *pageCache) trackTrackForEpoch(t Track, epoch uint64) {
	c.trackTrackWithEpoch(t, epoch, true)
}

func (c *pageCache) trackTrackWithEpoch(t Track, epoch uint64, checkEpoch bool) {
	slug := strings.TrimSpace(t.Slug)
	if !isActiveSpace(t) || slug == "" {
		return
	}
	sig := trackSignature(t)
	c.mu.Lock()
	if checkEpoch && c.sessionEpoch != epoch {
		c.mu.Unlock()
		return
	}
	var toCancel []context.CancelFunc
	if oldSig, exists := c.trackState[slug]; exists && oldSig != sig {
		toCancel = append(toCancel, c.invalidateSpaceLocked(slug)...)
	}
	toCancel = append(toCancel, c.setTrackStateLocked(slug, sig)...)
	c.mu.Unlock()
	cancelAll(toCancel)
}

// beginSpaceSaveForEpoch records t's track signature and snapshots its SPACE.md generation
// atomically while the cache is still in session epoch.
func (c *pageCache) beginSpaceSaveForEpoch(t Track, epoch uint64) (uint64, bool) {
	slug := strings.TrimSpace(t.Slug)
	if !isActiveSpace(t) || slug == "" {
		return 0, false
	}
	sig := trackSignature(t)
	c.mu.Lock()
	if c.sessionEpoch != epoch {
		c.mu.Unlock()
		return 0, false
	}
	var toCancel []context.CancelFunc
	if oldSig, exists := c.trackState[slug]; exists && oldSig != sig {
		toCancel = append(toCancel, c.invalidateSpaceLocked(slug)...)
	}
	toCancel = append(toCancel, c.setTrackStateLocked(slug, sig)...)
	gen := c.mdGen.current(slug)
	c.mu.Unlock()
	cancelAll(toCancel)
	return gen, true
}

// reconcileTracks evicts cached entries and cancels in-flight warm fetches for any space that disappeared,
// became archived/non-space, or changed its track revision/categories/policy since the previous snapshot.
func (c *pageCache) reconcileTracks(tracks []Track) {
	c.reconcileTracksWithFence(tracks, 0, false, 0, false)
}

func (c *pageCache) reconcileTracksForEpoch(tracks []Track, epoch uint64) {
	c.reconcileTracksWithFence(tracks, 0, false, epoch, true)
}

// reconcileTracksSnapshotForEpoch reconciles a Tracks snapshot captured after snapSeq in session epoch,
// skipping any space invalidated or mutated after snapSeq, and atomically returns per-space read fences
// so fan-out goroutines cannot commit pre-revocation reads after concurrent invalidations.
func (c *pageCache) reconcileTracksSnapshotForEpoch(tracks []Track, snapSeq, epoch uint64, prioritySlugs ...string) map[string]spaceReadFence {
	return c.reconcileTracksWithFence(tracks, snapSeq, true, epoch, true, prioritySlugs...)
}

func (c *pageCache) reconcileTracksWithFence(tracks []Track, snapSeq uint64, checkSnap bool, epoch uint64, checkEpoch bool, prioritySlugs ...string) map[string]spaceReadFence {
	active := make(map[string]trackSig, len(tracks))
	for _, t := range tracks {
		slug := strings.TrimSpace(t.Slug)
		if !isActiveSpace(t) || slug == "" {
			continue
		}
		if _, dup := active[slug]; dup {
			continue
		}
		active[slug] = trackSignature(t)
	}

	c.mu.Lock()
	if checkEpoch && c.sessionEpoch != epoch {
		c.mu.Unlock()
		return nil
	}
	curEpoch := c.sessionEpoch
	staleSlugs := make(map[string]struct{})
	if checkSnap {
		for slug := range active {
			if c.mutGen.current(slug) > snapSeq {
				staleSlugs[slug] = struct{}{}
			}
		}
	}

	var toCancel []context.CancelFunc
	seen := make(map[string]struct{}, len(c.trackState)+len(c.spaceMD)+len(c.counts)+len(c.launchers))
	addKeys := func(slug string) { seen[slug] = struct{}{} }
	for k := range c.trackState {
		addKeys(k)
	}
	for k := range c.spaceMD {
		addKeys(k)
	}
	for k := range c.spaceMDFlights {
		addKeys(k)
	}
	for k := range c.counts {
		addKeys(k)
	}
	for k := range c.launchers {
		addKeys(k)
	}
	for k := range c.launchersFlights {
		addKeys(k)
	}
	for slug := range seen {
		if checkSnap && c.mutGen.current(slug) > snapSeq {
			staleSlugs[slug] = struct{}{}
			continue
		}
		newSig, ok := active[slug]
		if !ok {
			toCancel = append(toCancel, c.invalidateSpaceLocked(slug)...)
			continue
		}
		if oldSig, hasOld := c.trackState[slug]; hasOld && oldSig != newSig {
			toCancel = append(toCancel, c.invalidateSpaceLocked(slug)...)
			toCancel = append(toCancel, c.setTrackStateLocked(slug, newSig)...)
			continue
		}
		if _, hasOld := c.trackState[slug]; !hasOld {
			toCancel = append(toCancel, c.setTrackStateLocked(slug, newSig)...)
		}
	}
	for _, raw := range prioritySlugs {
		slug := strings.TrimSpace(raw)
		if slug == "" {
			continue
		}
		if _, stale := staleSlugs[slug]; stale {
			continue
		}
		if sig, ok := active[slug]; ok {
			if _, exists := c.trackState[slug]; !exists {
				toCancel = append(toCancel, c.setTrackStateLocked(slug, sig)...)
			}
		}
	}
	for slug, sig := range active {
		if _, stale := staleSlugs[slug]; stale {
			continue
		}
		if _, exists := c.trackState[slug]; exists {
			continue
		}
		if len(c.trackState) >= trackStateMaxEntries {
			break
		}
		toCancel = append(toCancel, c.setTrackStateLocked(slug, sig)...)
	}

	var fences map[string]spaceReadFence
	if checkSnap {
		fences = make(map[string]spaceReadFence, len(active))
		for slug, sig := range active {
			if _, stale := staleSlugs[slug]; stale {
				fences[slug] = spaceReadFence{slug: slug, sig: sig, epoch: curEpoch}
				continue
			}
			trackedSig, tracked := c.trackState[slug]
			if !tracked || trackedSig != sig {
				fences[slug] = spaceReadFence{slug: slug, sig: sig, epoch: curEpoch}
				continue
			}
			fences[slug] = spaceReadFence{
				slug:         slug,
				sig:          sig,
				epoch:        curEpoch,
				mdGen:        c.mdGen.current(slug),
				countGen:     c.countGen.current(slug),
				launchersGen: c.launchersGen.current(slug),
				cacheable:    true,
			}
		}
	}
	c.mu.Unlock()
	cancelAll(toCancel)
	return fences
}

func (c *pageCache) beginSpaceMDRead(slug string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mdGen.current(slug)
}

func (c *pageCache) getSpaceMD(slug string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.spaceMD[slug]
	if !ok || now.After(entry.expires) {
		return "", false
	}
	return entry.content, true
}

func (c *pageCache) getSpaceMDForEpoch(slug string, now time.Time, epoch uint64) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionEpoch != epoch {
		return "", false
	}
	entry, ok := c.spaceMD[slug]
	if !ok || now.After(entry.expires) {
		return "", false
	}
	return entry.content, true
}

// commitSavedSpaceMD updates the cached SPACE.md and track signature for a completed save only if
// no concurrent invalidation, archive, deletion, track change, eviction, reset, or newer save
// invalidated the pre-write epoch. Otherwise it conservatively drops cached SPACE.md without
// resurrecting stale trackState.
func (c *pageCache) commitSavedSpaceMD(t Track, content string, now time.Time, gen uint64) bool {
	return c.commitSavedSpaceMDWithEpoch(t, content, now, gen, 0, false)
}

func (c *pageCache) commitSavedSpaceMDForEpoch(t Track, content string, now time.Time, gen, epoch uint64) bool {
	return c.commitSavedSpaceMDWithEpoch(t, content, now, gen, epoch, true)
}

func (c *pageCache) commitSavedSpaceMDWithEpoch(t Track, content string, now time.Time, gen, epoch uint64, checkEpoch bool) bool {
	slug := strings.TrimSpace(t.Slug)
	if slug == "" || !isActiveSpace(t) {
		return false
	}
	sig := trackSignature(t)
	c.mu.Lock()
	if checkEpoch && c.sessionEpoch != epoch {
		c.mu.Unlock()
		return false
	}
	var toCancel []context.CancelFunc
	oldSig, tracked := c.trackState[slug]
	if c.mdGen.current(slug) != gen || !tracked || oldSig != sig {
		c.mdGen.bump(slug)
		delete(c.spaceMD, slug)
		if fl, ok := c.spaceMDFlights[slug]; ok {
			delete(c.spaceMDFlights, slug)
			toCancel = append(toCancel, fl.cancel)
		}
		c.mu.Unlock()
		cancelAll(toCancel)
		return false
	}
	c.mdGen.bump(slug)
	if fl, ok := c.spaceMDFlights[slug]; ok {
		delete(c.spaceMDFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	toCancel = append(toCancel, c.setTrackStateLocked(slug, sig)...)
	c.setSpaceMDLocked(slug, content, now)
	c.mu.Unlock()
	cancelAll(toCancel)
	return true
}

func (c *pageCache) setSpaceMD(slug, content string, now time.Time) {
	c.mu.Lock()
	c.mdGen.bump(slug)
	var toCancel []context.CancelFunc
	if fl, ok := c.spaceMDFlights[slug]; ok {
		delete(c.spaceMDFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	c.setSpaceMDLocked(slug, content, now)
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) setSpaceMDLocked(slug, content string, now time.Time) {
	if c.spaceMD == nil {
		c.spaceMD = make(map[string]cachedSpaceMD)
	}
	if _, exists := c.spaceMD[slug]; !exists && len(c.spaceMD) >= cacheMaxEntries {
		evictExpiredOrOneSpaceMD(c.spaceMD, now)
	}
	c.spaceMD[slug] = cachedSpaceMD{content: content, expires: now.Add(spaceMDCacheTTL)}
}

func (c *pageCache) invalidateSpaceMD(slug string) {
	c.mu.Lock()
	c.mdGen.bump(slug)
	delete(c.spaceMD, slug)
	var toCancel []context.CancelFunc
	if fl, ok := c.spaceMDFlights[slug]; ok {
		delete(c.spaceMDFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) invalidateSpaceMDForEpoch(slug string, epoch uint64) {
	c.mu.Lock()
	if c.sessionEpoch != epoch {
		c.mu.Unlock()
		return
	}
	c.mdGen.bump(slug)
	delete(c.spaceMD, slug)
	var toCancel []context.CancelFunc
	if fl, ok := c.spaceMDFlights[slug]; ok {
		delete(c.spaceMDFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) getLaunchers(slug string, now time.Time) (TrackLaunchers, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.launchers[slug]
	if !ok || now.After(entry.expires) {
		return TrackLaunchers{}, false
	}
	return entry.value, true
}

func (c *pageCache) getLaunchersForEpoch(slug string, now time.Time, epoch uint64) (TrackLaunchers, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionEpoch != epoch {
		return TrackLaunchers{}, false
	}
	entry, ok := c.launchers[slug]
	if !ok || now.After(entry.expires) {
		return TrackLaunchers{}, false
	}
	return entry.value, true
}

func (c *pageCache) setLaunchersLocked(slug string, val TrackLaunchers, now time.Time) {
	if c.launchers == nil {
		c.launchers = make(map[string]cachedLaunchers)
	}
	if _, exists := c.launchers[slug]; !exists && len(c.launchers) >= cacheMaxEntries {
		evictExpiredOrOneLaunchers(c.launchers, now)
	}
	c.launchers[slug] = cachedLaunchers{value: val, expires: now.Add(launchersCacheTTL)}
}

func (c *pageCache) beginCountRead(slug string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.countGen.current(slug)
}

func (c *pageCache) getCount(slug string, now time.Time) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.counts[slug]
	if !ok || now.After(entry.expires) {
		return 0, false
	}
	return entry.total, true
}

func (c *pageCache) getCountForEpoch(slug string, now time.Time, epoch uint64) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionEpoch != epoch {
		return 0, false
	}
	entry, ok := c.counts[slug]
	if !ok || now.After(entry.expires) {
		return 0, false
	}
	return entry.total, true
}

func (c *pageCache) setCountIfGen(slug string, total int, now time.Time, gen uint64) bool {
	return c.setCountIfGenWithEpoch(slug, total, now, gen, 0, false)
}

func (c *pageCache) setCountIfGenForEpoch(slug string, total int, now time.Time, gen, epoch uint64) bool {
	return c.setCountIfGenWithEpoch(slug, total, now, gen, epoch, true)
}

func (c *pageCache) setCountIfGenWithEpoch(slug string, total int, now time.Time, gen, epoch uint64, checkEpoch bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if (checkEpoch && c.sessionEpoch != epoch) || c.countGen.current(slug) != gen {
		return false
	}
	c.setCountLocked(slug, total, now)
	return true
}

func (c *pageCache) countFenceCurrentLocked(fence spaceReadFence) bool {
	sig, tracked := c.trackState[fence.slug]
	return fence.cacheable && fence.slug != "" && c.sessionEpoch == fence.epoch &&
		c.countGen.current(fence.slug) == fence.countGen && tracked && sig == fence.sig
}

func (c *pageCache) setCountWithFence(fence spaceReadFence, total int, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.countFenceCurrentLocked(fence) {
		return false
	}
	c.setCountLocked(fence.slug, total, now)
	return true
}

func (c *pageCache) setCount(slug string, total int, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.countGen.bump(slug)
	c.setCountLocked(slug, total, now)
}

func (c *pageCache) setCountLocked(slug string, total int, now time.Time) {
	if c.counts == nil {
		c.counts = make(map[string]cachedCount)
	}
	if _, exists := c.counts[slug]; !exists && len(c.counts) >= cacheMaxEntries {
		evictExpiredOrOneCount(c.counts, now)
	}
	c.counts[slug] = cachedCount{total: total, expires: now.Add(siblingCountCacheTTL)}
}

func (c *pageCache) invalidateCount(slug string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.countGen.bump(slug)
	delete(c.counts, slug)
}

func (c *pageCache) invalidateCountForEpoch(slug string, epoch uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionEpoch != epoch {
		return
	}
	c.countGen.bump(slug)
	delete(c.counts, slug)
}

func evictExpiredOrOneSpaceMD(m map[string]cachedSpaceMD, now time.Time) {
	for k, v := range m {
		if now.After(v.expires) {
			delete(m, k)
		}
	}
	if len(m) >= cacheMaxEntries {
		for k := range m {
			delete(m, k)
			return
		}
	}
}

func evictExpiredOrOneLaunchers(m map[string]cachedLaunchers, now time.Time) {
	for k, v := range m {
		if now.After(v.expires) {
			delete(m, k)
		}
	}
	if len(m) >= cacheMaxEntries {
		for k := range m {
			delete(m, k)
			return
		}
	}
}

func evictExpiredOrOneCount(m map[string]cachedCount, now time.Time) {
	for k, v := range m {
		if now.After(v.expires) {
			delete(m, k)
		}
	}
	if len(m) >= cacheMaxEntries {
		for k := range m {
			delete(m, k)
			return
		}
	}
}

// fetchLaunchersBounded reads per-space TrackLaunchers from cache when fresh, otherwise waits at most
// launchersWait in the foreground while allowing a single bounded background warm to populate the cache
// for subsequent switches to the same space.
func (c *pageCache) fetchLaunchersBounded(ctx context.Context, client *Client, slug string) TrackLaunchers {
	val, _ := c.fetchLaunchersBoundedInternal(ctx, client, slug, 0, false, trackSig{}, false)
	return val
}

func (c *pageCache) fetchLaunchersBoundedForEpoch(ctx context.Context, client *Client, slug string, epoch uint64) TrackLaunchers {
	val, _ := c.fetchLaunchersBoundedInternal(ctx, client, slug, epoch, true, trackSig{}, false)
	return val
}

func (c *pageCache) fetchLaunchersBoundedFenced(ctx context.Context, client *Client, fence spaceReadFence) (TrackLaunchers, error) {
	if !fence.cacheable {
		if ctx.Err() != nil {
			return TrackLaunchers{}, ctx.Err()
		}
		lCtx, cancel := context.WithTimeout(ctx, launchersWait)
		defer cancel()
		val, err := client.TrackLaunchers(lCtx, fence.slug)
		if err != nil {
			return TrackLaunchers{}, err
		}
		return val, nil
	}
	return c.fetchLaunchersBoundedInternal(ctx, client, fence.slug, fence.epoch, true, fence.sig, true)
}

func (c *pageCache) fetchLaunchersBoundedInternal(ctx context.Context, client *Client, slug string, epoch uint64, checkEpoch bool, expectedSig trackSig, checkSig bool) (TrackLaunchers, error) {
	now := clock()
	c.mu.Lock()
	if checkEpoch && c.sessionEpoch != epoch {
		c.mu.Unlock()
		return TrackLaunchers{}, nil
	}
	if checkSig {
		if sig, tracked := c.trackState[slug]; !tracked || sig != expectedSig {
			c.mu.Unlock()
			return TrackLaunchers{}, nil
		}
	}
	curEpoch := c.sessionEpoch
	if entry, ok := c.launchers[slug]; ok && !now.After(entry.expires) {
		val := entry.value
		c.mu.Unlock()
		return val, nil
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return TrackLaunchers{}, ctx.Err()
	}
	if c.runCtx != nil && c.runCtx.Err() != nil {
		c.mu.Unlock()
		return TrackLaunchers{}, c.runCtx.Err()
	}
	wait := launchersWait
	bgWait := max(bgWarmWait, wait)
	if c.launchersFlights == nil {
		c.launchersFlights = make(map[string]*flight[TrackLaunchers])
	}
	f := c.launchersFlights[slug]
	if f == nil {
		if len(c.launchersFlights) >= cacheMaxEntries {
			c.mu.Unlock()
			return TrackLaunchers{}, nil
		}
		var release func()
		if c.drain != nil {
			var ok bool
			release, ok = c.drain.Begin()
			if !ok {
				c.mu.Unlock()
				lCtx, cancel := context.WithTimeout(ctx, wait)
				defer cancel()
				val, err := client.TrackLaunchers(lCtx, slug)
				if err != nil {
					return TrackLaunchers{}, err
				}
				return val, nil
			}
		}
		bgCtx, cancel := context.WithTimeout(c.bgBaseLocked(), bgWait)
		f = &flight[TrackLaunchers]{
			done:   make(chan struct{}),
			cancel: cancel,
			gen:    c.launchersGen.current(slug),
			epoch:  curEpoch,
			sig:    expectedSig,
			hasSig: checkSig,
		}
		c.launchersFlights[slug] = f
		go func(fl *flight[TrackLaunchers], bgCtx context.Context, cancel context.CancelFunc, release func()) {
			if release != nil {
				defer release()
			}
			defer cancel()
			val, err := client.TrackLaunchers(bgCtx, slug)
			var toCancel []context.CancelFunc
			c.mu.Lock()
			stale := c.sessionEpoch != fl.epoch || c.launchersGen.current(slug) != fl.gen
			if !stale && fl.hasSig {
				if sig, tracked := c.trackState[slug]; !tracked || sig != fl.sig {
					stale = true
				}
			}
			if c.launchersFlights[slug] == fl {
				delete(c.launchersFlights, slug)
			}
			fl.val, fl.err, fl.stale = val, err, stale
			if !stale {
				if err == nil {
					c.setLaunchersLocked(slug, val, clock())
				} else if spaceAccessDenied(err) {
					toCancel = c.invalidateSpaceLocked(slug)
				}
			}
			c.mu.Unlock()
			cancelAll(toCancel)
			close(fl.done)
		}(f, bgCtx, cancel, release)
	}
	c.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-f.done:
		c.mu.Lock()
		stillValid := c.sessionEpoch == curEpoch && !f.stale && c.launchersGen.current(slug) == f.gen
		if stillValid && checkSig {
			if sig, tracked := c.trackState[slug]; !tracked || sig != expectedSig {
				stillValid = false
			}
		}
		if stillValid {
			val, err := f.val, f.err
			c.mu.Unlock()
			if err != nil {
				return TrackLaunchers{}, err
			}
			return val, nil
		}
		if !f.stale && f.err != nil && spaceAccessDenied(f.err) && c.sessionEpoch == curEpoch {
			err := f.err
			c.mu.Unlock()
			return TrackLaunchers{}, err
		}
		if c.sessionEpoch == curEpoch {
			sigOK := !checkSig
			if checkSig {
				if sig, tracked := c.trackState[slug]; tracked && sig == expectedSig {
					sigOK = true
				}
			}
			if sigOK {
				if entry, ok := c.launchers[slug]; ok && !clock().After(entry.expires) {
					val := entry.value
					c.mu.Unlock()
					return val, nil
				}
			}
		}
		c.mu.Unlock()
		return TrackLaunchers{}, nil
	case <-timer.C:
		return TrackLaunchers{}, nil
	case <-ctx.Done():
		return TrackLaunchers{}, ctx.Err()
	}
}

// fetchSpaceMDBounded reads SPACE.md from cache when fresh, otherwise waits at most wait in the foreground
// while allowing a single bounded background warm to populate the cache if the node responds slowly.
func (c *pageCache) fetchSpaceMDBounded(ctx context.Context, client *Client, slug string, wait time.Duration) (string, error) {
	return c.fetchSpaceMDBoundedInternal(ctx, client, slug, wait, 0, false, trackSig{}, false)
}

func (c *pageCache) fetchSpaceMDBoundedForEpoch(ctx context.Context, client *Client, slug string, wait time.Duration, epoch uint64) (string, error) {
	return c.fetchSpaceMDBoundedInternal(ctx, client, slug, wait, epoch, true, trackSig{}, false)
}

func (c *pageCache) fetchSpaceMDBoundedFenced(ctx context.Context, client *Client, fence spaceReadFence, wait time.Duration) (string, error) {
	if !fence.cacheable {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		mdCtx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		md, err := client.SpaceMD(mdCtx, fence.slug)
		return md.Content, err
	}
	return c.fetchSpaceMDBoundedInternal(ctx, client, fence.slug, wait, fence.epoch, true, fence.sig, true)
}

func (c *pageCache) fetchSpaceMDBoundedInternal(ctx context.Context, client *Client, slug string, wait time.Duration, epoch uint64, checkEpoch bool, expectedSig trackSig, checkSig bool) (string, error) {
	now := clock()
	c.mu.Lock()
	if checkEpoch && c.sessionEpoch != epoch {
		c.mu.Unlock()
		return "", context.Canceled
	}
	if checkSig {
		if sig, tracked := c.trackState[slug]; !tracked || sig != expectedSig {
			c.mu.Unlock()
			return "", context.Canceled
		}
	}
	curEpoch := c.sessionEpoch
	if entry, ok := c.spaceMD[slug]; ok && !now.After(entry.expires) {
		c.mu.Unlock()
		return entry.content, nil
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return "", ctx.Err()
	}
	if c.runCtx != nil && c.runCtx.Err() != nil {
		c.mu.Unlock()
		return "", c.runCtx.Err()
	}
	bgWait := max(bgWarmWait, wait)
	if c.spaceMDFlights == nil {
		c.spaceMDFlights = make(map[string]*flight[string])
	}
	f := c.spaceMDFlights[slug]
	if f == nil {
		if len(c.spaceMDFlights) >= cacheMaxEntries {
			c.mu.Unlock()
			return "", context.DeadlineExceeded
		}
		var release func()
		if c.drain != nil {
			var ok bool
			release, ok = c.drain.Begin()
			if !ok {
				c.mu.Unlock()
				mdCtx, cancel := context.WithTimeout(ctx, wait)
				defer cancel()
				md, err := client.SpaceMD(mdCtx, slug)
				return md.Content, err
			}
		}
		bgCtx, cancel := context.WithTimeout(c.bgBaseLocked(), bgWait)
		f = &flight[string]{
			done:   make(chan struct{}),
			cancel: cancel,
			gen:    c.mdGen.current(slug),
			epoch:  curEpoch,
			sig:    expectedSig,
			hasSig: checkSig,
		}
		c.spaceMDFlights[slug] = f
		go func(fl *flight[string], bgCtx context.Context, cancel context.CancelFunc, release func()) {
			if release != nil {
				defer release()
			}
			defer cancel()
			md, err := client.SpaceMD(bgCtx, slug)
			var toCancel []context.CancelFunc
			c.mu.Lock()
			stale := c.sessionEpoch != fl.epoch || c.mdGen.current(slug) != fl.gen
			if !stale && fl.hasSig {
				if sig, tracked := c.trackState[slug]; !tracked || sig != fl.sig {
					stale = true
				}
			}
			if c.spaceMDFlights[slug] == fl {
				delete(c.spaceMDFlights, slug)
			}
			fl.val, fl.err, fl.stale = md.Content, err, stale
			if !stale {
				if err == nil {
					c.setSpaceMDLocked(slug, md.Content, clock())
				} else if spaceMDGone(err) {
					toCancel = c.invalidateSpaceLocked(slug)
				}
			}
			c.mu.Unlock()
			cancelAll(toCancel)
			close(fl.done)
		}(f, bgCtx, cancel, release)
	}
	c.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-f.done:
		c.mu.Lock()
		stillValid := c.sessionEpoch == curEpoch && !f.stale && c.mdGen.current(slug) == f.gen
		if stillValid && checkSig {
			if sig, tracked := c.trackState[slug]; !tracked || sig != expectedSig {
				stillValid = false
			}
		}
		if stillValid {
			val, err := f.val, f.err
			c.mu.Unlock()
			return val, err
		}
		if !f.stale && f.err != nil && spaceMDGone(f.err) && c.sessionEpoch == curEpoch {
			err := f.err
			c.mu.Unlock()
			return "", err
		}
		if c.sessionEpoch == curEpoch {
			sigOK := !checkSig
			if checkSig {
				if sig, tracked := c.trackState[slug]; tracked && sig == expectedSig {
					sigOK = true
				}
			}
			if sigOK {
				if entry, ok := c.spaceMD[slug]; ok && !clock().After(entry.expires) {
					content := entry.content
					c.mu.Unlock()
					return content, nil
				}
			}
		}
		c.mu.Unlock()
		return "", context.Canceled
	case <-timer.C:
		return "", context.DeadlineExceeded
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
