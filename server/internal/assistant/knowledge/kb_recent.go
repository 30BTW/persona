package knowledge

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

const (
	defaultKBRecentWindow = 24 * time.Hour
	defaultKBRecentLimit  = 20
	maxKBRecentLimit      = 100
)

var defaultKBRecentKinds = []string{
	kb.KindProject, kb.KindTopic, kb.KindChat,
	kb.KindPerson, kb.KindDoc, kb.KindMeeting, kb.KindEvent,
}

// kbRecentRoutes registers GET /api/v1/kb/recent?since=<RFC3339>&limit=<n>&kinds=<csv>,
// returning the count and newest entries updated at or after since across the requested kinds
// without enriching full list payloads or recomputing tag clouds.
func (c *Component) kbRecentRoutes(
	engine func(http.ResponseWriter, *http.Request) *kb.Engine,
	kinds map[string]bool,
	extHide func(*http.Request, *kb.Engine) (func(bool, string) bool, func(string, string) bool),
) {
	c.route(assistantwire.KBRecentRoute, func(w http.ResponseWriter, r *http.Request) {
		c.kbPressure.noteInteraction(time.Now())
		e := engine(w, r)
		if e == nil {
			return
		}
		since, err := parseKBRecentSince(r.URL.Query().Get("since"), time.Now().UTC())
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		limit, err := parseKBRecentLimit(r.URL.Query().Get("limit"))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		requested, err := parseKBRecentKinds(r.URL.Query().Get("kinds"), kinds)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		hideEntry, _ := extHide(r, e)
		var matched []assistantwire.KBRecentItem
		for _, kind := range requested {
			all, listErr := e.ListContext(r.Context(), kind, "")
			if listErr != nil {
				if !kb.IsCanceled(listErr) {
					apierr.Write(w, http.StatusServiceUnavailable, listErr)
				}
				return
			}
			all = kb.FilterVisibleSensitive(all, hideEntry)
			for _, en := range all {
				if en.Updated.IsZero() || en.Updated.Before(since) {
					continue
				}
				matched = append(matched, assistantwire.KBRecentItem{
					Kind:    assistantwire.KBEntityKind(cmp.Or(en.Kind, kind)),
					ID:      assistantwire.KBEntityID(en.ID),
					Name:    en.Name,
					Updated: en.Updated,
				})
			}
		}
		slices.SortFunc(matched, func(a, b assistantwire.KBRecentItem) int {
			if d := b.Updated.Compare(a.Updated); d != 0 {
				return d
			}
			if d := cmp.Compare(a.Kind, b.Kind); d != 0 {
				return d
			}
			return cmp.Compare(a.ID, b.ID)
		})
		count := len(matched)
		items := matched
		if len(items) > limit {
			items = items[:limit]
		}
		if items == nil {
			items = []assistantwire.KBRecentItem{}
		}
		apierr.WriteJSON(w, assistantwire.KBRecentResponse{Count: count, Items: items})
	})
}

func parseKBRecentSince(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return now.Add(-defaultKBRecentWindow), nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, errors.New("invalid since timestamp")
	}
	return t, nil
}

func parseKBRecentLimit(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultKBRecentLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, errors.New("invalid limit")
	}
	if n > maxKBRecentLimit {
		n = maxKBRecentLimit
	}
	return n, nil
}

func parseKBRecentKinds(raw string, valid map[string]bool) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultKBRecentKinds, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		k := strings.TrimSpace(p)
		if k == "" {
			continue
		}
		if !valid[k] {
			return nil, errors.New("unknown kind: " + k)
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return defaultKBRecentKinds, nil
	}
	return out, nil
}
