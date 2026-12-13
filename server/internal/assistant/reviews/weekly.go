package reviews

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/i18n"
)

const weeklyReviewKeys = "weekly_review."

func bindArchive(register func(string, http.HandlerFunc), store func() platform.Store) {
	read := func(ctx context.Context, key string, reference func([]byte) (string, int, error)) ([]byte, error) {
		backend := store()
		if backend == nil {
			return nil, storage.ErrUnavailable
		}
		var migrated bool
		if _, err := backend.Setting(ctx, weeklyMarker, &migrated); err != nil {
			return nil, err
		}
		if !migrated {
			var raw json.RawMessage
			_, err := backend.Setting(ctx, weeklyReviewKeys+key, &raw)
			return raw, err
		}
		reader, ok := backend.(interface {
			UnbundledBuiltinStorage(context.Context, string) (json.RawMessage, *extension.StoragePermission, error)
		})
		if !ok {
			return nil, storage.ErrUnavailable
		}
		data, grant, err := reader.UnbundledBuiltinStorage(ctx, WeeklyID)
		if err != nil || len(data) == 0 {
			return nil, err
		}
		var state storage.State
		if len(data) > storage.DocumentMost || json.Unmarshal(data, &state) != nil || state.Validate() != nil {
			return nil, storage.ErrCorrupt
		}
		return state.ReadArchive(grant, key, reference)
	}
	handler := func(out http.ResponseWriter, req *http.Request) {
		if err := archive(out, req, read); err != nil {
			apierr.Write(out, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		}
	}
	register(assistantwire.WeeklyReviewsRoute, handler)
	register(assistantwire.WeeklyReviewRoute, handler)
}
