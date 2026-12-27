package knowledge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

type chatCompressorFunc func(context.Context, prompts.KBCompressInput) (kbwire.ChatDigest, error)

func (f chatCompressorFunc) DigestChat(ctx context.Context, _ prompts.KBOwner, in prompts.KBCompressInput) (kbwire.ChatDigest, error) {
	return f(ctx, in)
}

type compressionTestModel struct{}

func (compressionTestModel) JSONMax(_ context.Context, _, _ string, _ int, out any) error {
	return json.Unmarshal([]byte(`{"summary":"Builtin summary"}`), out)
}

func compressionLane(t *testing.T, c *Component) *Lane {
	t.Helper()
	for _, lane := range c.LaneSet(&Rounds{}).lanes {
		if lane.name == "chat-compression" {
			return lane
		}
	}
	t.Fatal("chat compression lane is missing")
	return nil
}

func TestKBChatCompressionOffKeepsArchiveBrowseAndForget(t *testing.T) {
	f := newFakeHub()
	f.hello.KB = &assistantwire.KBSettings{ChatCompressionOff: true}
	c := newKBService(t, f)
	e := kbEng(t, c)
	ctx := t.Context()
	if err := c.SetChatCompressor(ctx, chatCompressorFunc(func(context.Context, prompts.KBCompressInput) (kbwire.ChatDigest, error) {
		t.Error("compression ran while disabled")
		return kbwire.ChatDigest{}, nil
	})); err != nil {
		t.Fatal(err)
	}
	if n, err := archiveConnector(ctx, e, "example", &archiveFake{}, false); err != nil || n != 2 {
		t.Fatalf("archive: %d lines, %v", n, err)
	}
	id := kb.ChatID("example", "example-org-example-repo-12")
	chat, ok := e.Store.Chat(id)
	if !ok {
		t.Fatal("missing archived chat")
	}
	chat.CompressFailures = 1
	chat.CompressRetryAt = time.Now().Add(time.Hour)
	if err := e.Store.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{} }
	c.kbStartupPasses(ctx, e)
	if !c.kb.passed {
		t.Fatal("archive startup passes did not finish")
	}
	c.RunLane(ctx, e, compressionLane(t, c))
	view, err := kb.OpenReadOnly(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if raw, found, err := view.ChatStrict(id); err != nil || !found || raw.Pending != 2 || !raw.CompressedAt.IsZero() ||
		raw.CompressFailures != 1 || !raw.CompressRetryAt.Equal(chat.CompressRetryAt) {
		t.Fatalf("raw chat: %+v, %v, %v", raw, found, err)
	}
	if got := view.Since(id, time.Time{}, 10000); !strings.Contains(got, "Add the example") {
		t.Fatalf("raw read: %q", got)
	}
	if got := view.Summary(kb.KindChat, id); got != "" {
		t.Fatalf("unexpected compression result: %q", got)
	}
	cursor := filepath.Join(e.Store.Dir, "cursors", "example.json")
	if got, err := os.ReadFile(cursor); err != nil || string(got) != `{"cursor":"2"}` {
		t.Fatalf("archive cursor: %s, %v", got, err)
	}
	if forgotten, err := c.Forget(ctx, "example"); err != nil || forgotten.Chats != 1 {
		t.Fatalf("delete: %+v, %v", forgotten, err)
	}
	if _, ok, err := view.ChatStrict(id); ok || err != nil {
		t.Fatalf("deleted chat still visible: %v, %v", ok, err)
	}
	if _, err := os.Stat(cursor); !os.IsNotExist(err) {
		t.Fatalf("deleted cursor still present: %v", err)
	}
}

func TestKBCompressionStartupPassesYieldToForegroundReads(t *testing.T) {
	c := newKBService(t, newFakeHub())
	e := kbEng(t, c)
	e.Model, e.ModelFor = nil, nil
	c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{} }
	c.kbPressure.noteInteraction(time.Now())
	scans := &kbCompressionScans{}
	c.kbCompressionLane(t.Context(), e, scans)
	if scans.startupStep != 0 {
		t.Fatalf("ran %d startup passes during foreground activity", scans.startupStep)
	}
	c.kbPressure.noteInteraction(time.Now().Add(-2 * kbForegroundQuiet))
	scans.last = scans.last.Add(-kbScanEvery)
	c.kbCompressionLane(t.Context(), e, scans)
	if scans.startupStep != 2 {
		t.Fatalf("ran %d startup passes after foreground activity ended, want 2", scans.startupStep)
	}
}

type compressionDrainContext struct {
	context.Context
	waiting chan struct{}
}

func (ctx compressionDrainContext) Done() <-chan struct{} {
	close(ctx.waiting) // the switch is now waiting for the admitted write
	return ctx.Context.Done()
}

func TestKBChatCompressionWriterDrainsAndRollsBack(t *testing.T) {
	c := newKBService(t, newFakeHub())
	e := kbEng(t, c)
	e.Model, e.ModelFor = compressionTestModel{}, nil
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	at := time.Now().Add(-time.Hour).Truncate(time.Minute)
	src := ConnectorSource{id: "example", connector: "example"}
	chatID := func(id string) string { return kb.ChatID("example", id) }
	archive := func(id, text string, when time.Time) {
		t.Helper()
		if n, err := e.Ingest(ctx, src, kb.SourceChat{ID: id, Name: id, Kind: "pr"}, []kb.SourceMessage{{
			ID: id, SenderID: "example", SenderName: "Example", Type: "TEXT", Text: text, At: when,
		}}); err != nil || n != 1 {
			t.Fatalf("archive %s: %d lines, %v", id, n, err)
		}
	}
	archive("first", "First raw message", at)
	started, release := make(chan struct{}), make(chan struct{})
	if err := c.SetChatCompressor(ctx, chatCompressorFunc(func(ctx context.Context, in prompts.KBCompressInput) (kbwire.ChatDigest, error) {
		if !strings.Contains(in.News, "First raw message") {
			t.Error("outgoing writer admitted the wrong chat")
			return kbwire.ChatDigest{}, nil
		}
		close(started)
		select {
		case <-release:
			return kbwire.ChatDigest{Summary: "Replacement summary"}, nil
		case <-ctx.Done():
			return kbwire.ChatDigest{}, ctx.Err()
		}
	})); err != nil {
		t.Fatal(err)
	}
	lane := compressionLane(t, c)
	old := c.kb.chatCompression.selected()
	ended := make(chan struct{})
	go func() { defer close(ended); c.RunLane(ctx, e, lane) }()
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	wait(started)
	switched, waiting := make(chan error, 1), make(chan struct{})
	go func() { switched <- c.RestoreBuiltinChatCompressor(compressionDrainContext{ctx, waiting}) }()
	wait(waiting)
	if release, ok := c.kb.chatCompression.begin(old); ok {
		release()
		t.Fatal("a second job was admitted during drain")
	}
	select {
	case err := <-switched:
		t.Fatalf("switch returned before the write finished: %v", err)
	default:
	}
	archive("second", "Second raw message", at.Add(time.Minute))
	close(release)
	if err := <-switched; err != nil {
		t.Fatal(err)
	}
	wait(ended)
	if release, ok := c.kb.chatCompression.begin(old); ok {
		release()
		t.Fatal("a stale selection could still write")
	}
	first, _ := e.Store.Chat(chatID("first"))
	if first == nil || first.Pending != 0 || first.CoveredUntil.IsZero() ||
		!strings.Contains(e.Store.Summary(kb.KindChat, first.ID), "Replacement summary") {
		t.Fatalf("drain lost the in-flight commit: %+v", first)
	}
	c.RunLane(ctx, e, lane)
	second, _ := e.Store.Chat(chatID("second"))
	if second == nil || second.Pending != 0 || !strings.Contains(e.Store.Summary(kb.KindChat, second.ID), "Builtin summary") {
		t.Fatalf("rollback did not process pending work: %+v", second)
	}
	if after, _ := e.Store.Chat(first.ID); after == nil || !after.CoveredUntil.Equal(first.CoveredUntil) ||
		!strings.Contains(e.Store.Summary(kb.KindChat, first.ID), "Replacement summary") {
		t.Fatalf("rollback changed the previous checkpoint: %+v", after)
	}
}
