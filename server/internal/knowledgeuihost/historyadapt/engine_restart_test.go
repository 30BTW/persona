package historyadapt

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
)

type interruptedPictures struct {
	*resumeFeed
	mu    sync.Mutex
	asked map[string]int
}

func (h *interruptedPictures) ArchiveMedia(_ context.Context, _, ref string) (history.Media, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked[ref]++
	if ref == "img-27" && h.asked[ref] == 1 {
		return history.Media{}, connectorFailure("MAIN_QUEUE_TIMEOUT", false)
	}
	return history.Media{Mime: "image/png", Data: []byte("png")}, nil
}

func TestHistoryImageCutShortIsNotLost(t *testing.T) { checkInterruptedImage(t, false) }
func TestHistoryImageCutShortReusesSavedImageAcrossDriverRestart(t *testing.T) {
	checkInterruptedImage(t, true)
}
func checkInterruptedImage(t *testing.T, restart bool) {
	p, src := directHistory(t, 30, "a")
	h := &interruptedPictures{resumeFeed: src, asked: map[string]int{}}
	cfg := &h.config.Sources[0]
	cfg.Media = history.KBHistoryMediaOn
	cfg.ImageIntervalSeconds = &history.KBRange{.001, .001}
	base := h.hook
	h.hook = func(n int, q history.HistoryQuery, page *history.HistoryPage) error {
		if err := base(n, q, page); err != nil {
			return err
		}
		for i := range page.Messages {
			m := &page.Messages[i]
			if m.Position == "25" || m.Position == "27" {
				m.Type, m.Media = "IMAGE", []string{"img-" + m.Position}
			}
		}
		return nil
	}
	open := func() *kb.Store {
		store, err := kb.NewStore(p.dir)
		if err != nil {
			t.Fatal(err)
		}
		h.assets = (&kb.Engine{Store: store, ConsentSelection: func() *kb.Selection { return p.sel }, AttachmentDaysBySource: map[string]int{"source0": 3650}}).HistoryAssets(func(context.Context, string, bool) bool { return true })
		return store
	}
	check := func(want []int) {
		var text string
		if err := filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".md" || filepath.Base(filepath.Dir(path)) != "messages" {
				return err
			}
			raw, err := os.ReadFile(path)
			text += string(raw)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, match := range regexp.MustCompile(`#(\d+)\.`).FindAllStringSubmatch(text, -1) {
			n, _ := strconv.Atoi(match[1])
			got = append(got, n)
		}
		sort.Ints(got)
		if !slices.Equal(got, want) {
			t.Fatalf("kept %v, want %v", got, want)
		}
		if len(want) != 0 && (strings.Count(text, "[附件](") != 2 || strings.Count(text, "[附件]") != 2) {
			t.Fatal("missing or duplicate attachments")
		} // i18n-ignore: archive data
	}
	store := open()
	defer func() { store.CloseArchive() }()
	plan, _, _ := h.assets.LoadPlan("source0")
	if ok, err := h.assets.Handoff(t.Context(), "source0", "owner", true, plan.ApprovedAt(), h.assets.HistoryRevision()); err != nil || !ok {
		t.Fatal(err)
	}
	prog := runProgram(t)
	_, dispatch := New(h)
	if err := dispatch(t.Context(), prog, nil); err != nil {
		t.Fatal(err)
	}
	if stop, ok := h.assets.ReadStop(); !ok || stop.Code != "call_timeout" || h.notices != 1 {
		t.Fatalf("stop=%+v notices=%d", stop, h.notices)
	}
	check(nil)
	if st, _, err := h.assets.HistoryState("source0-a"); err != nil || st.Cursor != "" || st.Read != 0 {
		t.Fatalf("moved beyond aborted page %+v %v", st, err)
	}
	if err := h.assets.RemoveStop(); err != nil {
		t.Fatal(err)
	}
	if restart {
		store.CloseArchive()
		store = open()
		prog = runProgram(t)
		_, dispatch = New(h)
	}
	if err := dispatch(t.Context(), prog, nil); err != nil {
		t.Fatal(err)
	}
	var want []int
	for n := range 30 {
		want = append(want, n)
	}
	check(want)
	if h.asked["img-25"] != 1 || h.asked["img-27"] != 2 {
		t.Fatal(h.asked)
	}
	entries, err := os.ReadDir(filepath.Join(p.dir, "history", "media-staging"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			t.Fatal("staging survived successful commit")
		}
	}
	t.Log(fmt.Sprintf("restart=%v, kept=0..29, asked=%v", restart, h.asked))
}
