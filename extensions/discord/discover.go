package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// Discovery: what the bot can read, asked from Discord's REST API whenever it is needed (the archive's passes, the
// tools), and kept for two minutes so the hub's back-to-back calls and the tools share it. Nothing is kept up from
// events, so nothing drifts: a role, a permission or a channel changed in Discord shows at the next discovery.

const (
	discoveryTTL        = 2 * time.Minute // the hub's back-to-back calls of one run share it
	discoveryJobs       = 4               // servers asked at once
	maxRoleCacheEntries = 500
)

// view is a channel (or thread, or forum post) as the archive and the tools see it.
type view struct {
	channel
	guildName, parentName string
}

// chatName is "Server #channel", or "Server #channel › thread".
func (v view) chatName(sep string) string {
	if v.thread() {
		return oneLine(v.guildName) + " #" + oneLine(v.parentName) + sep + oneLine(v.Name)
	}
	return oneLine(v.guildName) + " #" + oneLine(v.Name)
}

// discovery is one look at what the bot can read.
type discovery struct {
	at      time.Time
	guilds  []guild
	views   map[snowflake]view   // channels with messages, and active threads
	parents []view               // channels that can have threads
	names   map[snowflake]string // every channel's name, for #mentions
	partial bool                 // a server could not be read this time
}

// discover answers the last discovery if it is recent, else asks Discord: the bot's servers, then each server's
// channels and active threads. Concurrent callers coalesce without holding the lock across network I/O and respect
// ctx cancellation while waiting. A server with a local failure is left out of this one; cancellation, a refused
// token, or a non-local failure (such as a global rate limit) fails without poisoning the cache.
func (s *session) discover(ctx context.Context) (*discovery, error) {
	for {
		s.dmu.Lock()
		if s.disc != nil && time.Since(s.disc.at) < discoveryTTL {
			d := s.disc
			s.dmu.Unlock()
			return d, nil
		}
		if s.discWait != nil {
			wait := s.discWait
			s.dmu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			s.dmu.Unlock()
			return nil, err
		}
		if s.api == nil {
			s.dmu.Unlock()
			return nil, errors.New("not signed in")
		}
		wait := make(chan struct{})
		s.discWait = wait
		s.dmu.Unlock()

		var d *discovery
		var err error
		func() {
			defer func() {
				s.dmu.Lock()
				if err == nil && d != nil {
					s.disc = d
				}
				s.discWait = nil
				close(wait)
				s.dmu.Unlock()
			}()
			d, err = s.fetchDiscovery(ctx)
		}()
		return d, err
	}
}

func (s *session) fetchDiscovery(ctx context.Context) (*discovery, error) {
	guilds, err := s.api.guilds(ctx)
	if err != nil {
		return nil, err
	}
	d := &discovery{at: time.Now(), guilds: guilds, views: map[snowflake]view{}, names: map[snowflake]string{}}
	var mu sync.Mutex
	var failed []error
	var wg sync.WaitGroup
	jobs := make(chan struct{}, discoveryJobs)
dispatch:
	for _, g := range guilds {
		select {
		case <-ctx.Done():
			break dispatch
		case jobs <- struct{}{}:
		}
		wg.Add(1)
		go func(g guild) {
			defer wg.Done()
			defer func() { <-jobs }()
			chans, err := s.api.channels(ctx, g.ID)
			if err != nil {
				mu.Lock()
				failed = append(failed, err)
				mu.Unlock()
				return
			}
			threads, err := s.api.activeThreads(ctx, g.ID)
			if err != nil && statusOf(err) != 403 { // some servers do not let the bot list threads: the channels still count
				mu.Lock()
				failed = append(failed, err)
				mu.Unlock()
				return
			}
			mu.Lock()
			defer mu.Unlock()
			d.add(g, chans, threads)
		}(g)
	}
	wg.Wait()
	for _, err := range failed {
		if statusOf(err) == 401 {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, err := range failed {
		if !local(err) || len(failed) == len(guilds) {
			return nil, err
		}
	}
	d.partial = len(failed) > 0
	slices.SortFunc(d.parents, func(a, b view) int { return cmpID(b.LastMessageID, a.LastMessageID) })
	return d, nil
}

// add puts in one server's channels and active threads. Callers hold the discovery's lock.
func (d *discovery) add(g guild, chans, threads []channel) {
	byID := map[snowflake]channel{}
	for _, c := range chans {
		if c.ID == 0 {
			continue
		}
		c.GuildID = g.ID
		byID[c.ID] = c
		d.names[c.ID] = c.Name
		v := view{channel: c, guildName: g.Name}
		if c.readable() {
			d.views[c.ID] = v
		}
		if c.hasThreads() {
			d.parents = append(d.parents, v)
		}
	}
	for _, t := range threads {
		if t.ID == 0 {
			continue
		}
		t.GuildID = g.ID
		d.names[t.ID] = t.Name
		d.views[t.ID] = view{channel: t, guildName: g.Name, parentName: byID[t.ParentID].Name}
	}
}

// guildName is a server's name ("" when not known).
func (d *discovery) guildName(id snowflake) string {
	for _, g := range d.guilds {
		if g.ID == id {
			return g.Name
		}
	}
	return ""
}

func cmpID(a, b snowflake) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// roleName is a role's name for an @role mention, asked once an hour per server and only when a message has one
// ("" when not known). Network fetches run without holding s.rmu, coalesce per server, respect ctx cancellation,
// never poison the cache on caller cancellation, and keep roleCache bounded.
func (s *session) roleName(ctx context.Context, g, id snowflake) (string, error) {
	for {
		s.rmu.Lock()
		if r, ok := s.roleCache[g]; ok && !time.Now().After(r.until) {
			name := r.names[id]
			s.rmu.Unlock()
			return name, nil
		}
		if s.api == nil {
			s.rmu.Unlock()
			return "", nil
		}
		if wait, busy := s.roleWait[g]; busy {
			s.rmu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			s.rmu.Unlock()
			return "", err
		}
		if s.roleWait == nil {
			s.roleWait = map[snowflake]chan struct{}{}
		}
		wait := make(chan struct{})
		s.roleWait[g] = wait
		s.rmu.Unlock()

		var roles []role
		var err error
		completed := false
		func() {
			defer func() {
				if !completed {
					s.rmu.Lock()
					delete(s.roleWait, g)
					close(wait)
					s.rmu.Unlock()
				}
			}()
			roles, err = s.api.roles(ctx, g)
			completed = true
		}()

		s.rmu.Lock()
		delete(s.roleWait, g)
		close(wait)
		if err != nil && ctx.Err() != nil {
			s.rmu.Unlock()
			return "", err
		}
		now := time.Now()
		r := roleNames{until: now.Add(time.Hour), names: map[snowflake]string{}}
		if err != nil {
			r.until = now.Add(time.Minute) // asked again soon, not left as "@?" for an hour
		}
		for _, x := range roles {
			if x.ID != 0 {
				r.names[x.ID] = x.Name
			}
		}
		if s.roleCache == nil {
			s.roleCache = map[snowflake]roleNames{}
		}
		if _, exists := s.roleCache[g]; !exists && len(s.roleCache) >= maxRoleCacheEntries {
			for gid, cached := range s.roleCache {
				if !cached.until.After(now) {
					delete(s.roleCache, gid)
				}
			}
			if len(s.roleCache) >= maxRoleCacheEntries {
				var evict snowflake
				var earliest time.Time
				first := true
				for gid, cached := range s.roleCache {
					if first || cached.until.Before(earliest) {
						evict, earliest, first = gid, cached.until, false
					}
				}
				if !first {
					delete(s.roleCache, evict)
				}
			}
		}
		s.roleCache[g] = r
		name := r.names[id]
		s.rmu.Unlock()
		return name, err
	}
}

type roleNames struct {
	until time.Time
	names map[snowflake]string
}
