package healthhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PreferencesCompat reads the claimed installation without triggering a legacy import.
func PreferencesCompat(ctx context.Context, source any) (assistantwire.HealthConversationPreferences, error) {
	transport, ok := source.(CompatTransport)
	if !ok {
		return assistantwire.HealthConversationPreferences{}, errors.New("health preferences unavailable")
	}
	const suffix = "/preferences/conversation"
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	req, err := newCompatRequest(ctx, http.MethodGet, suffix, nil)
	if err != nil {
		return assistantwire.HealthConversationPreferences{}, err
	}
	answer := httptest.NewRecorder()
	if err := dispatchCompat(transport, answer, req, suffix); err != nil {
		return assistantwire.HealthConversationPreferences{}, err
	}
	var prefs assistantwire.HealthConversationPreferences
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &prefs) != nil ||
		(prefs.Initialized && !prefs.Valid()) {
		return assistantwire.HealthConversationPreferences{}, errors.New("invalid health preferences response")
	}
	return prefs, nil
}
