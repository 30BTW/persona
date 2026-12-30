package wechat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/wechat/internal/wechat/ilink"
	"github.com/nwverse/persona/sdk/go/wire"
)

// newMemSendBot builds a bound Bot backed by an in-memory fakeILink (no local sockets),
// so file-out tests run deterministically in loopback-restricted sandboxes.
func newMemSendBot(t *testing.T, lang string) (*Bot, *fakeILink, *fakeHub, ilink.Credentials, *ilink.Client) {
	t.Helper()
	f := &fakeILink{t: t}
	hub := &fakeHub{}
	sec := &memSecrets{}
	bot := New(Options{
		Hub:     hub,
		Lang:    lang,
		DataDir: t.TempDir(),
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, Agent: "Persona/test", HTTP: &http.Client{Transport: f}})
		},
	}, sec)
	creds := ilink.Credentials{Token: "BT-SECRET", BotID: "bot@im.bot", UserID: owner, BaseURL: ilink.AuthOrigin}
	c, err := bot.opt.NewClient(creds.BaseURL, creds.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.loaded = true
	bot.client = c
	bot.st.Creds = &creds
	bot.st.Context = "ctx-initial"
	bot.mu.Unlock()
	return bot, f, hub, creds, c
}

func (f *fakeILink) sentFiles(t *testing.T) ([]sentFile, [][]byte) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var plain [][]byte
	for _, sf := range f.files {
		keyHex, err := base64.StdEncoding.DecodeString(sf.AESKey)
		if err != nil {
			t.Fatalf("file aes_key %q: %v", sf.AESKey, err)
		}
		key, err := hex.DecodeString(string(keyHex))
		if err != nil || len(key) != 16 {
			t.Fatalf("file aes_key is not base64 of hex key: %q", keyHex)
		}
		data, err := ilink.DecryptECB(f.uploads[sf.Query], key)
		if err != nil {
			t.Fatalf("file %s decrypt: %v", sf.Query, err)
		}
		plain = append(plain, data)
	}
	return append([]sentFile(nil), f.files...), plain
}

func (f *fakeILink) sentVideos(t *testing.T) ([]sentVideo, [][]byte) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var plain [][]byte
	for _, sv := range f.videos {
		keyHex, err := base64.StdEncoding.DecodeString(sv.AESKey)
		if err != nil {
			t.Fatalf("video aes_key %q: %v", sv.AESKey, err)
		}
		key, err := hex.DecodeString(string(keyHex))
		if err != nil || len(key) != 16 {
			t.Fatalf("video aes_key is not base64 of hex key: %q", keyHex)
		}
		data, err := ilink.DecryptECB(f.uploads[sv.Query], key)
		if err != nil {
			t.Fatalf("video %s decrypt: %v", sv.Query, err)
		}
		plain = append(plain, data)
	}
	return append([]sentVideo(nil), f.videos...), plain
}

func testFileBlob(name, mime string, raw []byte) wire.ChannelBlob {
	return wire.ChannelBlob{
		Name: name,
		Mime: mime,
		Data: base64.StdEncoding.EncodeToString(raw),
	}
}

func TestSendFileRoutesMP3AndVideoAndRecordsQuote(t *testing.T) {
	bot, f, _, _, _ := newMemSendBot(t, langEn)
	f.sendID = "srv-file-101"
	ctx := context.Background()

	mp3Data := []byte("ID3\x03\x00\x00\x00\x00\x00\x00\xff\xfb\x90\x64sample-audio-bytes")
	mp4Data := []byte("\x00\x00\x00\x18ftypmp42sample-video-bytes")

	// Empty-text file-only frame (matches Core's per-file ref#file-N framing).
	p1 := wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "answer:1#file-1",
		ReplyTo:      "msg:10",
		Kind:         wire.ChannelSendKindAnswer,
		Files:        []wire.ChannelBlob{testFileBlob("../../bad\n/track.mp3", "audio/mpeg", mp3Data)},
	}
	if _, err := bot.Send(ctx, p1); err != nil {
		t.Fatalf("send MP3 file: %v", err)
	}

	files, plainFiles := f.sentFiles(t)
	if len(files) != 1 || len(plainFiles) != 1 {
		t.Fatalf("got %d files, want 1", len(files))
	}
	if files[0].FileName != "track.mp3" || files[0].Len != strconv.Itoa(len(mp3Data)) || !bytes.Equal(plainFiles[0], mp3Data) {
		t.Fatalf("sent file mismatch: meta=%+v plain=%q", files[0], plainFiles[0])
	}
	if f.uploadReq[0]["media_type"] != float64(3) {
		t.Fatalf("MP3 media_type = %v, want 3 (FILE)", f.uploadReq[0]["media_type"])
	}
	if got := bot.quotes.lookup(quoteCacheID(owner, "srv-file-101")); !strings.Contains(got, "track.mp3") || !strings.Contains(got, strconv.Itoa(len(mp3Data))) {
		t.Fatalf("quote index for sent file = %q, want file summary", got)
	}

	// Video frame routed to media_type=2 and video_item, with fallback filename when blank.
	f.sendID = "srv-vid-102"
	p2 := wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "answer:1#file-2",
		ReplyTo:      "msg:10",
		Kind:         wire.ChannelSendKindAnswer,
		Files:        []wire.ChannelBlob{testFileBlob("   ", "video/mp4", mp4Data)},
	}
	if _, err := bot.Send(ctx, p2); err != nil {
		t.Fatalf("send MP4 video: %v", err)
	}
	videos, plainVideos := f.sentVideos(t)
	if len(videos) != 1 || len(plainVideos) != 1 {
		t.Fatalf("got %d videos, want 1", len(videos))
	}
	if !bytes.Equal(plainVideos[0], mp4Data) || videos[0].VideoSize <= float64(len(mp4Data)) {
		t.Fatalf("sent video mismatch: meta=%+v plainLen=%d", videos[0], len(plainVideos[0]))
	}
	if f.uploadReq[1]["media_type"] != float64(2) {
		t.Fatalf("MP4 media_type = %v, want 2 (VIDEO)", f.uploadReq[1]["media_type"])
	}
	if got := bot.quotes.lookup(quoteCacheID(owner, "srv-vid-102")); !strings.Contains(got, "video.mp4") {
		t.Fatalf("quote index for sent video = %q, want video summary", got)
	}
	if texts := f.texts(); len(texts) != 0 {
		t.Fatalf("unexpected text messages: %+v", texts)
	}
}

func TestSendFileResumesCachedUploadOnRetry(t *testing.T) {
	bot, f, _, _, _ := newMemSendBot(t, langZhHans)
	countWaits(t)
	ctx := context.Background()

	// All 3 sendmessage attempts fail transiently with 500 after CDN upload succeeds once.
	f.answer("/ilink/bot/sendmessage",
		fakeAnswer{status: http.StatusInternalServerError},
		fakeAnswer{status: http.StatusInternalServerError},
		fakeAnswer{status: http.StatusInternalServerError},
	)
	payload := []byte("report-pdf-content")
	p := wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "answer:retry#file-1",
		Kind:         wire.ChannelSendKindAnswer,
		Files:        []wire.ChannelBlob{testFileBlob("report.pdf", "application/pdf", payload)},
	}
	_, err := bot.Send(ctx, p)
	var sf sendFailed
	if !errors.As(err, &sf) {
		t.Fatalf("first Send err = %v, want sendFailed", err)
	}
	before := currentTally(f)
	if before.uploadURLs != 1 || before.cdn != 1 || before.sends != 3 {
		t.Fatalf("first Send calls = %+v, want 1 upload and 3 sendmessage attempts", before)
	}

	// Hub retries the same ref: should reuse cached CDN upload and only call sendmessage once.
	if _, err := bot.Send(ctx, p); err != nil {
		t.Fatalf("retry Send: %v", err)
	}
	if delta := currentTally(f).minus(before); delta != (tally{sends: 1}) {
		t.Fatalf("retry Send calls = %+v, want only 1 sendmessage without re-upload", delta)
	}
	files, plain := f.sentFiles(t)
	if len(files) != 1 || files[0].FileName != "report.pdf" || !bytes.Equal(plain[0], payload) {
		t.Fatalf("resumed file mismatch: %+v", files)
	}
	// All 4 sendmessage attempts share the exact same idempotent client_id.
	f.mu.Lock()
	ids := slices.Clone(f.clientIDs)
	f.mu.Unlock()
	if len(ids) != 4 || ids[0] != ids[3] {
		t.Fatalf("client_ids = %v, want identical idempotent client_id across retries", ids)
	}
}

func TestSendFileSkipsPermanentFailuresAndSendsLocalizedNotice(t *testing.T) {
	cases := []struct {
		lang     string
		wantText string
	}{
		{lang: langEn, wantText: "Couldn't send file(s): refused.pdf, broken.bin."},
		{lang: langZhHans, wantText: "以下文件没发出去：refused.pdf, broken.bin。"},
		{lang: langJa, wantText: "次のファイルを送れませんでした：refused.pdf, broken.bin。"},
	}
	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			bot, f, _, _, _ := newMemSendBot(t, tc.lang)
			ctx := context.Background()
			// File 1 CDN returns permanent 400; File 2 is invalid base64; File 3 succeeds.
			f.answer("/c2c/upload", fakeAnswer{status: http.StatusBadRequest})
			p := wire.ChannelSendParams{
				Contribution: ID,
				Ref:          "answer:skip:" + tc.lang,
				Kind:         wire.ChannelSendKindAnswer,
				Files: []wire.ChannelBlob{
					testFileBlob("refused.pdf", "application/pdf", []byte("pdf-data")),
					{Name: "broken.bin", Mime: "application/octet-stream", Data: "!!!not-base64!!!"},
					testFileBlob("good.mp3", "audio/mpeg", []byte("mp3-ok")),
				},
			}
			if _, err := bot.Send(ctx, p); err != nil {
				t.Fatalf("Send: %v", err)
			}
			files, plain := f.sentFiles(t)
			if len(files) != 1 || files[0].FileName != "good.mp3" || !bytes.Equal(plain[0], []byte("mp3-ok")) {
				t.Fatalf("sent files = %+v, want only good.mp3", files)
			}
			texts := f.texts()
			if len(texts) != 1 || texts[0].Text != tc.wantText {
				t.Fatalf("texts = %+v, want %q", texts, tc.wantText)
			}
			bot.mu.Lock()
			_, kept := bot.progress[p.Ref]
			bot.mu.Unlock()
			if kept {
				t.Fatal("progress was not cleared after send completed")
			}
		})
	}
}

func TestSendFileContextRejectionStopsAndResumesAfterFreshContext(t *testing.T) {
	bot, f, hub, creds, c := newMemSendBot(t, langEn)
	ctx := context.Background()

	f.answer("/ilink/bot/sendmessage", fakeAnswer{body: map[string]any{"ret": -2, "errmsg": "prepare failed"}})
	p := wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "answer:file-ctx#file-1",
		Kind:         wire.ChannelSendKindAnswer,
		Files:        []wire.ChannelBlob{testFileBlob("song.mp3", "audio/mpeg", []byte("audio-bytes"))},
	}
	_, err := bot.Send(ctx, p)
	var sf sendFailed
	if !errors.As(err, &sf) || err.Error() != tLocale(langEn, "chat.send_context") {
		t.Fatalf("Send err = %v, want chat.send_context", err)
	}
	if texts := f.texts(); len(texts) != 0 {
		t.Fatalf("context-rejected file must not be marked skipped: %+v", texts)
	}
	first := currentTally(f)

	// Fresh owner message refreshes context token.
	bot.handle(ctx, c, creds, ilink.Message{ID: "msg-fresh", SvrID: "99", From: owner, ContextToken: "ctx-fresh", Text: "ping"})
	if len(hub.got()) != 1 {
		t.Fatalf("expected fresh owner message to reach hub")
	}

	if _, err := bot.Send(ctx, p); err != nil {
		t.Fatalf("resumed Send: %v", err)
	}
	if delta := currentTally(f).minus(first); delta != (tally{sends: 1}) {
		t.Fatalf("resumed calls = %+v, want only 1 sendmessage reusing uploaded file", delta)
	}
	files, _ := f.sentFiles(t)
	if len(files) != 1 || files[0].Context != "ctx-fresh" || files[0].FileName != "song.mp3" {
		t.Fatalf("resumed file = %+v, want ctx-fresh and song.mp3", files)
	}

	// Inline context refresh: if a newer context token arrives before SendFile returns -2,
	// sendFileMsg retries immediately with the fresh context without failing the send.
	bot.mu.Lock()
	bot.st.Context = "ctx-newer"
	bot.mu.Unlock()
	f.answer("/ilink/bot/sendmessage", fakeAnswer{
		body: map[string]any{"ret": -2, "errmsg": "prepare failed"},
		before: func(context.Context, map[string]any) {
			bot.mu.Lock()
			bot.st.Context = "ctx-inline-refreshed"
			bot.mu.Unlock()
		},
	})
	p2 := wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "answer:file-inline-ctx#file-1",
		Kind:         wire.ChannelSendKindAnswer,
		Files:        []wire.ChannelBlob{testFileBlob("inline.mp3", "audio/mpeg", []byte("inline-audio"))},
	}
	if _, err := bot.Send(ctx, p2); err != nil {
		t.Fatalf("inline context refresh Send: %v", err)
	}
	files, _ = f.sentFiles(t)
	if len(files) != 2 || files[1].Context != "ctx-inline-refreshed" || files[1].FileName != "inline.mp3" {
		t.Fatalf("inline refreshed file = %+v, want ctx-inline-refreshed", files)
	}
}

func TestSendFileReboundFencingAndSendKeyDigest(t *testing.T) {
	bot, f, _, _, _ := newMemSendBot(t, langEn)
	ctx := context.Background()

	oldGen := bot.sendGeneration()
	// Simulate rebind incrementing sendGen before sendIn runs.
	bot.mu.Lock()
	bot.forgetSendsLocked()
	bot.mu.Unlock()

	p := wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "answer:rebound#file-1",
		Kind:         wire.ChannelSendKindAnswer,
		Files:        []wire.ChannelBlob{testFileBlob("a.pdf", "application/pdf", []byte("123"))},
	}
	if _, err := bot.sendIn(ctx, oldGen, p); !errors.Is(err, errRebound) {
		t.Fatalf("stale generation sendIn err = %v, want errRebound", err)
	}
	if got := currentTally(f); got != (tally{}) {
		t.Fatalf("rebound send must not perform any network calls: %+v", got)
	}

	// Verify sendKey / messageSum distinguish file name, mime, and data.
	base := wire.ChannelSendParams{Ref: "r", Files: []wire.ChannelBlob{testFileBlob("a.mp3", "audio/mpeg", []byte("abc"))}}
	diffName := wire.ChannelSendParams{Ref: "r", Files: []wire.ChannelBlob{testFileBlob("b.mp3", "audio/mpeg", []byte("abc"))}}
	diffMime := wire.ChannelSendParams{Ref: "r", Files: []wire.ChannelBlob{testFileBlob("a.mp3", "video/mp4", []byte("abc"))}}
	diffData := wire.ChannelSendParams{Ref: "r", Files: []wire.ChannelBlob{testFileBlob("a.mp3", "audio/mpeg", []byte("xyz"))}}
	if sendKey(1, base) == sendKey(1, diffName) ||
		sendKey(1, base) == sendKey(1, diffMime) ||
		sendKey(1, base) == sendKey(1, diffData) {
		t.Fatal("sendKey did not distinguish file name, mime, or payload")
	}
}

func tLocale(lang, key string) string { return t(lang, key) }
