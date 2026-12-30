package main

import (
	"cmp"
	"context"
	crand "crypto/rand"
	"encoding/json"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// testIO records the old engine fixtures at the private I/O boundary. The real
// journal, leases and control tools have separate tests in the host.
type testIO struct {
	ht       *historyTest
	instance string
	calls    sync.Mutex
	held     *string
	key      []byte
	last     map[string]string
}

func (ht *historyTest) newRun(instance string) *historyDriver {
	key, err := logKey(ht.data)
	if err != nil {
		ht.t.Fatal(err)
	}
	h := testHost{ht.src, ht}
	return &historyDriver{
		io: &testIO{ht: ht, instance: instance, key: key, last: map[string]string{}}, src: ht.src, assets: h.Assets, cfg: h.History, connected: h.Connected,
		now: ht.clock.Now, sleep: ht.clock.Sleep, rng: rand.New(rand.NewPCG(1, 2)), timeout: CallTimeout,
		pressureProbe: h.pressureSnapshot, pressure: newPressureController(defaultPressurePolicy()), cursorBatchLimit: defaultCursorBatchLimit,
		logf: h.Logf, notify: h.Stopped,
	}
}
func (r *testIO) order(source, chat string) string     { return historyHash(r.key, source, chat) }
func (r *testIO) keyOf(m history.SourceMessage) string { return historyKey(m) }
func (r *testIO) beginCall(method, chat string) (bool, error) {
	if r.calls.TryLock() {
		return false, nil
	}
	r.calls.Lock()
	return true, nil
}
func (r *testIO) endCall() { r.calls.Unlock() }
func (r *testIO) lease(op, source string) (bool, error) {
	switch op {
	case "take":
		r.held = &r.instance
	case "release":
		r.held = nil
	}
	return true, nil
}

// A withdrawn plan becomes not_approved on the next poll. A missing plan
// likewise becomes no_plan. Keep the more specific cause in LastStop.
func blockState(code string) string {
	switch code {
	case "plan_changed":
		return "not_approved"
	case "plan_gone":
		return "no_plan"
	case "plan_save_failed":
		return "stopped"
	}
	return code
}

func (r *testIO) block(source string, why historyReason) bool {
	state := blockState(why.Code)
	if st := readStatus(r.ht.data)[source]; st.State == state && st.LastStop != nil && (st.LastStop.Code == why.Code || why.Code == state && blockState(st.LastStop.Code) == state) {
		return false
	}
	if why.Code != "" {
		_ = r.updateStatus(source, func(st *sourceStatus) {
			st.State, st.Until = state, time.Time{}
			st.LastStop = &statusEvent{At: r.ht.clock.Now(), historyReason: why}
		})
	}
	prev := r.last[source]
	if why.Code != "" && why.Code == state && blockState(prev) == state {
		return false
	}
	r.last[source] = why.Code
	return prev != why.Code
}
func (r *testIO) log(l logLine) error { return appendLog(r.ht.data, time.UTC, l) }
func (r *testIO) status(source string) (sourceStatus, error) {
	all, err := readStatusErr(r.ht.data)
	return all[source], err
}
func (r *testIO) updateStatus(source string, edit func(*sourceStatus)) error {
	return updateStatus(r.ht.data, source, edit)
}

func (a *testAssets) commit(ctx context.Context, r history.KBHistoryRead, st *history.HistoryState, msgs []history.SourceMessage, opt history.KBHistoryWindow) error {
	if _, stop := a.ReadStop(); stop {
		return history.ErrDownloadAborted
	}
	if len(msgs) > 0 {
		n, err := a.WriteHistory(ctx, r, msgs, opt)
		if err != nil {
			return err
		}
		if !(st.Positions != nil && st.Positions.WindowsDone && st.State == history.HistoryDone && !slices.ContainsFunc(msgs, func(m history.SourceMessage) bool { return m.Type != history.TypeOmitted })) {
			st.Written += n
		}
	}
	return a.PutHistoryState(archiveID(r.Chat.Source, r.Chat.ID), *st)
}

type testIndex struct {
	*historyAnchorsCache
	Anchors []history.HistoryAnchor
	dir     string
}

func (i *testIndex) anchorsForChat(chat string) ([]history.HistoryAnchor, error) {
	var out []history.HistoryAnchor
	for _, h := range i.Anchors {
		if h.Chat == chat {
			out = append(out, h)
		}
	}
	return out, nil
}
func (i *testIndex) scanTimes(visit func(history.HistoryAnchor)) error {
	for _, h := range i.Anchors {
		visit(h)
	}
	return nil
}
func (i *testIndex) stage(rows []history.HistoryAnchor) ([]mergeResult, error) {
	var out []mergeResult
	for _, h := range rows {
		added, up := i.addAnchor(h)
		out = append(out, mergeResult{added, up})
	}
	return out, nil
}
func (i *testIndex) addAnchor(h history.HistoryAnchor) (bool, bool) {
	for k, a := range i.Anchors {
		if a.Chat == h.Chat && a.Position == h.Position {
			return false, mergeHistoryAnchor(&i.Anchors[k], h)
		}
	}
	sanitizeHistoryAnchor(&h)
	i.Anchors = append(i.Anchors, h)
	if !slices.Contains(i.chatOrder, h.Chat) {
		i.chatOrder = append(i.chatOrder, h.Chat)
		i.chatSources[h.Chat] = h.Source
	}
	return true, false
}
func (i *testIndex) save(c *historyAnchorsCache) error {
	if i.dir == "" {
		panic("missing temporary index directory")
	}
	return writeJSONFile(historyAnchorsPath(i.dir, c.Source), i)
}
func historyAnchorsPath(data, source string) string {
	return filepath.Join(Dir(data), "anchors-"+source+".json")
}
func loadHistoryAnchors(data, source string) (*testIndex, error) {
	c := &historyAnchorsCache{Source: source, chatSources: map[string]string{}}
	idx := &testIndex{historyAnchorsCache: c, dir: data}
	c.index = idx
	if _, err := readJSONFile(historyAnchorsPath(data, source), idx); err != nil {
		return nil, err
	}
	for _, h := range idx.Anchors {
		if !slices.Contains(c.chatOrder, h.Chat) {
			c.chatOrder = append(c.chatOrder, h.Chat)
			c.chatSources[h.Chat] = h.Source
		}
	}
	return idx, nil
}
func (a *testAssets) index(source string, summary bool) (*historyAnchorsCache, error) {
	i, err := loadHistoryAnchors(a.dir, source)
	if err != nil {
		return nil, err
	}
	return i.historyAnchorsCache, nil
}

func ListedChats(list []history.HistoryChat) []history.HistoryChat {
	out := make([]history.HistoryChat, 0, len(list))
	for _, c := range list {
		if c.ID == "" {
			continue
		}
		c.Estimate = max(c.Estimate, 0)
		out = append(out, c)
	}
	return out
}

type planGroups struct {
	whole, personal, none []history.HistoryChat
}

func groupPlan(rec Plan, sel Rules) planGroups {
	var g planGroups
	for _, c := range chatViews(rec) {
		switch need := sel.Need(rec.Source(), c); {
		case !need.Read:
			g.none = append(g.none, c)
		case need.Whole:
			g.whole = append(g.whole, c)
		default:
			g.personal = append(g.personal, c)
		}
	}
	for _, list := range [][]history.HistoryChat{g.whole, g.personal, g.none} {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].Estimate != list[j].Estimate {
				return list[i].Estimate > list[j].Estimate
			}
			return list[i].Name < list[j].Name
		})
	}
	return g
}

func seedIndex(c *historyAnchorsCache, hits []history.HistoryAnchor) *historyAnchorsCache {
	c.chatSources = map[string]string{}
	i := &testIndex{historyAnchorsCache: c}
	c.index = i
	for _, h := range hits {
		i.addAnchor(h)
	}
	return c
}
func saveAnchorJournalTestCache(t *testing.T, data string, c *historyAnchorsCache, _ int) {
	t.Helper()
	writeLegacyAnchorCache(t, data, c)
}

func (ps *historyPaceState) resetAdaptiveBackoff(clearResting bool) {
	if ps == nil {
		return
	}
	ps.Mult = 1
	if !clearResting {
		return
	}
	switch ps.Waiting {
	case "", "resting":
		ps.NotBefore = time.Time{}
		ps.Waiting = ""
	}
}

// resetAdaptiveBackoff applies an explicit normal resume to both tracks and records the request for a writer that
// is already running. The version is additive and optional in status.json; the reset fields themselves are what
// older versions read. When a paused top-level state has no paused track (an older document), keep its resting
// deadlines; when any track carries the pause, other tracks may clear their ordinary local rests.
func (st *sourceStatus) resetAdaptiveBackoff() {
	clearResting := st.State != "paused" || st.hasPausedPace()
	st.Pace.resetAdaptiveBackoff(clearResting)
	st.LocalPace.resetAdaptiveBackoff(clearResting)
	if st.State == "resting" {
		if wait, until := st.remainingPacedWait(); wait != "" {
			st.State, st.Until = wait, until
		} else {
			st.State, st.Until = "idle", time.Time{}
		}
	}
	st.BackoffResetVersion++
	st.BackoffResetID = crand.Text()
}

func (st *sourceStatus) remainingPacedWait() (string, time.Time) {
	var bestState string
	var bestUntil time.Time
	for _, ps := range []*historyPaceState{st.Pace, st.LocalPace} {
		if ps == nil || ps.Waiting == "" {
			continue
		}
		if ps.Waiting == "paused" {
			if bestState != "paused" || ps.NotBefore.After(bestUntil) {
				bestState, bestUntil = "paused", ps.NotBefore.UTC()
			}
			continue
		}
		if bestState == "paused" {
			continue
		}
		if bestState == "" || (!ps.NotBefore.IsZero() && (bestUntil.IsZero() || ps.NotBefore.Before(bestUntil))) {
			bestState, bestUntil = ps.Waiting, ps.NotBefore.UTC()
		}
	}
	return bestState, bestUntil
}

// Inject a resume at the exact gate or wait selected by the test. Host tests
// drive the actual tool and check its persisted control fields.
func (ht *historyTest) control(ctx context.Context, tool string, args []byte) (string, error) {
	var a struct {
		Source       string
		Slow, Reset  *bool
		ResetBackoff *bool `json:"reset_backoff"`
		Requeue      bool  `json:"requeue_deferred"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	p, _, err := ht.e.LoadPlan(a.Source)
	if err != nil {
		return "", err
	}
	if p.ApprovedAt() == nil {
		ht.approve(p)
	}
	err = updateStatus(ht.data, a.Source, func(st *sourceStatus) {
		slow := a.Slow != nil && *a.Slow
		reset := cmp.Or(a.ResetBackoff, a.Reset)
		if !slow && (reset != nil && *reset || reset == nil && a.Slow != nil) {
			st.resetAdaptiveBackoff()
		}
		if a.Slow != nil || reset != nil && *reset {
			st.SlowPending, st.SlowUntil = slow, time.Time{}
		}
		if a.Requeue {
			st.requestRequeue()
		}
	})
	if err != nil {
		return "", err
	}
	if a.Requeue && ht.d.io.(*testIO).held == nil {
		p, _, _ := ht.e.LoadPlan(a.Source)
		_, err = releaseDeferredChats(ctx, ht.e, a.Source, p, ht.e.Selection(), ht.clock.Now(), normalizeChatList(ht.cfg.Sources[0].DeferChats))
		if err != nil {
			return "", err
		}
		changeStatus(ht.data, a.Source, func(st *sourceStatus) { st.RequeueDeferred = false })
	}
	return "", ht.e.RemoveStop()
}

func sanitizeHistoryAnchor(a *history.HistoryAnchor) {
	if a.Message == nil || len(a.Message.SenderHandles) == 0 {
		return
	}
	m := *a.Message // identity hints are kept in memory only
	m.SenderHandles = nil
	a.Message = &m
}

func mergeHistoryAnchor(dst *history.HistoryAnchor, src history.HistoryAnchor) bool {
	before := *dst
	dst.Mine = dst.Mine || src.Mine
	dst.Mention = dst.Mention || src.Mention
	if dst.At.IsZero() && !src.At.IsZero() {
		dst.At = src.At
	}
	if dst.Source == "" {
		dst.Source = src.Source
	}
	if dst.Message == nil && src.Message != nil {
		sanitizeHistoryAnchor(&src)
		dst.Message = src.Message
	}
	return *dst != before
}
func historyKey(m history.SourceMessage) string {
	if m.ID != "" {
		return m.ID
	}
	return m.Position + "\x00" + m.At.UTC().Format(time.RFC3339Nano) + "\x00" + m.SenderID + "\x00" + m.Text
}
