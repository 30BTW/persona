package agentprefs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agentsSnoozedKey    = "agents.snoozed"
	maxSnoozedEntries   = 2048
	snoozeStoreTimeout  = 5 * time.Second
	snoozeRetryCooldown = 3 * time.Second
	maxSnoozeHorizon    = 365 * 24 * time.Hour
	minSnoozeHorizon    = 5 * time.Second
)

type snoozeEntry struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	Until     time.Time `json:"until"`
	SnoozedAt time.Time `json:"snoozed_at"`
}

func snoozeKey(machine, session string) string {
	return unreadPromoteKey(machine, session)
}

// LoadSnoozes warms persisted Agent session snoozes from the settings store.
func (c *Component) LoadSnoozes(ctx context.Context) {
	if c.host.Store() == nil {
		return
	}
	c.snoozeWriteMu.Lock()
	defer c.snoozeWriteMu.Unlock()
	_ = c.loadSnoozesLocked(ctx)
}

func (c *Component) loadSnoozesLocked(ctx context.Context) error {
	if c.snoozeSnap.Load() != nil {
		return nil
	}
	m := map[string]snoozeEntry{}
	if st := c.host.Store(); st != nil {
		rctx, cancel := context.WithTimeout(ctx, snoozeStoreTimeout)
		_, err := st.Setting(rctx, agentsSnoozedKey, &m)
		cancel()
		if err != nil {
			return err
		}
	}
	if m == nil {
		m = map[string]snoozeEntry{}
	}
	trimSnoozeCap(m, "", c.now())
	c.snoozeSnap.Store(&m)
	return nil
}

func (c *Component) snoozeReady() bool {
	return c.host.Store() == nil || c.snoozeSnap.Load() != nil
}

func (c *Component) retrySnoozeLoad() {
	if c.snoozeReady() {
		return
	}
	nowNano := c.now().UnixNano()
	if retryAfter := c.snoozeRetryAt.Load(); retryAfter != 0 && nowNano < retryAfter {
		return
	}
	if !c.snoozeRetrying.CompareAndSwap(false, true) {
		return
	}
	baseCtx := c.host.RunCtx()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	go func() {
		defer c.snoozeRetrying.Store(false)
		c.snoozeWriteMu.Lock()
		wasLoaded := c.snoozeSnap.Load() != nil
		err := c.loadSnoozesLocked(baseCtx)
		loaded := c.snoozeSnap.Load()
		hasEntries := !wasLoaded && err == nil && loaded != nil && len(*loaded) > 0
		c.snoozeWriteMu.Unlock()
		if err != nil {
			c.snoozeRetryAt.Store(c.now().Add(snoozeRetryCooldown).UnixNano())
			return
		}
		c.snoozeRetryAt.Store(0)
		// An empty store matches the "not snoozed" answer the unloaded read already gave; only active
		// persisted snoozes change row decoration and need the list republished.
		if hasEntries {
			c.host.UnreadChanged(true)
		}
	}()
}

// SnoozeRev returns a monotonic counter incremented on every persisted snooze mutation.
func (c *Component) SnoozeRev() uint64 {
	return c.snoozeRev.Load()
}

// SnoozedEntry returns the active snooze entry (deadline and snoozed_at) for sessionID or its aliases at now.
func (c *Component) SnoozedEntry(machine, sessionID string, aliases []string, now time.Time) (until, snoozedAt time.Time) {
	canon := c.canonMachine(machine)
	if canon == "" || sessionID == "" {
		return time.Time{}, time.Time{}
	}
	snap := c.snoozeSnap.Load()
	if snap == nil {
		if c.host.Store() != nil {
			c.retrySnoozeLoad()
		}
		return time.Time{}, time.Time{}
	}
	if len(*snap) == 0 {
		return time.Time{}, time.Time{}
	}
	now = now.UTC().Round(0)
	check := func(id string) {
		if id == "" {
			return
		}
		if e, ok := (*snap)[snoozeKey(canon, id)]; ok && e.Until.After(now) && e.Until.After(until) {
			until = e.Until.UTC().Round(0)
			snoozedAt = e.SnoozedAt.UTC().Round(0)
		}
	}
	check(sessionID)
	for _, alias := range aliases {
		check(alias)
	}
	return until, snoozedAt
}

// SnoozedUntil returns the active future snooze deadline for sessionID (or any of its aliases) on machine at now.
// Expired entries return the zero time immediately without requiring a database write first.
func (c *Component) SnoozedUntil(machine, sessionID string, aliases []string, now time.Time) time.Time {
	until, _ := c.SnoozedEntry(machine, sessionID, aliases, now)
	return until
}

// IsSnoozed reports whether row (or any of its aliases) is actively snoozed at now.
func (c *Component) IsSnoozed(machine string, row proto.Session, now time.Time) bool {
	return !c.SnoozedUntil(machine, row.SessionID, row.Aliases(), now).IsZero()
}

// ApplySnoozes decorates each row in list with its active snooze deadline at now and returns the earliest future
// snooze expiry among list so the publisher can schedule a timed republish when the snooze elapses.
// If a snoozed session has a newer user-actionable activity since snoozed_at (working, needs_you, or pending
// interactions), its snooze is automatically cleared so the row wakes immediately.
func (c *Component) ApplySnoozes(machine string, list []proto.Session, now time.Time) time.Time {
	if !c.snoozeReady() {
		c.retrySnoozeLoad()
	}
	now = now.UTC().Round(0)
	var earliest time.Time
	type wakeTarget struct {
		id      string
		aliases []string
	}
	var toWake []wakeTarget
	for i := range list {
		row := &list[i]
		if row.Assistant && !row.IsListedInAgents() {
			row.SetSnoozedUntil(time.Time{})
			continue
		}
		until, snoozedAt := c.SnoozedEntry(machine, row.SessionID, row.Aliases(), now)
		if until.IsZero() {
			row.SetSnoozedUntil(time.Time{})
			continue
		}
		if shouldAutoWakeSnooze(row, snoozedAt) {
			row.SetSnoozedUntil(time.Time{})
			toWake = append(toWake, wakeTarget{id: row.SessionID, aliases: slices.Clone(row.Aliases())})
			continue
		}
		row.SetSnoozedUntil(until)
		if earliest.IsZero() || until.Before(earliest) {
			earliest = until
		}
	}
	if len(toWake) > 0 {
		baseCtx := c.host.RunCtx()
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		go func() {
			for _, w := range toWake {
				_, _ = c.ClearSnooze(baseCtx, machine, w.id, w.aliases, false)
			}
		}()
	}
	return earliest
}

func shouldAutoWakeSnooze(row *proto.Session, snoozedAt time.Time) bool {
	if row == nil || snoozedAt.IsZero() {
		return false
	}
	// Only an actual turn update strictly newer than snoozedAt auto-wakes during projection.
	// Real-time transitions (entering working, turn end, new interaction cards, user messages) also clear snooze directly.
	if row.UpdatedAt.IsZero() || !row.UpdatedAt.After(snoozedAt) {
		return false
	}
	if row.Status == proto.StatusWorking || row.State == proto.StateWorking {
		return true
	}
	if row.State == proto.StateNeedsYou || row.PendingInteractions > 0 {
		return true
	}
	if row.State == proto.StateUnread {
		return true
	}
	return false
}

// SetSnooze persists an active snooze deadline for (machine, session) and triggers a list republish.
func (c *Component) SetSnooze(ctx context.Context, machine, session string, aliases []string, until time.Time) (time.Time, error) {
	if machine == "" || session == "" {
		return time.Time{}, errors.New("machine_id and session_id are required")
	}
	if err := assistantwire.ValidateSubagentStartField(machine, 128, "machine_id"); err != nil {
		return time.Time{}, err
	}
	if err := assistantwire.ValidateSubagentStartField(session, 256, "session_id"); err != nil {
		return time.Time{}, err
	}
	canon := c.canonMachine(machine)
	if err := assistantwire.ValidateSubagentStartField(canon, 128, "machine_id"); err != nil {
		return time.Time{}, err
	}
	st := c.host.Store()
	if st == nil {
		return time.Time{}, errors.New("Agent session snooze needs a database")
	}
	until = until.UTC().Round(0)
	now := c.now()
	if until.IsZero() || !until.After(now.Add(minSnoozeHorizon)) {
		return time.Time{}, errors.New("until must be a future RFC 3339 timestamp")
	}
	if until.After(now.Add(maxSnoozeHorizon)) {
		return time.Time{}, errors.New("until must be within 365 days")
	}
	c.snoozeWriteMu.Lock()
	if err := c.loadSnoozesLocked(ctx); err != nil {
		c.snoozeWriteMu.Unlock()
		return time.Time{}, err
	}
	cur := *c.snoozeSnap.Load()
	next := make(map[string]snoozeEntry, len(cur)+1)
	for k, v := range cur {
		if v.Until.After(now) {
			next[k] = v
		}
	}
	for _, alias := range aliases {
		if alias != "" && alias != session {
			delete(next, snoozeKey(canon, alias))
		}
	}
	key := snoozeKey(canon, session)
	next[key] = snoozeEntry{
		MachineID: canon,
		SessionID: session,
		Until:     until,
		SnoozedAt: now,
	}
	trimSnoozeCap(next, key, now)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snoozeStoreTimeout)
	err := st.PutSetting(wctx, agentsSnoozedKey, next)
	cancel()
	if err != nil {
		c.snoozeWriteMu.Unlock()
		return time.Time{}, err
	}
	c.snoozeSnap.Store(&next)
	c.snoozeRev.Add(1)
	c.snoozeWriteMu.Unlock()
	c.host.UnreadChanged(true)
	return until, nil
}

// ClearSnooze removes any snooze entry matching (machine, session) or its aliases.
// Returns true when an active or stored entry was removed and persisted.
func (c *Component) ClearSnooze(ctx context.Context, machine, session string, aliases []string, republish bool) (bool, error) {
	if machine == "" || session == "" {
		return false, nil
	}
	canon := c.canonMachine(machine)
	if canon == "" {
		return false, nil
	}
	keys := make([]string, 0, 1+len(aliases))
	keys = append(keys, snoozeKey(canon, session))
	for _, alias := range aliases {
		if alias != "" && alias != session {
			keys = append(keys, snoozeKey(canon, alias))
		}
	}
	// Fast path: avoid acquiring write lock or touching DB when snapshot is loaded and has no matching entry.
	if snap := c.snoozeSnap.Load(); snap != nil {
		found := false
		for _, k := range keys {
			if _, ok := (*snap)[k]; ok {
				found = true
				break
			}
		}
		if !found {
			return false, nil
		}
	}
	st := c.host.Store()
	c.snoozeWriteMu.Lock()
	if err := c.loadSnoozesLocked(ctx); err != nil {
		c.snoozeWriteMu.Unlock()
		return false, err
	}
	cur := *c.snoozeSnap.Load()
	matched := false
	for _, k := range keys {
		if _, ok := cur[k]; ok {
			matched = true
			break
		}
	}
	if !matched {
		c.snoozeWriteMu.Unlock()
		return false, nil
	}
	now := c.now()
	next := make(map[string]snoozeEntry, len(cur))
	drop := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		drop[k] = struct{}{}
	}
	for k, v := range cur {
		if _, rm := drop[k]; rm || !v.Until.After(now) {
			continue
		}
		next[k] = v
	}
	if st != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snoozeStoreTimeout)
		err := st.PutSetting(wctx, agentsSnoozedKey, next)
		cancel()
		if err != nil {
			c.snoozeWriteMu.Unlock()
			return false, err
		}
	}
	c.snoozeSnap.Store(&next)
	c.snoozeRev.Add(1)
	c.snoozeWriteMu.Unlock()
	if republish {
		c.host.UnreadChanged(true)
	}
	return true, nil
}

// PruneExpiredSnoozes deletes expired snooze records from the persisted settings store.
func (c *Component) PruneExpiredSnoozes(ctx context.Context, now time.Time) int {
	now = now.UTC().Round(0)
	if snap := c.snoozeSnap.Load(); snap != nil {
		expired := 0
		for _, e := range *snap {
			if !e.Until.After(now) {
				expired++
			}
		}
		if expired == 0 {
			return 0
		}
	} else if c.host.Store() == nil {
		return 0
	}
	c.snoozeWriteMu.Lock()
	defer c.snoozeWriteMu.Unlock()
	if err := c.loadSnoozesLocked(ctx); err != nil {
		return 0
	}
	cur := *c.snoozeSnap.Load()
	removed := 0
	for _, e := range cur {
		if !e.Until.After(now) {
			removed++
		}
	}
	if removed == 0 {
		return 0
	}
	next := make(map[string]snoozeEntry, len(cur)-removed)
	for k, e := range cur {
		if e.Until.After(now) {
			next[k] = e
		}
	}
	if st := c.host.Store(); st != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snoozeStoreTimeout)
		err := st.PutSetting(wctx, agentsSnoozedKey, next)
		cancel()
		if err != nil {
			return 0
		}
	}
	c.snoozeSnap.Store(&next)
	c.snoozeRev.Add(1)
	return removed
}

func trimSnoozeCap(next map[string]snoozeEntry, keepKey string, now time.Time) {
	for k, v := range next {
		if k != keepKey && !v.Until.After(now) {
			delete(next, k)
		}
	}
	if len(next) <= maxSnoozedEntries {
		return
	}
	keys := make([]string, 0, len(next))
	for k := range next {
		if k != keepKey {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b string) int {
		if cmpAt := next[a].Until.Compare(next[b].Until); cmpAt != 0 {
			return cmpAt
		}
		return strings.Compare(a, b)
	})
	for i := 0; len(next) > maxSnoozedEntries && i < len(keys); i++ {
		delete(next, keys[i])
	}
}

func decodeSnoozeBody(body []byte) (time.Time, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return time.Time{}, errors.New("request body must be a JSON object with until")
	}
	var obj map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&obj); err != nil {
		return time.Time{}, err
	}
	if obj == nil {
		return time.Time{}, errors.New("request body must be a JSON object")
	}
	if dec.More() {
		return time.Time{}, errors.New("unexpected trailing JSON")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return time.Time{}, errors.New("unexpected trailing JSON")
	}
	for k := range obj {
		if k != "until" {
			return time.Time{}, errors.New("unknown field " + k)
		}
	}
	raw, ok := obj["until"]
	if !ok {
		return time.Time{}, errors.New("until is required")
	}
	raw = bytes.TrimSpace(raw)
	if bytes.Equal(raw, []byte("null")) {
		return time.Time{}, errors.New("until must be an RFC 3339 timestamp")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return time.Time{}, errors.New("until must be an RFC 3339 timestamp")
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("until must be an RFC 3339 timestamp")
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, errors.New("until must be an RFC 3339 timestamp")
	}
	return parsed.UTC().Round(0), nil
}

func (c *Component) snoozeRoutes() {
	c.host.Handle("POST /api/v1/sessions/{mid}/{sid}/snooze", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) || strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader)) != "" {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may snooze Agent sessions"))
			return
		}
		mid := r.PathValue("mid")
		sid := r.PathValue("sid")
		if mid == "" || sid == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("machine_id and session_id are required"))
			return
		}
		if err := assistantwire.ValidateSubagentStartField(mid, 128, "machine_id"); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := assistantwire.ValidateSubagentStartField(sid, 256, "session_id"); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		mid = c.canonMachine(mid)
		body, err := io.ReadAll(io.LimitReader(r.Body, 4096+1))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if len(body) > 4096 {
			apierr.Write(w, http.StatusRequestEntityTooLarge, errors.New("request body is too large"))
			return
		}
		until, err := decodeSnoozeBody(body)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		row, ok := c.liveActiveSession(r.Context(), mid, sid)
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("session is not available"))
			return
		}
		if row.Assistant && !row.IsListedInAgents() {
			apierr.Write(w, http.StatusBadRequest, errors.New("only Agent sessions may be snoozed"))
			return
		}
		saved, err := c.SetSnooze(r.Context(), mid, row.SessionID, row.Aliases(), until)
		if err != nil {
			if strings.Contains(err.Error(), "database") {
				apierr.Write(w, http.StatusServiceUnavailable, err)
			} else {
				apierr.Write(w, http.StatusBadRequest, err)
			}
			return
		}
		apierr.WriteJSON(w, struct {
			OK           bool      `json:"ok"`
			MachineID    string    `json:"machine_id"`
			SessionID    string    `json:"session_id"`
			SnoozedUntil time.Time `json:"snoozed_until"`
		}{
			OK:           true,
			MachineID:    mid,
			SessionID:    row.SessionID,
			SnoozedUntil: saved,
		})
	})
	c.host.Handle("DELETE /api/v1/sessions/{mid}/{sid}/snooze", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) || strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader)) != "" {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may clear Agent session snooze"))
			return
		}
		mid := r.PathValue("mid")
		sid := r.PathValue("sid")
		if mid == "" || sid == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("machine_id and session_id are required"))
			return
		}
		if err := assistantwire.ValidateSubagentStartField(mid, 128, "machine_id"); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := assistantwire.ValidateSubagentStartField(sid, 256, "session_id"); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		mid = c.canonMachine(mid)
		var aliases []string
		targetID := sid
		if row, ok := c.lookupLiveSession(r.Context(), mid, sid); ok {
			if row.SessionID != "" {
				targetID = row.SessionID
			}
			aliases = append([]string{sid}, row.Aliases()...)
		}
		if _, err := c.ClearSnooze(r.Context(), mid, targetID, aliases, true); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, struct {
			OK        bool   `json:"ok"`
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
		}{
			OK:        true,
			MachineID: mid,
			SessionID: targetID,
		})
	})
}
