package featurechanneladapt

import (
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// registryAll is featurechannel.RegistryAll, built once: the registry is immutable (every Registry method copies
// before it adds), so every caller can share it.
var registryAll = sync.OnceValue(featurechannel.RegistryAll)

// decisionCacheLimit bounds the decisions kept; real managers hold a handful of distinct settings, so reaching it
// means the keys are churning, and the cache starts over rather than grow.
const decisionCacheLimit = 256

// settingsKey is every input of FromSettings by value: two calls with an equal key decide the same. Record's
// choices come from Record.choices, as the decision reads them, so a choice the decision reads is a part of the key.
type settingsKey struct {
	channel featurechannel.Channel
	labs    assistantwire.UILabs
	record  [recordChoices]uint8
	kept    string
	modules string
}

// keyOf is the key for a call of FromSettings.
func keyOf(c featurechannel.Channel, labs assistantwire.UILabs, r Record, modules []featurechannel.Module) settingsKey {
	k := settingsKey{channel: c, labs: labs, kept: strings.Join(r.FeatureKeptPrevious, "\x00")}
	for i, c := range r.choices() {
		switch {
		case c.choice == nil:
		case *c.choice:
			k.record[i] = 2
		default:
			k.record[i] = 1
		}
	}
	switch len(modules) {
	case 0:
	case 1:
		k.modules = modules[0].Wire()
	default:
		names := make([]string, len(modules))
		for i, m := range modules {
			names[i] = m.Wire()
		}
		k.modules = strings.Join(names, "\x00")
	}
	return k
}

// decisionCache keeps FromSettings' answers by settingsKey. Features is read-only, so a hit is shared by every caller.
type decisionCache struct {
	mu sync.RWMutex
	m  map[settingsKey]featurechannel.Features
}

// settingsDecisions is the cache FromSettings reads.
var settingsDecisions decisionCache

// get is the answer kept for k, and whether there is one.
func (d *decisionCache) get(k settingsKey) (featurechannel.Features, bool) {
	d.mu.RLock()
	fs, ok := d.m[k]
	d.mu.RUnlock()
	return fs, ok
}

// put keeps fs as the answer for k.
func (d *decisionCache) put(k settingsKey, fs featurechannel.Features) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.m == nil || len(d.m) >= decisionCacheLimit {
		d.m = make(map[settingsKey]featurechannel.Features)
	}
	d.m[k] = fs
}
