package agentprefs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	sessionsHiddenKey    = "sessions.hidden"
	maxHiddenSessions    = 5000
	hiddenStoreTimeout   = 5 * time.Second
	hiddenRetryCooldown  = 3 * time.Second
	hiddenReasonMaxRunes = 240
	hiddenBodyLimit      = 4096
)

type hiddenSessionEntry struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	HiddenAt  time.Time `json:"hidden_at"`
	Reason    string    `json:"reason,omitempty"`
	Source    string    `json:"source,omitempty"`
}

func hiddenSessionKey(machine, session string) string {
	return unreadPromoteKey(machine, session)
}

func (c *Component) hiddenReady() bool {
	return c.host.Store() == nil || c.hiddenSnap.Load() != nil
}

// LoadHiddenSessions warms persisted per-session visibility entries from the settings store.
func (c *Component) LoadHiddenSessions(ctx context.Context) {
	if c.host.Store() == nil {
		return
	}
	c.hiddenWriteMu.Lock()
	defer c.hiddenWriteMu.Unlock()
	_ = c.loadHiddenLocked(ctx)
}

func (c *Component) loadHiddenLocked(ctx context.Context) error {
	if c.hiddenSnap.Load() != nil {
		return nil
	}
	m := map[string]hiddenSessionEntry{}
	if st := c.host.Store(); st != nil {
		rctx, cancel := context.WithTimeout(ctx, hiddenStoreTimeout)
		_, err := st.Setting(rctx, sessionsHiddenKey, &m)
		cancel()
		if err != nil {
			return err
		}
	}
	if m == nil {
		m = map[string]hiddenSessionEntry{}
	}
	c.hiddenSnap.Store(&m)
	return nil
}

func (c *Component) retryHiddenLoad() {
	if c.hiddenReady() {
		return
	}
	nowNano := c.now().UnixNano()
	if retryAfter := c.hiddenRetryAt.Load(); retryAfter != 0 && nowNano < retryAfter {
		return
	}
	if !c.hiddenRetrying.CompareAndSwap(false, true) {
		return
	}
	baseCtx := c.host.RunCtx()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	go func() {
		defer c.hiddenRetrying.Store(false)
		c.hiddenWriteMu.Lock()
		wasLoaded := c.hiddenSnap.Load() != nil
		err := c.loadHiddenLocked(baseCtx)
		loaded := c.hiddenSnap.Load()
		hasEntries := !wasLoaded && err == nil && loaded != nil && len(*loaded) > 0
		c.hiddenWriteMu.Unlock()
		if err != nil {
			c.hiddenRetryAt.Store(c.now().Add(hiddenRetryCooldown).UnixNano())
			return
		}
		c.hiddenRetryAt.Store(0)
		// Before the load every row answered "not hidden". An empty store leaves that answer unchanged, so
		// republishing would only copy the fleet again; persisted marks are what the list must show now.
		if hasEntries {
			c.host.UnreadChanged(true)
		}
	}()
}

// IsSessionHidden reports whether sessionID (or any of its aliases) on machine is individually hidden.
func (c *Component) IsSessionHidden(machine, sessionID string, aliases []string) bool {
	canon := c.canonMachine(machine)
	if canon == "" || sessionID == "" {
		return false
	}
	snap := c.hiddenSnap.Load()
	if snap == nil {
		if c.host.Store() != nil {
			c.retryHiddenLoad()
		}
		return false
	}
	if len(*snap) == 0 {
		return false
	}
	if _, ok := (*snap)[hiddenSessionKey(canon, sessionID)]; ok {
		return true
	}
	for _, alias := range aliases {
		if alias != "" {
			if _, ok := (*snap)[hiddenSessionKey(canon, alias)]; ok {
				return true
			}
		}
	}
	return false
}

// ApplyHiddenSessions stamps SessionHidden on each coding-agent row in list.
func (c *Component) ApplyHiddenSessions(machine string, list []proto.Session) {
	if len(list) == 0 {
		return
	}
	if !c.hiddenReady() {
		c.retryHiddenLoad()
	}
	for i := range list {
		c.ApplyHiddenSession(machine, &list[i])
	}
}

// ApplyHiddenSession stamps SessionHidden on a single coding-agent row.
func (c *Component) ApplyHiddenSession(machine string, row *proto.Session) {
	if row == nil {
		return
	}
	if row.Assistant {
		row.SetSessionHidden(false)
		return
	}
	row.SetSessionHidden(c.IsSessionHidden(machine, row.SessionID, row.Aliases()))
}

func (c *Component) notifyHiddenChanged(machine string) {
	if c.hiddenChanged != nil {
		c.hiddenChanged(machine)
		return
	}
	c.host.UnreadChanged(true)
}

func trimHiddenCap(next map[string]hiddenSessionEntry, keepKey string) {
	for len(next) > maxHiddenSessions {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range next {
			if k == keepKey {
				continue
			}
			if oldestKey == "" || v.HiddenAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.HiddenAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(next, oldestKey)
	}
}

func clampHiddenReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	runes := []rune(reason)
	if len(runes) > hiddenReasonMaxRunes {
		return string(runes[:hiddenReasonMaxRunes])
	}
	return reason
}

// HideSession marks a coding-agent session as individually hidden without archiving or closing it.
func (c *Component) HideSession(ctx context.Context, machine, session, reason, source string) (assistantwire.HiddenSessionEntry, error) {
	canon := c.canonMachine(machine)
	session = strings.TrimSpace(session)
	if canon == "" || session == "" {
		return assistantwire.HiddenSessionEntry{}, errors.New("machine_id and session_id are required")
	}
	c.hiddenWriteMu.Lock()
	if err := c.loadHiddenLocked(ctx); err != nil {
		c.hiddenWriteMu.Unlock()
		return assistantwire.HiddenSessionEntry{}, err
	}
	cur := *c.hiddenSnap.Load()
	next := make(map[string]hiddenSessionEntry, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	now := c.now().UTC().Round(0)
	key := hiddenSessionKey(canon, session)
	entry := hiddenSessionEntry{
		MachineID: canon,
		SessionID: session,
		HiddenAt:  now,
		Reason:    clampHiddenReason(reason),
		Source:    strings.TrimSpace(source),
	}
	if prev, ok := next[key]; ok {
		entry.HiddenAt = prev.HiddenAt
		if entry.Reason == "" {
			entry.Reason = prev.Reason
		}
		if entry.Source == "" {
			entry.Source = prev.Source
		}
	}
	next[key] = entry
	trimHiddenCap(next, key)
	if st := c.host.Store(); st != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hiddenStoreTimeout)
		err := st.PutSetting(wctx, sessionsHiddenKey, next)
		cancel()
		if err != nil {
			c.hiddenWriteMu.Unlock()
			return assistantwire.HiddenSessionEntry{}, err
		}
	}
	c.hiddenSnap.Store(&next)
	c.hiddenWriteMu.Unlock()
	c.notifyHiddenChanged(canon)
	return assistantwire.HiddenSessionEntry{
		MachineID: wireids.MachineID(entry.MachineID),
		SessionID: wireids.SessionID(entry.SessionID),
		HiddenAt:  entry.HiddenAt,
		Reason:    entry.Reason,
		Source:    entry.Source,
	}, nil
}

// UnhideSession clears the individual hidden mark for (machine, session) and any known aliases.
func (c *Component) UnhideSession(ctx context.Context, machine, session string, aliases []string) (bool, error) {
	canon := c.canonMachine(machine)
	session = strings.TrimSpace(session)
	if canon == "" || session == "" {
		return false, errors.New("machine_id and session_id are required")
	}
	c.hiddenWriteMu.Lock()
	if err := c.loadHiddenLocked(ctx); err != nil {
		c.hiddenWriteMu.Unlock()
		return false, err
	}
	cur := *c.hiddenSnap.Load()
	keys := make([]string, 0, 1+len(aliases))
	keys = append(keys, hiddenSessionKey(canon, session))
	for _, alias := range aliases {
		if alias != "" && alias != session {
			keys = append(keys, hiddenSessionKey(canon, alias))
		}
	}
	matched := false
	for _, k := range keys {
		if _, ok := cur[k]; ok {
			matched = true
			break
		}
	}
	if !matched {
		c.hiddenWriteMu.Unlock()
		return false, nil
	}
	next := make(map[string]hiddenSessionEntry, len(cur))
	drop := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		drop[k] = struct{}{}
	}
	for k, v := range cur {
		if _, rm := drop[k]; !rm {
			next[k] = v
		}
	}
	if st := c.host.Store(); st != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hiddenStoreTimeout)
		err := st.PutSetting(wctx, sessionsHiddenKey, next)
		cancel()
		if err != nil {
			c.hiddenWriteMu.Unlock()
			return false, err
		}
	}
	c.hiddenSnap.Store(&next)
	c.hiddenWriteMu.Unlock()
	c.notifyHiddenChanged(canon)
	return true, nil
}

// ListHiddenSessions returns all individually hidden coding-agent sessions, newest first.
func (c *Component) ListHiddenSessions(ctx context.Context) ([]assistantwire.HiddenSessionEntry, error) {
	c.hiddenWriteMu.Lock()
	if err := c.loadHiddenLocked(ctx); err != nil {
		c.hiddenWriteMu.Unlock()
		return nil, err
	}
	snap := *c.hiddenSnap.Load()
	c.hiddenWriteMu.Unlock()
	out := make([]assistantwire.HiddenSessionEntry, 0, len(snap))
	for _, e := range snap {
		out = append(out, assistantwire.HiddenSessionEntry{
			MachineID: wireids.MachineID(e.MachineID),
			SessionID: wireids.SessionID(e.SessionID),
			HiddenAt:  e.HiddenAt,
			Reason:    e.Reason,
			Source:    e.Source,
		})
	}
	slices.SortFunc(out, func(a, b assistantwire.HiddenSessionEntry) int {
		if !a.HiddenAt.Equal(b.HiddenAt) {
			if a.HiddenAt.After(b.HiddenAt) {
				return -1
			}
			return 1
		}
		if a.MachineID != b.MachineID {
			return strings.Compare(string(a.MachineID), string(b.MachineID))
		}
		return strings.Compare(string(a.SessionID), string(b.SessionID))
	})
	return out, nil
}

func visibilityCaller(r *http.Request) (source string, ok bool) {
	if ext := strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader)); ext != "" {
		if r.Header.Get(assistantwire.RoleHeader) == "extension" {
			return "extension:" + ext, true
		}
		return "", false
	}
	if requestrole.Full(r) {
		return "owner", true
	}
	return "", false
}

func decodeSessionHideBody(body []byte) (assistantwire.SessionHideRequest, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return assistantwire.SessionHideRequest{}, nil
	}
	var req assistantwire.SessionHideRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return assistantwire.SessionHideRequest{}, err
	}
	if dec.More() {
		return assistantwire.SessionHideRequest{}, errors.New("unexpected trailing JSON")
	}
	return req, nil
}

func (c *Component) sessionHideRoutes() {
	c.host.Handle(assistantwire.RouteAgentHiddenList, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := visibilityCaller(r); !ok {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access or authorized extensions may list hidden sessions"))
			return
		}
		list, err := c.ListHiddenSessions(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.HiddenSessionsResponse{Sessions: list})
	})
	c.host.Handle(assistantwire.RouteAgentHide, func(w http.ResponseWriter, r *http.Request) {
		source, ok := visibilityCaller(r)
		if !ok {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access or authorized extensions may hide sessions"))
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
		if row, found := c.lookupLiveSession(r.Context(), mid, sid); found {
			if row.Assistant {
				apierr.Write(w, http.StatusConflict, errors.New("assistant conversations cannot be hidden through coding-agent session visibility"))
				return
			}
			if row.SessionID != "" {
				sid = row.SessionID
			}
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, hiddenBodyLimit+1))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if len(body) > hiddenBodyLimit {
			apierr.Write(w, http.StatusRequestEntityTooLarge, errors.New("request body is too large"))
			return
		}
		req, err := decodeSessionHideBody(body)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		entry, err := c.HideSession(r.Context(), mid, sid, req.Reason, source)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.SessionVisibilityResponse{
			OK:        true,
			MachineID: entry.MachineID,
			SessionID: entry.SessionID,
			Hidden:    true,
			HiddenAt:  entry.HiddenAt,
			Reason:    entry.Reason,
			Source:    entry.Source,
		})
	})
	c.host.Handle(assistantwire.RouteAgentUnhide, func(w http.ResponseWriter, r *http.Request) {
		source, ok := visibilityCaller(r)
		if !ok {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access or authorized extensions may unhide sessions"))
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
		if row, found := c.lookupLiveSession(r.Context(), mid, sid); found {
			if row.SessionID != "" {
				targetID = row.SessionID
			}
			aliases = append([]string{sid}, row.Aliases()...)
		}
		if _, err := c.UnhideSession(r.Context(), mid, targetID, aliases); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.SessionVisibilityResponse{
			OK:        true,
			MachineID: wireids.MachineID(mid),
			SessionID: wireids.SessionID(targetID),
			Hidden:    false,
			Source:    source,
		})
	})
}

// FormatMachineHiddenAgentDirs appends one computer's hidden Agent folder rules to b.
func FormatMachineHiddenAgentDirs(b *strings.Builder, id, name, home, homeReal string, rules []proto.HiddenAgentDir, sessions []proto.Session, isHidden func(proto.Session) bool) {
	fmt.Fprintf(b, "%s (%s):", id, name)
	if len(rules) == 0 {
		b.WriteString(" no hidden folders\n")
		return
	}
	b.WriteByte('\n')
	for _, r := range rules {
		if !r.Enabled {
			fmt.Fprintf(b, "  - %s (%s, off)\n", r.Pattern, r.Action)
			continue
		}
		n := 0
		for _, sess := range sessions {
			if proto.DirPatternMatchedOn(sess.Cwd, home, homeReal, []string{r.Pattern}) != "" && isHidden(sess) {
				n++
			}
		}
		fmt.Fprintf(b, "  - %s (%s, on; matches %d sessions)\n", r.Pattern, r.Action, n)
	}
}
