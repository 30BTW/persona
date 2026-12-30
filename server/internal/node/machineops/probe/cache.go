package probe

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// canCommitProbeCache reports whether a completed launcher probe may safely be written back so a
// stale result cannot overwrite a concurrent refresh or bind a newer file fingerprint.
func canCommitProbeCache(
	startEpoch, curEpoch, startGen, curGen uint64,
	preFile, startFP, probeFile, probeFP, curFile, nowFP string,
) (boundFP string, ok bool) {
	if curEpoch != startEpoch || curGen != startGen {
		return "", false
	}
	if probeFile == "" {
		if curFile != "" && curFile != preFile {
			return "", false
		}
		return "", true
	}
	if probeFP == "" || nowFP == "" || nowFP != probeFP {
		return "", false
	}
	if preFile != "" && preFile == probeFile && startFP != "" && startFP != probeFP {
		return "", false
	}
	if curFile != "" && curFile != probeFile {
		return "", false
	}
	return probeFP, true
}

// ForTestSet writes one entry (detail nil clears it) and returns a function that puts the previous one back.
// Test-only; production code uses Lookup.
func (c *LauncherCache) ForTestSet(name string, at time.Time, detail *proto.LauncherDetail) (restore func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	oldAt, had := c.at[name]
	old, oldFile, oldFP := c.got[name], c.file[name], c.fp[name]
	if detail == nil {
		c.evictLocked(name)
	} else {
		c.at[name], c.got[name] = at, *detail
	}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.evictLocked(name)
		if had {
			c.at[name], c.got[name] = oldAt, old
		}
		if oldFile != "" {
			c.file[name], c.fp[name] = oldFile, oldFP
		}
	}
}

// ForTestAge moves one entry's timestamp back by d (name "" moves every entry) and returns a
// restore function. Test-only.
func (c *LauncherCache) ForTestAge(name string, d time.Duration) (restore func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	type aged struct {
		name string
		at   time.Time
	}
	var old []aged
	if name == "" {
		for n, at := range c.at {
			old = append(old, aged{n, at})
			c.at[n] = at.Add(-d)
		}
	} else if at, ok := c.at[name]; ok {
		old = append(old, aged{name, at})
		c.at[name] = at.Add(-d)
	}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, a := range old {
			c.at[a.name] = a.at
		}
	}
}
