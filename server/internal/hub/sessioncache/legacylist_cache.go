package sessioncache

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"reflect"
	"sync"
	"time"
	"weak"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

const (
	legacyAnswersMax     = 16       // distinct viewer/filter scopes retained at most
	legacyAnswersMaxSize = 48 << 20 // total raw + gzipped bytes retained at most
	legacyAnswerMaxBody  = 16 << 20 // larger payloads still get ETag/304/gzip, just not retained
	legacyGzipMinSize    = 1024     // matches webasset.MinSize / hub.gzipMinSize
)

// legacyGzipWriters matches hub/gzip.go's DefaultCompression pool so pre-compressed bytes
// match what gzipResponses would emit.
var legacyGzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
	return w
}}

// LegacyListScope is the exact viewer and filter dimension for unpaged GET /api/v1/sessions.
// Two requests share a cached response and ETag only when every field matches.
type LegacyListScope struct {
	named            string
	machineID        string
	extensionManager string
	extension        string
	lang             i18n.Lang
	role             string
	spacesHidden     bool
	toldRestricted   bool
}

// NewLegacyListScope constructs a LegacyListScope from a request's exact viewer and filter dimensions.
func NewLegacyListScope(named, machineID, extensionManager, extension string, lang i18n.Lang, role string, spacesHidden, toldRestricted bool) LegacyListScope {
	return LegacyListScope{
		named:            named,
		machineID:        machineID,
		extensionManager: extensionManager,
		extension:        extension,
		lang:             lang,
		role:             role,
		spacesHidden:     spacesHidden,
		toldRestricted:   toldRestricted,
	}
}

// LegacyMachineInput is one matching machine's live read-only snapshot for a legacy whole-list request.
type LegacyMachineInput struct {
	id      string
	owner   string
	kept    []proto.Session
	deleted map[string]time.Time
	told    Told // populated only when scope.toldRestricted is true
}

// NewLegacyMachineInput constructs a LegacyMachineInput from one matching machine's live snapshot.
func NewLegacyMachineInput(id, owner string, kept []proto.Session, deleted map[string]time.Time, told Told) LegacyMachineInput {
	return LegacyMachineInput{id: id, owner: owner, kept: kept, deleted: deleted, told: told}
}

// LegacyListCache caches serialized and lazily pre-compressed gzip responses for unpaged
// GET /api/v1/sessions, keyed by LegacyListScope and validated against the exact live
// machine list, kept-slice identity (via weak.Pointer to avoid pinning old slices or ABA),
// deletion notes, told-to-do visibility, and per-machine invalidation generations.
type LegacyListCache struct {
	mu     sync.Mutex
	global uint64
	gens   map[string]uint64
	kept   map[LegacyListScope]*legacyAnswer
	size   int
	seq    uint64
}

type legacyMachineSnap struct {
	id      string
	owner   string
	gen     uint64
	first   weak.Pointer[proto.Session]
	n       int
	deleted map[string]time.Time
	told    Told
}

type legacyAnswer struct {
	global   uint64
	machines []legacyMachineSnap
	tag      string
	body     []byte

	gzOnce sync.Once
	gz     []byte

	kept    bool
	counted int
	order   uint64
}

// InvalidateMachine bumps mid's generation so any cached answer covering mid is rebuilt on
// the next request, and any in-flight build that started before the change is not retained.
func (c *LegacyListCache) InvalidateMachine(mid string) {
	c.mu.Lock()
	if c.gens == nil {
		c.gens = map[string]uint64{}
	}
	c.gens[mid]++
	c.mu.Unlock()
}

// InvalidateAll bumps the global generation so no previously cached answer is reused.
func (c *LegacyListCache) InvalidateAll() {
	c.mu.Lock()
	c.global++
	c.mu.Unlock()
}

// Serve answers unpaged GET /api/v1/sessions for scope and machines. When a cached entry
// matches the exact live snapshot, If-None-Match returns 304 Not Modified before any row
// filtering or JSON encoding, and 200 responses reuse the cached JSON or pre-compressed
// gzip bytes.
func (c *LegacyListCache) Serve(w http.ResponseWriter, r *http.Request, scope LegacyListScope, machines []LegacyMachineInput, wantGzip bool) {
	var genStack [8]uint64
	var startGens []uint64
	if len(machines) <= len(genStack) {
		startGens = genStack[:len(machines)]
	} else {
		startGens = make([]uint64, len(machines))
	}

	c.mu.Lock()
	startGlobal := c.global
	for i := range machines {
		startGens[i] = c.gens[machines[i].id]
	}
	if a := c.kept[scope]; a != nil {
		if a.matches(startGlobal, machines, startGens, scope.toldRestricted) {
			c.seq++
			a.order = c.seq
			c.mu.Unlock()
			c.write(w, r, a, wantGzip)
			return
		}
		c.drop(scope)
	}
	c.mu.Unlock()

	body := encodeLegacyList(scope, machines)
	tag := legacyListETag(scope, body)
	a := &legacyAnswer{global: startGlobal, tag: tag, body: body}
	if len(body) <= legacyAnswerMaxBody {
		a.machines = snapshotLegacyMachines(machines, startGens, scope.toldRestricted)
		c.mu.Lock()
		if c.global == startGlobal && c.gensMatch(machines, startGens) {
			c.keep(scope, a)
		}
		c.mu.Unlock()
	}
	c.write(w, r, a, wantGzip)
}

func snapshotLegacyMachines(machines []LegacyMachineInput, gens []uint64, toldRestricted bool) []legacyMachineSnap {
	if len(machines) == 0 {
		return nil
	}
	snaps := make([]legacyMachineSnap, len(machines))
	for i := range machines {
		m := &machines[i]
		snap := legacyMachineSnap{
			id:      m.id,
			owner:   m.owner,
			gen:     gens[i],
			n:       len(m.kept),
			deleted: m.deleted,
		}
		if len(m.kept) > 0 {
			snap.first = weak.Make(&m.kept[0])
		}
		if toldRestricted {
			snap.told = m.told
		}
		snaps[i] = snap
	}
	return snaps
}

func (a *legacyAnswer) matches(global uint64, machines []LegacyMachineInput, gens []uint64, toldRestricted bool) bool {
	if a.global != global || len(a.machines) != len(machines) {
		return false
	}
	for i := range machines {
		s := &a.machines[i]
		m := &machines[i]
		if s.id != m.id || s.owner != m.owner || s.gen != gens[i] {
			return false
		}
		if s.n != len(m.kept) {
			return false
		}
		if s.n > 0 && s.first.Value() != &m.kept[0] {
			return false
		}
		if !sameDeleted(s.deleted, m.deleted) {
			return false
		}
		if toldRestricted && !s.told.Same(m.told) {
			return false
		}
	}
	return true
}

func sameDeleted(a, b map[string]time.Time) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	if reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer() {
		return true
	}
	return maps.Equal(a, b)
}

func (c *LegacyListCache) gensMatch(machines []LegacyMachineInput, startGens []uint64) bool {
	for i := range machines {
		if c.gens[machines[i].id] != startGens[i] {
			return false
		}
	}
	return true
}

func (c *LegacyListCache) keep(scope LegacyListScope, a *legacyAnswer) {
	c.drop(scope)
	if c.kept == nil {
		c.kept = map[LegacyListScope]*legacyAnswer{}
	}
	for len(c.kept) > 0 && (len(c.kept) >= legacyAnswersMax || c.size+len(a.body) > legacyAnswersMaxSize) {
		c.dropOldest(nil)
	}
	c.seq++
	a.order = c.seq
	c.kept[scope] = a
	a.kept, a.counted = true, len(a.body)
	c.size += a.counted
}

func (c *LegacyListCache) dropOldest(except *legacyAnswer) {
	var oldest LegacyListScope
	var order uint64
	found := false
	for k, b := range c.kept {
		if b != except && (!found || b.order < order) {
			oldest, order, found = k, b.order, true
		}
	}
	if found {
		c.drop(oldest)
	}
}

func (c *LegacyListCache) drop(scope LegacyListScope) {
	if a := c.kept[scope]; a != nil {
		c.size -= a.counted
		a.kept, a.counted = false, 0
		delete(c.kept, scope)
	}
}

// gzipped compresses a.body once and counts the gzipped bytes against the cache size budget while kept.
func (c *LegacyListCache) gzipped(a *legacyAnswer) []byte {
	a.gzOnce.Do(func() {
		var b bytes.Buffer
		gz := legacyGzipWriters.Get().(*gzip.Writer)
		gz.Reset(&b)
		_, _ = gz.Write(a.body)
		_ = gz.Close()
		gz.Reset(io.Discard)
		legacyGzipWriters.Put(gz)
		c.mu.Lock()
		a.gz = b.Bytes()
		if a.kept {
			a.counted += len(a.gz)
			c.size += len(a.gz)
			for c.size > legacyAnswersMaxSize && len(c.kept) > 1 {
				c.dropOldest(a)
			}
		}
		c.mu.Unlock()
	})
	return a.gz
}

func (c *LegacyListCache) write(w http.ResponseWriter, r *http.Request, a *legacyAnswer, wantGzip bool) {
	hd := w.Header()
	hd.Set("Content-Type", "application/json; charset=utf-8")
	hd.Set("ETag", a.tag)
	gz := wantGzip && len(a.body) >= legacyGzipMinSize &&
		hd.Get("Content-Encoding") == "" && hd.Get("Content-Range") == "" && len(hd.Values("Set-Cookie")) == 0
	if inm := r.Header.Values("If-None-Match"); len(inm) > 0 && assistantwire.WeakETagMatches(inm, a.tag) {
		hd.Del("Content-Length")
		if gz {
			hd.Add("Vary", "Accept-Encoding")
		}
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := a.body
	if gz {
		body = c.gzipped(a)
		hd.Del("Content-Length")
		hd.Set("Content-Encoding", "gzip")
		hd.Add("Vary", "Accept-Encoding")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func encodeLegacyList(scope LegacyListScope, machines []LegacyMachineInput) []byte {
	totalRows := 0
	for i := range machines {
		totalRows += len(machines[i].kept)
	}
	capHint := min(4<<20, max(256, totalRows*512+32))
	buf := append(make([]byte, 0, capHint), `{"sessions":[`...)
	var scratch proto.Session
	rows := 0
	for mi := range machines {
		m := &machines[mi]
		for i := range m.kept {
			s := &m.kept[i]
			if s.IsDeleted() || (s.Archived && !s.Assistant) || s.SessionHidden() || proto.SessionHiddenByDeletion(*s, m.deleted) {
				continue
			}
			if scope.spacesHidden && sessionlist.SpaceSession(s) {
				continue
			}
			scratch = *s
			if scope.toldRestricted {
				scratch, _ = m.told.Row(scratch)
			}
			scratch.Manager = m.owner
			scratch.AttentionReason = AttentionReason(scope.lang, scratch.AttentionReason)
			scratch.CutLegacyList()
			mark := len(buf)
			if rows > 0 {
				buf = append(buf, ',')
			}
			row, ok := proto.AppendSession(buf, &scratch)
			if !ok {
				raw, err := json.Marshal(&scratch)
				if err != nil {
					buf = buf[:mark]
					continue
				}
				row = append(buf, raw...)
			}
			buf = row
			rows++
		}
	}
	return append(buf, "]}\n"...)
}

// legacyListETag derives W/"s1-<32 hex>" deterministically from both the canonical viewer/filter scope
// and the serialized JSON body, ensuring different scopes never share an ETag across permission or
// filter boundaries even when their serialized rows happen to be identical.
func legacyListETag(scope LegacyListScope, body []byte) string {
	sum := sha256.New()
	writeScopeField(sum, scope.named)
	writeScopeField(sum, scope.machineID)
	writeScopeField(sum, scope.extensionManager)
	writeScopeField(sum, scope.extension)
	writeScopeField(sum, string(scope.lang))
	writeScopeField(sum, scope.role)
	var flags [2]byte
	if scope.spacesHidden {
		flags[0] = 1
	}
	if scope.toldRestricted {
		flags[1] = 1
	}
	sum.Write(flags[:])
	sum.Write(body)
	return `W/"s1-` + hex.EncodeToString(sum.Sum(nil)[:16]) + `"`
}

func writeScopeField(w io.Writer, s string) {
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], uint64(len(s)))
	_, _ = w.Write(n[:])
	_, _ = io.WriteString(w, s)
}
