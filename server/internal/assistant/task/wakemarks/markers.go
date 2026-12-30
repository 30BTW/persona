package wakemarks

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/db"
)

// Store is the settings surface the markers persist through.
type Store interface {
	Setting(ctx context.Context, key string, dst any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// Markers is the single owner of the four wake-marker families. The zero value is usable; New binds the dynamic
// store and logger used by the service assembly.
type Markers struct {
	store func() Store
	logf  func(string, ...any)

	readyMu     sync.Mutex
	readyWakes  map[string]readyMarker
	readyLoaded bool

	mergeMu     sync.Mutex
	mergeWakes  map[string]mergeMarker
	mergeLoaded bool

	parentMu     sync.Mutex
	parentWakes  map[string]parentMarker
	parentLoaded bool

	coveredMu     sync.Mutex
	coveredWakes  map[string]db.CoveredByWakeMarker
	coveredLoaded bool
}

// New builds the marker owner around the manager's dynamic store and logger.
func New(store func() Store, logf func(string, ...any)) Markers {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return Markers{store: store, logf: logf}
}

func (b *Markers) storeValue() Store {
	if b.store == nil {
		return nil
	}
	return b.store()
}
