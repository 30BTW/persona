package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestMediaStagingRoundTripKeyIsolationAndRemove(t *testing.T) {
	dir := t.TempDir()
	path := func(owner, source, chat, ref string) string {
		c := &conversation{id: archiveID(source, chat), read: history.KBHistoryRead{Source: source, Chat: history.HistoryChat{ID: chat}}}
		return stagingPath(dir, owner, c, ref)
	}
	name := path("owner", "chat", "chat-a", "img-25")
	media := history.Media{Mime: "image/png", Data: []byte("png-bytes")}
	store := func() {
		if err := writeJSONFile(name, media); err != nil {
			t.Fatal(err)
		}
	}
	store()
	if m, ok := stagedImage(name); !ok || m.Mime != media.Mime || !slices.Equal(media.Data, m.Data) {
		t.Fatal(m, ok)
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if _, ok := stagedImage(name); ok {
		t.Fatal("survived removal")
	}
	store()
	for _, other := range []string{path("owner", "chat", "chat-b", "img-25"), path("owner", "other-source", "chat-a", "img-25"), path("owner", "chat", "chat-a", "img-27"), path("other", "chat", "chat-a", "img-25"), path("", "chat", "chat-a", "img-25")} {
		if _, ok := stagedImage(other); ok {
			t.Fatal("staging key leaked")
		}
	}
}

type mediaHost struct {
	*resumeFeed
	filing         string
	ctl            *controls
	t              *testing.T
	listed         atomic.Int32
	inflight, peak atomic.Int32
}

func (h *mediaHost) Archives(ctx context.Context) ([]history.ArchiveSource, error) {
	src, err := h.resumeFeed.Archives(ctx)
	src[0].Sources = []string{"source0", h.filing}
	return src, err
}
func (h *mediaHost) enter() func() {
	n := h.inflight.Add(1)
	for old := h.peak.Load(); old < n && !h.peak.CompareAndSwap(old, n); old = h.peak.Load() {
	}

	if h.ctl.calls.TryLock() {
		h.ctl.calls.Unlock()
		h.t.Error("connector request outside the shared lock")
	}
	return func() { h.inflight.Add(-1) }
}
func (h *mediaHost) HistoryChats(context.Context, string) ([]history.HistoryChat, error) {
	defer h.enter()()
	h.listed.Add(1)
	return nil, nil
}
func (h *mediaHost) ArchiveMedia(ctx context.Context, id, ref string) (history.Media, error) {
	defer h.enter()()
	m, err := h.resumeFeed.ArchiveMedia(ctx, id, ref)
	if err == nil {
		m.Data = append(m.Data, ref...)
	}
	return m, err
}
func (h *mediaHost) HistoryPage(ctx context.Context, id string, q history.HistoryQuery) (history.HistoryPage, error) {
	defer h.enter()()
	return h.pairSource.HistoryPage(ctx, id, q)
}

func mediaExample(t *testing.T, n int, filing string, refs map[string]string) (*pair, *mediaHost, *kb.Store, *conversation) {
	t.Helper()
	p, r := directHistory(t, n, "a")
	h := &mediaHost{resumeFeed: r, filing: filing, t: t}
	h.ctl = &controls{host: h, instance: "images"}
	cfg := &h.config.Sources[0]
	cfg.Media = history.KBHistoryMediaOn
	cfg.ImageIntervalSeconds = &history.KBRange{.000001, .000001}
	cfg.BatchCalls = &history.KBRange{500, 500}
	store, err := kb.NewStore(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.CloseArchive() })
	h.assets = (&kb.Engine{Store: store, ConsentSelection: func() *kb.Selection { return p.sel }, AttachmentDaysBySource: map[string]int{"source0": 3650, filing: 3650}}).HistoryAssets(func(context.Context, string, bool) bool { return true })
	chat := history.HistoryChat{ID: "a", Kind: "dm"}
	plan, _, _ := h.assets.LoadPlan("source0")
	if filing != "source0" {
		chat.Source = filing
		if err := plan.Regenerate([]history.HistoryChat{chat}, p.now); err != nil {
			t.Fatal(err)
		}
		if _, err := plan.Approve(p.now); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := h.assets.Handoff(t.Context(), "source0", "owner", true, plan.ApprovedAt(), h.assets.HistoryRevision()); err != nil || !ok {
		t.Fatal(err)
	}
	base := h.hook
	h.hook = func(i int, q history.HistoryQuery, pg *history.HistoryPage) error {
		if err := base(i, q, pg); err != nil {
			return err
		}
		for j := range pg.Messages {
			m := &pg.Messages[j]
			if ref := refs[m.Position]; ref != "" {
				m.Type, m.Media = "IMAGE", []string{ref}
			}
		}
		return nil
	}
	return p, h, store, &conversation{id: archiveID(filing, "a"), read: history.KBHistoryRead{Source: "source0", Chat: chat, Need: h.assets.Selection().Need("source0", chat)}}
}
func TestHistoryOneRequestInFlight(t *testing.T) {
	refs := map[string]string{}
	for i := 0; i < 120; i += 7 {
		refs[fmt.Sprint(i)] = fmt.Sprintf("img-%d", i)
	}
	p, h, _, _ := mediaExample(t, 120, "source0", refs)
	list := make(chan error, 1)
	base := h.hook
	h.hook = func(n int, q history.HistoryQuery, pg *history.HistoryPage) error {
		if n == 1 {
			go func() { _, err := h.ctl.listChats(t.Context(), p.dir, "source0"); list <- err }()
		}
		if err := base(n, q, pg); err != nil {
			return err
		}
		for i, m := range pg.Messages {
			pg.Messages[i].Text = fmt.Sprintf("tok_a_%s_", m.Position)
		}
		return nil
	}
	slot := interceptProgram{runProgram(t), func(op *engineOp) {
		if op.Op == "wait" {
			var d time.Duration
			if unpack(op.Args, &d) != nil {
				t.Fatal("invalid delay")
			}
			p.now = p.now.Add(d)
			op.Args = json.RawMessage("0")
		}
	}}
	s := &session{ctx: t.Context(), ctl: h.ctl, slot: slot, assets: h.assets, now: h.now, closed: func() { t.Fatal("failed stop") }}
	if err := s.run(); err != nil {
		t.Fatal(err)
	}
	if h.peak.Load() != 1 {
		t.Fatal("concurrent requests", h.peak.Load())
	}
	if got, _ := p.archived(t); len(got["a"]) != 120 {
		t.Fatal("archive", len(got["a"]))
	}
	if err := <-list; err != nil || h.listed.Load() != 1 || len(h.images) != len(refs) || p.state(t, "a").Written != 120 {
		t.Fatal(err, h.listed.Load(), len(h.images), p.state(t, "a"))
	}
}
func TestHistoryImageStagingReleasedForCrossFiledChat(t *testing.T) {
	p, h, store, c := mediaExample(t, 12, "other-archive", map[string]string{"5": "img-cross-5"})
	if err := h.ctl.dispatch(t.Context(), runProgram(t), nil); err != nil {
		t.Fatal(err)
	}
	text := store.Since(c.id, time.Time{}, 1<<20)
	if strings.Count(text, "#") < 12 || len(h.images) != 1 || strings.Count(text, "[附件](") != 1 {
		t.Fatal(text, h.images)
	} // i18n-ignore: archive data
	entries, err := os.ReadDir(filepath.Join(historyDir(p.dir), "media-staging"))
	if err != nil || len(entries) != 0 {
		t.Fatal(err, entries)
	}
}
func TestMediaStagingFailureLogOmitsRawRef(t *testing.T) {
	const ref = "private/user-alice/secret-attachment-99182.png"
	p, h, _, c := mediaExample(t, 5, "source0", map[string]string{"4": ref})
	if err := os.MkdirAll(stagingPath(p.dir, "owner", c, ref), 0700); err != nil {
		t.Fatal(err)
	}
	if err := h.ctl.dispatch(t.Context(), &smokeProgram{pairProgram: runProgram(t), forbidden: []string{ref, p.dir}}, nil); err != nil {
		t.Fatal(err)
	}
	logs := strings.Join(h.logs, "\n")
	if strings.Contains(logs, ref) || strings.Contains(logs, p.dir) || !strings.Contains(logs, "cannot stage history image") {
		t.Fatal("missing or unsafe failure log")
	}
}
func TestLoadMediaStagingRejectsDisallowedOversizedAndSymlinkEntries(t *testing.T) {
	t.Run("disallowed_mime_misses_and_refetches_cleanly", func(t *testing.T) {
		p, h, _, c := mediaExample(t, 5, "source0", map[string]string{"2": "img-corrupt"})
		path := stagingPath(p.dir, "owner", c, "img-corrupt")
		if err := writeFileAtomic(path, []byte(`{"mime":"text/plain","data":"YWJj","saved_at_unix":1}`)); err != nil {
			t.Fatal(err)
		}
		if _, ok := stagedImage(path); ok {
			t.Fatal("accepted text/plain")
		}
		if err := h.ctl.dispatch(t.Context(), runProgram(t), nil); err != nil {
			t.Fatal(err)
		}
		if _, stop := h.assets.ReadStop(); stop || len(h.images) != 1 {
			t.Fatal("corrupt entry", h.images)
		}
		p.done(t, "a")
	})

	t.Run("oversized_and_symlink_entries_miss", func(t *testing.T) {
		data := t.TempDir()
		if err := os.MkdirAll(historyDir(data), 0o700); err != nil {
			t.Fatal(err)
		}
		// Sparse file larger than ((history.ArchiveMediaMost+2)/3)*4+4096 must be rejected via Lstat without reading.
		overPath := filepath.Join(historyDir(data), "img-huge")
		f, err := os.OpenFile(overPath, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(((history.ArchiveMediaMost+2)/3)*4 + 4096 + 1); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()
		if _, ok := stagedImage(overPath); ok {
			t.Fatal("loadMediaStaging accepted oversized staging entry")
		}

		// Symlink pointing outside staging dir must be rejected.
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(`{"mime":"image/png","data":"cG5n","saved_at_unix":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		symPath := filepath.Join(historyDir(data), "img-sym")
		if err := os.Symlink(outside, symPath); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		if _, ok := stagedImage(symPath); ok {
			t.Fatal("loadMediaStaging followed symlink")
		}
	})
}

func TestImageWaitAndDeferredResume(t *testing.T) {
	t.Run("resume", func(t *testing.T) { checkImageWait(t, false) })
	t.Run("oversize", func(t *testing.T) { checkImageWait(t, true) })
}

func checkImageWait(t *testing.T, oversized bool) {
	p, h, store, c := mediaExample(t, 1, "source0", map[string]string{"0": "one"})
	b := history.HistoryChat{ID: "b", Kind: "dm"}
	h.chats = append(h.chats, &pairChat{id: "b", kind: "dm", rows: []pairRow{{pos: 0, at: p.now}}})
	plan, _, _ := h.assets.LoadPlan("source0")
	if err := plan.Regenerate([]history.HistoryChat{c.read.Chat, b}, p.now); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Approve(p.now); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.assets.Handoff(t.Context(), "source0", "owner", true, plan.ApprovedAt(), h.assets.HistoryRevision()); err != nil || !ok {
		t.Fatal(err)
	}
	need := h.assets.Selection().Need("source0", b)
	if err := seedHistory(t, p.dir, "source0-b", history.HistoryState{Source: "source0", SourceID: "b", Connector: "source0", Plan: &need, State: history.HistoryDeferred, DeferredReason: "local_gap", UpdatedAt: p.now}); err != nil {
		t.Fatal(err)
	}
	base := h.hook
	h.hook = func(i int, q history.HistoryQuery, pg *history.HistoryPage) error {
		if err := base(i, q, pg); err != nil {
			return err
		}
		if q.Chat == "a" {
			pg.Messages[0].Media = []string{"one", "two", "three"}
		} else {
			pg.Messages[0].Media = nil
			pg.Messages[0].Type = "TEXT"
		}
		return nil
	}
	h.busy = 2
	called := false
	proc := runProgram(t)
	slot := interceptProgram{proc, func(op *engineOp) {
		if op.Op != "wait" {
			return
		}
		var dur time.Duration
		if unpack(op.Args, &dur) != nil {
			t.Fatal("invalid wait")
		}
		if len(h.images) == 2 && !called {
			called = true
			out, err := h.ctl.Call(t.Context(), proc, "kb_history_resume", json.RawMessage(`{"source":"source0","requeue_deferred":true}`))
			if err != nil || !readStatus(p.dir)["source0"].RequeueDeferred {
				t.Fatal(out, err)
			}
			t.Log("resumed during image wait", dur)
			if oversized {
				op.Args = json.RawMessage(`"` + strings.Repeat("x", frameLimit) + `"`)
				return
			}
		}
		p.now = p.now.Add(dur)
		op.Args = json.RawMessage("0")
	}}
	run := func() error {
		s := &session{ctx: t.Context(), ctl: h.ctl, slot: slot, assets: h.assets, now: h.now, closed: func() { t.Fatal("failed stop") }}
		return s.run()
	}
	err := run()
	if oversized {
		stop, ok := h.assets.ReadStop()
		if !called || !errors.Is(err, errFrame) || errors.Is(err, history.ErrHistoryNotApproved) || !ok || stop.Code != "write_failed" || h.notices != 1 || h.perChat["a"] != 1 || len(h.images) != 2 {
			t.Fatal(err, stop, ok, h.notices, h.pages, h.images)
		}
		if err := h.ctl.dispatch(t.Context(), proc, nil); err != nil || h.notices != 1 || h.perChat["a"] != 1 || len(h.images) != 2 {
			t.Fatal(err, h.notices, h.pages, h.images)
		}
		return
	}
	st, _, _ := h.assets.HistoryState("source0-a")
	t.Log("first run", err, h.pages, h.images, st.State, st.Written)
	if err != nil || !called || h.perChat["a"] != 1 || strings.Count(store.Since(c.id, time.Time{}, 1<<20), "[附件](") != 3 || !slices.Equal(h.images, []string{"one", "two", "two", "three"}) || !st.Finished() || st.Written != 1 {
		t.Fatal("image delivery lost", store.Since(c.id, time.Time{}, 1<<20)) // i18n-ignore: archive data
	}
	if err := run(); err != nil || h.pages != 2 || h.perChat["b"] != 1 || len(h.images) != 4 || readStatus(p.dir)["source0"].RequeueDeferred {
		t.Fatal("duplicate after restart", err, h.pages, h.images)
	}
}
