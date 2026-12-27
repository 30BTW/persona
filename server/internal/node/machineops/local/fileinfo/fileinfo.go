// Package fileinfo reads the platform-specific owner, group, permission bits and timestamps shown
// on a file's details card, plus bounded folder item counts and cached uid/gid name lookups. It is
// the standalone local metadata core behind the node's fs.stat detail handler.
//
//persona:layer application
package fileinfo

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"os/user"
	"strconv"
	"sync"
	"time"
)

// maxItems bounds the count of a folder's entries (a folder of millions is "more than 10 000").
const maxItems = 10000

// Owner is the uid, gid and the times only the system's own stat has. Fields are unexported so the
// application package adds no exported-field record; callers read them through accessors.
type Owner struct {
	uid        int
	gid        int
	ok         bool
	changeTime time.Time
	birth      time.Time // zero where the platform does not keep it
	birthKnown bool
}

// UID is the owner user id.
func (o Owner) UID() int { return o.uid }

// GID is the owner group id.
func (o Owner) GID() int { return o.gid }

// OK reports whether owner/timestamp metadata was available.
func (o Owner) OK() bool { return o.ok }

// ChangeTime is the status-change time.
func (o Owner) ChangeTime() time.Time { return o.changeTime }

// Birth is the creation time (zero when unknown).
func (o Owner) Birth() time.Time { return o.birth }

// BirthKnown reports whether the platform keeps a creation time.
func (o Owner) BirthKnown() bool { return o.birthKnown }

// UnixMode returns a FileMode's permission bits as chmod takes them, with setuid/setgid/sticky.
func UnixMode(m fs.FileMode) int {
	bits := int(m.Perm())
	if m&fs.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

// CountItems counts a folder's entries, up to maxItems; more is true when the cap was exceeded.
func CountItems(dir string) (*int, bool) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	count := 0
	for count <= maxItems {
		names, err := f.Readdirnames(1000)
		count += len(names)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, false
		}
	}
	if count > maxItems {
		c := maxItems
		return &c, true
	}
	return &count, false
}

const maxCachedNames = 4096

var (
	namesMu sync.Mutex
	users   = map[int]string{}
	groups  = map[int]string{}
)

func lookupCached(cache map[int]string, id int, lookup func() string) string {
	namesMu.Lock()
	if name, ok := cache[id]; ok {
		namesMu.Unlock()
		return name
	}
	namesMu.Unlock()

	name := lookup()

	namesMu.Lock()
	if existing, ok := cache[id]; ok {
		namesMu.Unlock()
		return existing
	}
	if len(cache) < maxCachedNames {
		cache[id] = name
	}
	namesMu.Unlock()
	return name
}

// UserName is a uid's name: this process's own user from user.Current (works without cgo), others
// from the system tables, else the number. Results are cached.
func UserName(uid int) string {
	return lookupCached(users, uid, func() string {
		name := strconv.Itoa(uid)
		if uid == os.Getuid() {
			if u, err := user.Current(); err == nil && u.Username != "" {
				return u.Username
			}
		} else if u, err := user.LookupId(name); err == nil && u.Username != "" {
			return u.Username
		}
		return name
	})
}

// GroupName is a gid's group name from the system tables, else the number; cached.
func GroupName(gid int) string {
	return lookupCached(groups, gid, func() string {
		name := strconv.Itoa(gid)
		if g, err := user.LookupGroupId(name); err == nil && g.Name != "" {
			return g.Name
		}
		return name
	})
}
