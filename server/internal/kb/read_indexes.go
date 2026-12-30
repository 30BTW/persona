package kb

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// Writers invalidate without waiting for a scan. A catalog can load a
// directory and then metadata, never the reverse.
type readIndexes struct {
	dirs        sync.Map // fixed entity kind -> *readSnapshot[[]string]
	projects    readSnapshot[[]recallProject]
	chats       readSnapshot[chatNames]
	chatVersion atomic.Uint64
	counts      *readCounts // isolated counter for tests
}

func (r *readIndexes) count(event int) {
	c := r.counts
	if c == nil {
		c = &processReads
	}
	c.add(event)
}

func (r *readIndexes) invalidate(kind string) {
	r.dirs.Delete(kind)
	if kind == KindChat {
		r.chatVersion.Add(1)
	}
}

type directoryStamp struct {
	metaStamp
	links  uint64
	change int64
}

func parentStamp(path string) (directoryStamp, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return directoryStamp{}, false
	}
	// Within one filesystem clock tick even a delete followed by a create
	// can leave every stamp field unchanged. As in the session file cache,
	// only admit listings already settled before the scan began.
	if time.Since(info.ModTime()) <= 2*time.Second {
		return directoryStamp{}, false
	}
	links, change := directoryChange(info)
	return directoryStamp{stampOf(info), links, change}, true
}

const readIndexTTL = 30 * time.Second

type readSnapshot[T any] struct {
	mu      sync.Mutex
	stamp   directoryStamp
	version uint64
	expires time.Time
	value   T
}

// Published values are immutable. Never retain a partial scan, or label
// one that raced a write with the newer version. The TTL also bounds the
// lifetime of child metadata changed outside this store.
func (c *readSnapshot[T]) load(path string, version func() uint64, build func() (T, bool, error)) (T, uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := version()
	stamp, ok := parentStamp(path)
	if ok && c.version == v && c.stamp == stamp && time.Now().Before(c.expires) {
		return c.value, c.version, nil
	}
	var zero T
	c.value, c.expires = zero, time.Time{}
	value, keep, err := build()
	if err == nil && keep && ok && version() == v {
		if after, valid := parentStamp(path); valid && stamp == after {
			c.value, c.stamp, c.version = value, stamp, v
			c.expires = time.Now().Add(readIndexTTL)
		}
	}
	return value, v, err
}

func (s *Store) cachedIDs(kind string) ([]string, error) {
	s.reads.count(directoryRequest)
	switch kind {
	case KindChat, KindProject, KindPerson, KindDoc, KindMeeting, KindEvent, KindRecording, KindTopic:
	default:
		return s.scanIDs(kind)
	}
	entry, ok := s.reads.dirs.Load(kind)
	if !ok {
		entry, _ = s.reads.dirs.LoadOrStore(kind, new(readSnapshot[[]string]))
	}
	ids, _, err := entry.(*readSnapshot[[]string]).load(filepath.Join(s.Dir, kind), func() uint64 { return 0 }, func() ([]string, bool, error) {
		ids, err := s.scanIDs(kind)
		size := len(ids) * 16
		for _, id := range ids {
			size += len(id)
		}
		return slices.Clone(ids), size <= 8<<20, err
	})
	return slices.Clone(ids), err
}

type recallProject struct {
	slug, name string
	aliases    []string
}

// RecallProjects maps the visible project catalog in the same order as
// Projects. Each caller owns the result and every aliases slice it receives.
func RecallProjects[T any](s *Store, makeProject func(string, string, ...string) T) []T {
	s.reads.count(projectRequest)
	rows, _, _ := s.reads.projects.load(filepath.Join(s.Dir, KindProject), s.MutationVersion, s.scanRecallProjects)
	out := make([]T, len(rows))
	for i, p := range rows {
		out[i] = makeProject(p.slug, p.name, slices.Clone(p.aliases)...)
	}
	return out
}

func (s *Store) scanRecallProjects() ([]recallProject, bool, error) {
	s.reads.count(projectScan)
	ids, err := s.entityIDs(KindProject)
	rows := make([]recallProject, 0, len(ids))
	size := len(ids) * 56
	for _, id := range ids {
		var p Project
		ok, readErr := s.readMeta(s.path(KindProject, id, "meta.json"), &p)
		if readErr != nil {
			err = readErr
		}
		if !ok || readErr != nil || !p.Live() || p.Status == "ignored" {
			continue
		}
		row := recallProject{strings.Clone(p.Slug), strings.Clone(textfmt.OneLine(p.Name)), slices.Clone(p.Aliases)}
		size += len(row.slug) + len(row.name)
		for i, a := range row.aliases {
			row.aliases[i] = strings.Clone(a)
			size += 16 + len(a)
		}
		rows = append(rows, row)
	}
	return rows, size <= 2<<20, err
}

type chatName struct{ source, name string }
type chatRef struct{ kind, id string }

// Bucket by source and name so wildcard and exact kinds participate in
// the same ambiguity check. Keep the directory ID used by Chats, even
// when a legacy record's embedded ID differs.
type chatNames map[chatName][]chatRef

func (s *Store) scanChatNames() (chatNames, bool, error) {
	s.reads.count(chatScan)
	ids, err := s.entityIDs(KindChat)
	names := make(chatNames, len(ids))
	size := len(ids) * 160
	for _, id := range ids {
		var c Chat
		ok, readErr := s.readMeta(s.path(KindChat, id, "meta.json"), &c)
		if readErr != nil {
			err = readErr
		}
		if !ok || readErr != nil || c.Source == "" || c.Name == "" {
			continue
		}
		key := chatName{strings.Clone(c.Source), strings.Clone(c.Name)}
		names[key] = append(names[key], chatRef{strings.Clone(c.Kind), id})
		size += len(c.Source) + len(c.Name) + len(c.Kind) + len(id)
	}
	return names, size <= 4<<20, err
}

// ChatByName returns the sole matching chat and whether the lookup was
// ambiguous. Only the selected record is materialized on a cache hit.
func (s *Store) ChatByName(source, name, kind string, matches func(string, string) bool) (*Chat, bool) {
	s.reads.count(chatRequest)
	path := filepath.Join(s.Dir, KindChat)
	for range 2 {
		names, snapVersion, _ := s.reads.chats.load(path, s.reads.chatVersion.Load, s.scanChatNames)
		var id string
		found, ambiguous := false, false
		for _, ref := range names[chatName{source, name}] {
			if !matches(ref.kind, kind) {
				continue
			}
			if found {
				ambiguous = true
				break
			}
			found, id = true, ref.id
		}
		if snapVersion != s.reads.chatVersion.Load() {
			continue
		}
		if !found || ambiguous {
			return nil, ambiguous
		}
		c, ok := s.Chat(id)
		if !ok || c.Source != source || c.Name != name || !matches(c.Kind, kind) {
			s.reads.invalidate(KindChat)
			continue
		}
		if snapVersion == s.reads.chatVersion.Load() {
			return c, false
		}
	}
	return nil, false
}
