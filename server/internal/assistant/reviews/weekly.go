package reviews

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

const (
	weeklyReviewKeys   = "weekly_review."
	weeklyReviewKeyMax = 64
)

// WeeklyArchive keeps review records and serves the stored history even without a review producer.
type WeeklyArchive struct {
	store func() platform.Store
	logf  func(string, ...any)
}

// NewWeeklyArchive resolves the current database each time it reads or writes a review.
func NewWeeklyArchive(store func() platform.Store, logf func(string, ...any)) WeeklyArchive {
	return WeeklyArchive{store: store, logf: logf}
}

func (p WeeklyArchive) List(w http.ResponseWriter, r *http.Request) {
	reviews, err := modapi.ReadWeeklyReviewList(r.Context(), p.Load)
	if err != nil {
		p.logf("list weekly reviews: %v", err)
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	apierr.WriteJSON(w, reviews)
}

func (p WeeklyArchive) Open(w http.ResponseWriter, r *http.Request) {
	id := assistantwire.WeeklyReviewID(r.PathValue("id"))
	if !modapi.ValidWeeklyReviewID(id) {
		apierr.Write(w, http.StatusNotFound, i18n.Err("http-status.not_found"))
		return
	}
	review, found, err := modapi.ReadWeeklyReview(r.Context(), p.Load, id)
	if err != nil {
		p.logf("read weekly review %s: %v", id, err)
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	if !found {
		apierr.Write(w, http.StatusNotFound, i18n.Err("http-status.not_found"))
		return
	}
	review.Meeting = nil // only the active module offers meeting actions; the stored appointment is untouched
	apierr.WriteJSON(w, review)
}

func (p WeeklyArchive) Load(ctx context.Context, key string) (json.RawMessage, error) {
	if err := weeklyReviewKeyCheck(key); err != nil {
		return nil, err
	}
	st := p.store()
	if st == nil {
		return nil, errors.New("no database on this hub")
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, weeklyReviewKeys+key, &raw)
	if err != nil || !found {
		return nil, err
	}
	return raw, nil
}

func (p WeeklyArchive) Save(ctx context.Context, key string, raw json.RawMessage) error {
	if err := weeklyReviewKeyCheck(key); err != nil {
		return err
	}
	if !json.Valid(raw) {
		return errors.New("weekly review record " + key + " is not JSON")
	}
	st := p.store()
	if st == nil {
		return errors.New("no database on this hub")
	}
	return st.PutSetting(ctx, weeklyReviewKeys+key, raw)
}

// weeklyReviewKeyCheck refuses an empty, overlong or non-printable key.
func weeklyReviewKeyCheck(key string) error {
	if key == "" || len(key) > weeklyReviewKeyMax {
		return errors.New("weekly review record key must be 1 to 64 bytes")
	}
	for _, r := range key {
		if r <= ' ' || r > '~' {
			return errors.New("weekly review record key must be printable ASCII without spaces")
		}
	}
	return nil
}
