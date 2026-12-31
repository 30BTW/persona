package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

const (
	conversationPreferencesCollection = "state"
	conversationPreferencesKey        = "conversation_preferences"
)

var errConversationPreferencesRevision = errors.New("health conversation preferences: revision conflict")

type conversationPreferences struct {
	OngoingMainChat bool  `json:"ongoing_main_chat"`
	Initialized     bool  `json:"initialized"`
	Revision        int64 `json:"revision"`
}

type conversationPreferencesStore struct {
	hub   *ext.Hub
	state healthStatePort
}

func (s *conversationPreferencesStore) load(ctx context.Context) (conversationPreferences, int64, error) {
	row, found, err := recordio.Get(ctx, s.hub, conversationPreferencesCollection, conversationPreferencesKey)
	if err != nil || !found {
		return conversationPreferences{}, 0, err
	}
	var prefs conversationPreferences
	if err := json.Unmarshal(row.Data, &prefs); err != nil {
		return conversationPreferences{}, 0, err
	}
	if !prefs.Initialized || prefs.Revision <= 0 {
		return conversationPreferences{}, 0, ext.ErrRecordInvalid
	}
	return prefs, row.Seq, nil
}

// Only the writable settings page attempts the lazy import. The Manager's
// compat read can serve a snapshot without calling back into the host.
func (s *conversationPreferencesStore) loadOrImport(ctx context.Context) (conversationPreferences, error) {
	prefs, _, err := s.load(ctx)
	if err != nil || prefs.Initialized {
		return prefs, err
	}
	state, err := s.state.State(ctx)
	if err != nil || state.LegacyOngoingChat == nil {
		return prefs, nil
	}
	prefs, created, err := s.CreateIfAbsent(ctx, *state.LegacyOngoingChat)
	if created {
		_ = syncConversationPreferences(ctx, s.hub, prefs)
	}
	return prefs, err
}

// CreateIfAbsent imports the legacy choice at revision 1. A concurrent
// import or explicit save wins once it has created the record.
func (s *conversationPreferencesStore) CreateIfAbsent(ctx context.Context, enabled bool) (conversationPreferences, bool, error) {
	next := conversationPreferences{OngoingMainChat: enabled, Initialized: true, Revision: 1}
	err := s.commit(ctx, 0, next)
	if !recordio.IsConflict(err) {
		return next, err == nil, err
	}
	current, _, readErr := s.load(ctx)
	if readErr != nil {
		return conversationPreferences{}, false, readErr
	}
	if !current.Initialized {
		return conversationPreferences{}, false, err
	}
	return current, false, nil
}

func (s *conversationPreferencesStore) save(ctx context.Context, revision int64, enabled bool) (conversationPreferences, error) {
	current, seq, err := s.load(ctx)
	if err != nil {
		return conversationPreferences{}, err
	}
	if current.Revision != revision {
		return conversationPreferences{}, errConversationPreferencesRevision
	}
	if revision == math.MaxInt64 {
		return conversationPreferences{}, ext.ErrRecordInvalid
	}
	// Even an explicit save of the default records the user's choice.
	next := conversationPreferences{OngoingMainChat: enabled, Initialized: true, Revision: revision + 1}
	err = s.commit(ctx, seq, next)
	if recordio.IsConflict(err) {
		return conversationPreferences{}, errConversationPreferencesRevision
	}
	return next, err
}

func (s *conversationPreferencesStore) commit(ctx context.Context, seq int64, prefs conversationPreferences) error {
	op, err := recordio.PutJSON(conversationPreferencesCollection, conversationPreferencesKey, seq, []byte(conversationPreferencesKey), prefs)
	if err != nil {
		return err
	}
	return recordio.Commit(ctx, s.hub, []wire.RecordOperation{op})
}

func (svc *service) currentConversationPreferences() *conversationPreferencesStore {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.conversationPrefs
}
