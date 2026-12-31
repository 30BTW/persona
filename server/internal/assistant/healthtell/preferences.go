package healthtell

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/proto"
)

// Freeze the old beta default independently of the feature registry's future retirement.
func legacyMainChatEnabled(stored featurechoice.Settings) bool {
	if choice := stored.Labs().HealthMainChat; choice != assistantwire.LabUnset {
		return choice == assistantwire.LabOn
	}
	return stored.Channel() == "beta" || stored.Channel() == "dev"
}

// LegacyOngoingChat never consults the extension. An unreadable profile must not seed a permanent opt-out.
func (c *Component) LegacyOngoingChat(ctx context.Context) proto.OptionalBool {
	var stored featurechoice.Settings
	st := c.host.Store()
	if st == nil {
		return proto.BoolUnset
	}
	if _, err := st.Setting(ctx, settings.ProfileKey, &stored); err != nil {
		c.host.Logf("health: read ongoing conversation preference: %v", err)
		return proto.BoolUnset
	}
	return proto.BoolOf(legacyMainChatEnabled(stored))
}

type preferenceCache struct {
	mu         sync.Mutex
	saved      assistantwire.HealthPreferencesSyncParams
	expires    time.Time
	retryAfter time.Time
	loading    chan struct{}
}

// SyncPreferences also handles snapshots. Keep the revision fence after expiry so a slow read
// or a reordered notification cannot undo a newer save.
func (c *Component) SyncPreferences(next assistantwire.HealthPreferencesSyncParams) {
	p := &c.preferences
	p.mu.Lock()
	defer p.mu.Unlock()
	if next.Revision > p.saved.Revision || next == p.saved {
		p.saved = next
		p.expires = time.Now().Add(30 * time.Second)
	}
}

func (c *Component) mainChatEnabled(ctx context.Context) bool {
	if choice := c.extensionChoice(ctx); choice != proto.BoolUnset {
		return choice == proto.BoolTrue
	}
	return c.LegacyOngoingChat(ctx) == proto.BoolTrue
}

func (p *preferenceCache) currentLocked() proto.OptionalBool {
	if time.Now().Before(p.expires) {
		return p.saved.OngoingMainChat
	}
	return proto.BoolUnset
}

func (c *Component) extensionChoice(ctx context.Context) proto.OptionalBool {
	p := &c.preferences
	p.mu.Lock()
	if choice := p.currentLocked(); choice != proto.BoolUnset || time.Now().Before(p.retryAfter) {
		p.mu.Unlock()
		return choice
	}
	// Share one cold read. Never hold the cache lock across a plugin call: a concurrent
	// save must be immediately visible even while the original read is outstanding.
	if loading := p.loading; loading != nil {
		p.mu.Unlock()
		select {
		case <-loading:
		case <-ctx.Done():
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.currentLocked()
	}
	p.loading = make(chan struct{})
	p.mu.Unlock()
	h := c.claimHost()
	claimed := h != nil && h.Claimed(ctx)
	if claimed {
		if prefs, err := healthhost.PreferencesCompat(ctx, h.ClaimToolSource()); err == nil && prefs.Initialized {
			c.SyncPreferences(prefs.HealthPreferencesSyncParams)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	close(p.loading)
	p.loading = nil
	choice := p.currentLocked()
	if claimed && choice == proto.BoolUnset && ctx.Err() == nil {
		// Selection rechecks under mainChatLock. Avoid a second timeout there, but
		// always reread the legacy setting and let a save take effect immediately.
		p.retryAfter = time.Now().Add(time.Second)
	}
	return choice
}
