package tgbot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type recordedTelegramUpload struct {
	method          string
	field           string
	chatID          string
	replyParameters string
	filename        string
	contentType     string
	data            []byte
}

type memTelegramTransport struct {
	t           *testing.T
	token       string
	mu          sync.Mutex
	sentText    []map[string]any
	uploads     []recordedTelegramUpload
	failNextDoc bool
	nextID      int
}

func newMemTelegramTransport(t *testing.T, token string) *memTelegramTransport {
	t.Helper()
	return &memTelegramTransport{t: t, token: token, nextID: 900}
}

func (m *memTelegramTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	prefix := "/bot" + m.token + "/"
	rec := httptest.NewRecorder()
	if !strings.HasPrefix(r.URL.Path, prefix) {
		rec.WriteHeader(http.StatusUnauthorized)
		_, _ = rec.WriteString(`{"ok":false,"error_code":401,"description":"Unauthorized"}`)
		return rec.Result(), nil
	}
	method := strings.TrimPrefix(r.URL.Path, prefix)
	switch method {
	case "sendMessage":
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			m.t.Errorf("decode sendMessage: %v", err)
		}
		m.mu.Lock()
		m.sentText = append(m.sentText, body)
		m.nextID++
		id := m.nextID
		m.mu.Unlock()
		resp, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"message_id": id}})
		_, _ = rec.Write(resp)
	case "sendDocument", "sendVideo", "sendPhoto":
		field := map[string]string{
			"sendDocument": "document",
			"sendVideo":    "video",
			"sendPhoto":    "photo",
		}[method]
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			rec.WriteHeader(http.StatusBadRequest)
			_, _ = rec.WriteString(`{"ok":false,"error_code":400,"description":"bad multipart"}`)
			return rec.Result(), nil
		}
		f, hdr, err := r.FormFile(field)
		if err != nil {
			rec.WriteHeader(http.StatusBadRequest)
			_, _ = rec.WriteString(`{"ok":false,"error_code":400,"description":"missing field"}`)
			return rec.Result(), nil
		}
		data, _ := io.ReadAll(f)
		_ = f.Close()

		m.mu.Lock()
		if method == "sendDocument" && m.failNextDoc {
			m.failNextDoc = false
			m.mu.Unlock()
			rec.WriteHeader(http.StatusBadRequest)
			_, _ = rec.WriteString(`{"ok":false,"error_code":400,"description":"Bad Request: file rejected"}`)
			return rec.Result(), nil
		}
		m.uploads = append(m.uploads, recordedTelegramUpload{
			method:          method,
			field:           field,
			chatID:          r.FormValue("chat_id"),
			replyParameters: r.FormValue("reply_parameters"),
			filename:        hdr.Filename,
			contentType:     hdr.Header.Get("Content-Type"),
			data:            data,
		})
		m.nextID++
		id := m.nextID
		m.mu.Unlock()
		resp, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"message_id": id}})
		_, _ = rec.Write(resp)
	default:
		m.t.Errorf("unexpected Telegram method %q", method)
		rec.WriteHeader(http.StatusNotFound)
	}
	return rec.Result(), nil
}

func newMemTelegramBot(t *testing.T, lang string) (*Bot, *memTelegramTransport) {
	t.Helper()
	const tok = "123456:ABCDEF-test-token"
	tr := newMemTelegramTransport(t, tok)
	bot := New(Options{
		Hub:     &fakeHub{},
		Lang:    lang,
		BaseURL: DefaultBaseURL,
		NewClient: func(token, proxy string) (*Client, error) {
			c, err := NewClient(DefaultBaseURL, token, proxy)
			if err != nil {
				return nil, err
			}
			c.http.Transport = tr
			return c, nil
		},
	}, &memSecrets{})
	bot.mu.Lock()
	bot.loaded = true
	bot.st.Creds = &credentials{
		Token:       tok,
		BotID:       999,
		BotUsername: "persona_test_bot",
		OwnerID:     42,
		ChatID:      4200,
	}
	bot.mu.Unlock()
	return bot, tr
}

func tgFileBlob(name, mime string, raw []byte) wire.ChannelBlob {
	return wire.ChannelBlob{
		Name: name,
		Mime: mime,
		Data: base64.StdEncoding.EncodeToString(raw),
	}
}

func TestSendFilesDocumentAndVideoAndEmptyTextFrame(t *testing.T) {
	bot, tr := newMemTelegramBot(t, "en")
	ctx := context.Background()

	mp3 := []byte("ID3\x03sample-mp3-payload")
	mp4 := []byte("\x00\x00\x00\x18ftypmp42sample-video-payload")

	// Empty-text file-only frame (Core per-file ref#file-N framing).
	res, err := bot.Send(ctx, wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "answer:1#file-1",
		ReplyTo:      "77",
		Kind:         wire.ChannelSendKindAnswer,
		Files:        []wire.ChannelBlob{tgFileBlob("../dir/song \"1\".mp3", "audio/mpeg", mp3)},
	})
	if err != nil {
		t.Fatalf("Send MP3: %v", err)
	}
	if res.MessageID == "" {
		t.Fatal("expected non-empty MessageID for sent document")
	}

	// Video frame with blank name falls back to video.mp4 and routes to sendVideo.
	res2, err := bot.Send(ctx, wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "answer:1#file-2",
		Kind:         wire.ChannelSendKindAnswer,
		Files:        []wire.ChannelBlob{tgFileBlob("   ", "video/mp4", mp4)},
	})
	if err != nil {
		t.Fatalf("Send MP4: %v", err)
	}
	if res2.MessageID == "" || res2.MessageID == res.MessageID {
		t.Fatalf("unexpected MessageIDs: %q, %q", res.MessageID, res2.MessageID)
	}

	if len(tr.sentText) != 0 {
		t.Fatalf("expected no text messages for file-only frames, got %+v", tr.sentText)
	}
	if len(tr.uploads) != 2 {
		t.Fatalf("got %d uploads, want 2", len(tr.uploads))
	}

	doc := tr.uploads[0]
	if doc.method != "sendDocument" || doc.field != "document" || doc.chatID != "4200" ||
		doc.filename != "song _1_.mp3" || doc.contentType != "audio/mpeg" || !bytes.Equal(doc.data, mp3) ||
		!strings.Contains(doc.replyParameters, `"message_id":77`) {
		t.Fatalf("unexpected document upload: %+v", doc)
	}

	vid := tr.uploads[1]
	if vid.method != "sendVideo" || vid.field != "video" || vid.chatID != "4200" ||
		vid.filename != "video.mp4" || vid.contentType != "video/mp4" || !bytes.Equal(vid.data, mp4) ||
		vid.replyParameters != "" {
		t.Fatalf("unexpected video upload: %+v", vid)
	}
}

func TestSendFilesFailureNoticeTrilingual(t *testing.T) {
	cases := []struct {
		lang     string
		wantText string
	}{
		{lang: "en", wantText: "Couldn't send 2 file(s)."},
		{lang: "zh-Hans", wantText: "有 2 个文件没发出去。"},
		{lang: "ja", wantText: "2 件のファイルを送信できませんでした。"},
	}
	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			bot, tr := newMemTelegramBot(t, tc.lang)
			tr.failNextDoc = true
			ctx := context.Background()

			_, err := bot.Send(ctx, wire.ChannelSendParams{
				Contribution: ID,
				Ref:          "answer:fail:" + tc.lang,
				Kind:         wire.ChannelSendKindAnswer,
				Files: []wire.ChannelBlob{
					tgFileBlob("rejected.pdf", "application/pdf", []byte("pdf-bytes")),
					{Name: "bad.bin", Mime: "application/octet-stream", Data: "%%%bad-base64%%%"},
					tgFileBlob("ok.txt", "text/plain", []byte("hello")),
				},
			})
			if err != nil {
				t.Fatalf("Send: %v", err)
			}
			if len(tr.uploads) != 1 || tr.uploads[0].filename != "ok.txt" {
				t.Fatalf("uploads = %+v, want only ok.txt", tr.uploads)
			}
			if len(tr.sentText) != 1 || tr.sentText[0]["text"] != tc.wantText {
				t.Fatalf("sentText = %+v, want %q", tr.sentText, tc.wantText)
			}
		})
	}
}

func TestSendKeyIncludesFilesAndDeduplicates(t *testing.T) {
	base := wire.ChannelSendParams{
		Ref:   "answer:dedup#file-1",
		Files: []wire.ChannelBlob{tgFileBlob("a.mp3", "audio/mpeg", []byte("123"))},
	}
	diffName := wire.ChannelSendParams{
		Ref:   "answer:dedup#file-1",
		Files: []wire.ChannelBlob{tgFileBlob("b.mp3", "audio/mpeg", []byte("123"))},
	}
	diffMime := wire.ChannelSendParams{
		Ref:   "answer:dedup#file-1",
		Files: []wire.ChannelBlob{tgFileBlob("a.mp3", "video/mp4", []byte("123"))},
	}
	diffData := wire.ChannelSendParams{
		Ref:   "answer:dedup#file-1",
		Files: []wire.ChannelBlob{tgFileBlob("a.mp3", "audio/mpeg", []byte("456"))},
	}
	if sendKey(0, base) == sendKey(0, diffName) ||
		sendKey(0, base) == sendKey(0, diffMime) ||
		sendKey(0, base) == sendKey(0, diffData) {
		t.Fatal("sendKey did not distinguish file name, mime, or data")
	}

	// Verify sentRefs deduplicates an identical file-only frame and sends a different file frame.
	var sr sentRefs
	calls := 0
	fn := func() (wire.ChannelSendResult, error) {
		calls++
		return wire.ChannelSendResult{MessageID: "901"}, nil
	}
	res1, err := sr.do(context.Background(), base.Ref, sendKey(0, base), fn)
	if err != nil || res1.MessageID != "901" || calls != 1 {
		t.Fatalf("first do = (%+v, %v) calls=%d", res1, err, calls)
	}
	res2, err := sr.do(context.Background(), base.Ref, sendKey(0, base), fn)
	if err != nil || res2.MessageID != "901" || calls != 1 {
		t.Fatalf("duplicate do = (%+v, %v) calls=%d, want deduped", res2, err, calls)
	}
	if _, err := sr.do(context.Background(), base.Ref, sendKey(0, diffData), fn); err != nil || calls != 2 {
		t.Fatalf("different file payload should not dedupe: err=%v calls=%d", err, calls)
	}
}

func TestSendFilesRespectsReboundAndCancellation(t *testing.T) {
	bot, tr := newMemTelegramBot(t, "en")
	staleGen := bot.sendGeneration()
	bot.mu.Lock()
	bot.sendGen++
	bot.mu.Unlock()

	p := wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "answer:rebound#file-1",
		Files:        []wire.ChannelBlob{tgFileBlob("a.pdf", "application/pdf", []byte("abc"))},
	}
	if _, err := bot.sendIn(context.Background(), staleGen, p); !errors.Is(err, errRebound) {
		t.Fatalf("stale generation sendIn err = %v, want errRebound", err)
	}
	if len(tr.uploads) != 0 {
		t.Fatalf("rebound send uploaded %d files, want 0", len(tr.uploads))
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := bot.sendIn(canceled, bot.sendGeneration(), p); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled sendIn err = %v, want context.Canceled", err)
	}
	if len(tr.sentText) != 0 {
		t.Fatalf("canceled send emitted failure notice: %+v", tr.sentText)
	}
}
