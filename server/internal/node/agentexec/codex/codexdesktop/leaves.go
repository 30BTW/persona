package codexdesktop

import (
	"bufio"
	"container/list"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/rpc"
)

// newUUID returns a random RFC 4122 version 4 UUID string.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// canonicalCodexHome is home absolute with its links resolved, as the node registers homes.
func canonicalCodexHome(home, base string) string {
	return codexhome.CanonicalHome(home, base, func(p string) string {
		return localpath.ResolveExisting(p, filepath.EvalSymlinks)
	})
}

// envValue returns the value of k in an environment list.
func envValue(env []string, k string) string {
	for _, kv := range env {
		if strings.HasPrefix(kv, k+"=") {
			return kv[len(k)+1:]
		}
	}
	return ""
}

// withDirsAfter appends missing directories to a PATH list.
func withDirsAfter(path string, dirs []string) string {
	list := filepath.SplitList(path)
	for _, d := range dirs {
		if !slices.ContainsFunc(list, func(p string) bool { return p != "" && filepath.Clean(p) == d }) {
			list = append(list, d)
		}
	}
	return strings.Join(list, string(os.PathListSeparator))
}

// withoutEnv clones environ dropping the named keys (or prefixes with "*").
func withoutEnv(environ, clear []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		for _, c := range clear {
			if p, ok := strings.CutSuffix(c, "*"); ok && strings.HasPrefix(key, p) || key == c {
				return true
			}
		}
		return false
	})
}

// lru is a small generic least-recently-used cache.
type lru[K comparable, V any] struct {
	max   int
	items map[K]*list.Element
	order list.List
}

type lruItem[K comparable, V any] struct {
	key K
	val V
}

func newLRU[K comparable, V any](max int) *lru[K, V] {
	return &lru[K, V]{max: max, items: map[K]*list.Element{}}
}

func (c *lru[K, V]) get(k K) (V, bool) {
	el, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lruItem[K, V]).val, true
}

func (c *lru[K, V]) peek(k K) (V, bool) {
	el, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	return el.Value.(*lruItem[K, V]).val, true
}

func (c *lru[K, V]) put(k K, v V) {
	if el, ok := c.items[k]; ok {
		el.Value.(*lruItem[K, V]).val = v
		c.order.MoveToFront(el)
		return
	}
	c.items[k] = c.order.PushFront(&lruItem[K, V]{key: k, val: v})
	for c.max > 0 && c.order.Len() > c.max {
		c.removeOldest()
	}
}

func (c *lru[K, V]) delete(k K) {
	el, ok := c.items[k]
	if !ok {
		return
	}
	c.order.Remove(el)
	delete(c.items, k)
}

func (c *lru[K, V]) removeOldest() V {
	el := c.order.Back()
	c.order.Remove(el)
	item := el.Value.(*lruItem[K, V])
	delete(c.items, item.key)
	return item.val
}

// delivery seam aliases keep the moved call sites stable while routing to the
// typed delivery core. The moved refusal call sites all pass a nil payload;
// the variadic ...any keeps the engine free of untyped payload maps.
const deliveredNone = DeliveredNone

func refusal(code, message string, _ ...any) error { return Refusal(code, message) }

func uncertain(err error) error { return Uncertain(err) }

func maybeDelivered(err error) bool { return MaybeDelivered(err) }

func deliveredOf(e *rpc.Error) string { return DeliveredOf(e) }

// errSeamNotWired is returned by node-bound seams before the node bridge installs them.
var errSeamNotWired = errors.New("codexdesktop: node seam not wired")

// ---- pure leaf ports ----

func rolloutUUID(id string) bool { return codexrewrite.IsUUID(id) }

func codexDesktopAppGUI(exe string) bool { return codexdiscovery.DesktopAppGUI(exe) }

func parentPID(pid int) (int, error) { return procinfo.Parent(pid) }

func codexAppNodeBin(cli string) string { return codexstart.AppNodeBin(cli) }

// codexGlobalStateExists reports whether the App's global state database is
// present for home (Windows bus availability probe).
func codexGlobalStateExists(home string) bool { return appdb.GlobalStateExists(home) }

// codexHeaderLineMax bounds the first session_meta line read for origin
// classification; it mirrors usagemeter.CodexHeaderLineMax (8 MiB).
const codexHeaderLineMax = 8 << 20

var codexLineReaders = sync.Pool{
	New: func() any { return bufio.NewReaderSize(nil, 32<<10) },
}

// codexWriterLockHeldOS is the node-free flock/LockFileEx probe.
func codexWriterLockHeldOS(src Source) bool {
	return codextakeover.WriterLockHeld(src.home, src.thread)
}

// ---- node-bound seams (installed by the node bridge) ----

// CodexStdio is the engine view of a bundled Codex CLI stdio connection.
type CodexStdio struct {
	callFn  func(ctx context.Context, method string, params any, out any) error
	closeFn func()
}

// NewCodexStdio builds the stdio handle from the node bridge's call/close functions.
func NewCodexStdio(callFn func(ctx context.Context, method string, params any, out any) error, closeFn func()) *CodexStdio {
	return &CodexStdio{callFn: callFn, closeFn: closeFn}
}

func (s *CodexStdio) call(ctx context.Context, method string, params any, out any) error {
	if s == nil || s.callFn == nil {
		return errSeamNotWired
	}
	return s.callFn(ctx, method, params, out)
}

func (s *CodexStdio) close() {
	if s != nil && s.closeFn != nil {
		s.closeFn()
	}
}

var (
	CodexRolloutReader    func(f *os.File) (io.Reader, func(), error)
	StartCodexStdio       func(ctx context.Context, cli, home, dir string) (*CodexStdio, error)
	BundledCodexCLIs      func() []string
	ScanCodexProcesses    func() []Process
	ProcessExecPath       func(pid int) (string, error)
	PrepareDesktopChild   func(cmd *exec.Cmd)
	KillGroupOnCancel     func(cmd *exec.Cmd)
	AgentExecutableOnDisk func(bin string) string
	DesktopSeedEnv        func(env []string) []string
)

// Seam constants that are pure values.
const (
	codexAppClient       = "persona_codex_app"
	codexAssistantClient = "persona"
)
