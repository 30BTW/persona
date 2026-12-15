package attentiondecay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// Retention is the rolling window for reading and pruning outcome facts.
const Retention = 30 * 24 * time.Hour

// Store is the persistence seam for outcome facts. Implementations used by
// concurrent callers must support concurrent calls.
type Store interface {
	Append(ctx context.Context, event assistantwire.AttentionDecayEvent) error
	// Events returns only facts with timestamps in [since, until], in any order.
	Events(ctx context.Context, since, until time.Time) ([]assistantwire.AttentionDecayEvent, error)
	// DeleteBefore removes facts strictly older than cutoff and returns the number removed.
	DeleteBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

// Recorder records and reads outcome facts. Its zero value is disabled and does no store I/O.
type Recorder struct {
	enabled bool
	store   Store
	now     func() time.Time
}

// Open reads assistant.attention_decay from the manager config file. A missing
// file or setting leaves recording off. A nil clock uses the wall clock.
func Open(configFile string, store Store, now func() time.Time) (Recorder, error) {
	const key = "assistant.attention_decay"
	raw, err := managerconf.Sections(configFile, key)
	if err != nil {
		return Recorder{}, err
	}
	var cfg struct {
		Assistant struct {
			Enabled bool `json:"attention_decay"`
		} `json:"assistant"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Recorder{}, fmt.Errorf("%s: %w", key, err)
	}
	if !cfg.Assistant.Enabled {
		return Recorder{}, nil
	}
	if store == nil {
		return Recorder{}, errors.New("attention decay requires a store when enabled")
	}
	if now == nil {
		now = time.Now
	}
	return Recorder{enabled: true, store: store, now: now}, nil
}

// Record appends a fact only when enabled. Categories are fixed product labels,
// not notification, session, contact, schedule or account identifiers.
func (r Recorder) Record(ctx context.Context, source assistantwire.AttentionDecaySourceKey, kind assistantwire.NotificationKind, outcome assistantwire.AttentionDecayOutcome) error {
	if !r.enabled {
		return nil
	}
	event := assistantwire.AttentionDecayEvent{SourceKey: source, Kind: kind, Outcome: outcome, At: r.now().UTC()}
	if !valid(event) {
		return errors.New("invalid attention decay fact")
	}
	return r.store.Append(ctx, event)
}

// Prune deletes facts older than the retention window only when enabled.
func (r Recorder) Prune(ctx context.Context) (int64, error) {
	if !r.enabled {
		return 0, nil
	}
	return r.store.DeleteBefore(ctx, r.now().UTC().Add(-Retention))
}

func valid(event assistantwire.AttentionDecayEvent) bool {
	return event.SourceKey.Valid() && event.Kind.Valid() && event.Outcome.Valid() && !event.At.IsZero()
}
