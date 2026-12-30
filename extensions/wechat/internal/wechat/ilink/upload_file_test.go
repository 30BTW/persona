package ilink

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// memUploadTransport mocks iLink and WeChat CDN in-process without opening local sockets, so file and video upload
// tests remain fast and deterministic in loopback-restricted sandboxes.
type memUploadTransport struct {
	t         *testing.T
	mu        sync.Mutex
	uploadURL func(r *http.Request, body map[string]any, w *httptest.ResponseRecorder) bool
	cdn       func(r *http.Request, body []byte, w *httptest.ResponseRecorder) bool
	send      func(r *http.Request, body map[string]any, w *httptest.ResponseRecorder) bool
	hosts     []string
	uploadReq []map[string]any
	uploadAut []string
	cdnReqs   []cdnRequest
	sends     []map[string]any
}

func newMemUploadTransport(t *testing.T) *memUploadTransport {
	t.Helper()
	return &memUploadTransport{t: t}
}

func (m *memUploadTransport) client(token, base string) *Client {
	c, err := New(Options{
		BaseURL: base,
		Token:   token,
		Agent:   "Persona/1",
		HTTP:    &http.Client{Transport: m},
	})
	if err != nil {
		m.t.Fatal(err)
	}
	return c
}

func (m *memUploadTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	var raw []byte
	if r.Body != nil {
		var err error
		raw, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		_ = r.Body.Close()
	}
	var jsonBody map[string]any
	if len(raw) > 0 && r.Header.Get("Content-Type") == "application/json" {
		if err := json.Unmarshal(raw, &jsonBody); err != nil {
			m.t.Errorf("request %s body is not JSON: %v", r.URL.Path, err)
		}
	}

	m.mu.Lock()
	m.hosts = append(m.hosts, r.URL.Host)
	uploadFn, cdnFn, sendFn := m.uploadURL, m.cdn, m.send
	switch r.URL.Path {
	case "/ilink/bot/getuploadurl":
		m.uploadReq = append(m.uploadReq, jsonBody)
		m.uploadAut = append(m.uploadAut, r.Header.Get("Authorization"))
	case "/c2c/upload":
		m.cdnReqs = append(m.cdnReqs, cdnRequest{
			host:        r.URL.Host,
			path:        r.URL.Path,
			query:       r.URL.RawQuery,
			auth:        r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"),
			body:        raw,
		})
	case "/ilink/bot/sendmessage":
		m.sends = append(m.sends, jsonBody)
	}
	m.mu.Unlock()

	rec := httptest.NewRecorder()
	switch r.URL.Path {
	case "/ilink/bot/getuploadurl":
		if uploadFn == nil || !uploadFn(r, jsonBody, rec) {
			writeJSON(rec, map[string]any{"ret": 0, "upload_param": "UP-FILE"})
		}
	case "/c2c/upload":
		if cdnFn == nil || !cdnFn(r, raw, rec) {
			rec.Header().Set("x-encrypted-param", "DL-FILE")
			rec.WriteHeader(http.StatusOK)
		}
	case "/ilink/bot/sendmessage":
		if sendFn == nil || !sendFn(r, jsonBody, rec) {
			writeJSON(rec, map[string]any{"ret": 0, "message_id": "9007199254740993"})
		}
	default:
		m.t.Errorf("unexpected path %s", r.URL.String())
		rec.WriteHeader(http.StatusNotFound)
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	return rec.Result(), nil
}

// syntheticMP3 builds an MP3-shaped payload (ID3v2 header + MPEG frame sync bytes) of the requested size.
func syntheticMP3(size int) []byte {
	buf := make([]byte, size)
	header := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0, 0xff, 0xfb, 0x90, 0x64}
	copy(buf, header)
	for i := len(header); i < len(buf); i++ {
		buf[i] = byte((i*31 + 17) & 0xff)
	}
	return buf
}

func TestUploadFileAndSendFileMP3(t *testing.T) {
	// Exercise both a realistic ~5.1 MB MP3 size (non-multiple of 16) and an exact AES block multiple.
	cases := []struct {
		name     string
		fileName string
		size     int
	}{
		{name: "5.1MB MP3 non-block-aligned", fileName: "sample-track - demo.mp3", size: 5_347_737},
		{name: "exact 16-byte multiple with UTF-8 filename", fileName: "测试音频 - 样例.mp3", size: 4096},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := newMemUploadTransport(t)
			c := tr.client("BOT-TOKEN-SECRET", "")
			ctx := context.Background()
			payload := syntheticMP3(tc.size)

			up, err := c.UploadFile(ctx, "owner@im.wechat", payload)
			if err != nil {
				t.Fatalf("UploadFile: %v", err)
			}
			if len(tr.uploadReq) != 1 || len(tr.cdnReqs) != 1 {
				t.Fatalf("got %d getuploadurl, %d CDN requests; want 1 each", len(tr.uploadReq), len(tr.cdnReqs))
			}

			req, cdn := tr.uploadReq[0], tr.cdnReqs[0]
			sum := md5.Sum(payload)
			wantCipherSize := ((len(payload) / aes.BlockSize) + 1) * aes.BlockSize
			if req["media_type"] != float64(mediaFile) ||
				req["to_user_id"] != "owner@im.wechat" ||
				req["rawsize"] != float64(len(payload)) ||
				req["rawfilemd5"] != hex.EncodeToString(sum[:]) ||
				req["filesize"] != float64(wantCipherSize) ||
				req["no_need_thumb"] != true {
				t.Fatalf("unexpected getuploadurl payload: %v", req)
			}
			if tr.uploadAut[0] != "Bearer BOT-TOKEN-SECRET" {
				t.Fatalf("getuploadurl Authorization = %q", tr.uploadAut[0])
			}
			if cdn.host != "novac2c.cdn.weixin.qq.com" ||
				cdn.query != "encrypted_query_param=UP-FILE&filekey="+req["filekey"].(string) ||
				cdn.contentType != "application/octet-stream" {
				t.Fatalf("unexpected CDN upload request: host=%q query=%q ct=%q", cdn.host, cdn.query, cdn.contentType)
			}
			if cdn.auth != "" {
				t.Fatalf("bot token leaked to CDN: %q", cdn.auth)
			}
			if len(cdn.body) != wantCipherSize {
				t.Fatalf("CDN body len = %d, want %d", len(cdn.body), wantCipherSize)
			}

			keyHex, _ := req["aeskey"].(string)
			key, err := hex.DecodeString(keyHex)
			if err != nil || len(key) != 16 {
				t.Fatalf("invalid aeskey %q: %v", keyHex, err)
			}
			plain, err := DecryptECB(cdn.body, key)
			if err != nil || !bytes.Equal(plain, payload) {
				t.Fatalf("decrypted CDN payload mismatch: err=%v len=%d want=%d", err, len(plain), len(payload))
			}
			if up != (Uploaded{Query: "DL-FILE", KeyHex: keyHex, RawSize: len(payload), CipherSize: wantCipherSize}) {
				t.Fatalf("uploaded = %+v", up)
			}

			msgID, err := c.SendFile(ctx, "owner@im.wechat", "CTX-TOKEN", "probe-client-1", tc.fileName, up)
			if err != nil || msgID != "9007199254740993" {
				t.Fatalf("SendFile = (%q, %v)", msgID, err)
			}
			msg := tr.sends[0]["msg"].(map[string]any)
			item := msg["item_list"].([]any)[0].(map[string]any)
			fileItem := item["file_item"].(map[string]any)
			media := fileItem["media"].(map[string]any)
			wantKeyB64 := base64.StdEncoding.EncodeToString([]byte(up.KeyHex))
			if msg["from_user_id"] != "" ||
				msg["to_user_id"] != "owner@im.wechat" ||
				msg["client_id"] != "probe-client-1" ||
				msg["message_type"] != float64(typeBot) ||
				msg["message_state"] != float64(stateFinish) ||
				msg["context_token"] != "CTX-TOKEN" ||
				item["type"] != float64(itemFile) ||
				media["encrypt_query_param"] != "DL-FILE" ||
				media["aes_key"] != wantKeyB64 ||
				media["encrypt_type"] != float64(1) ||
				fileItem["file_name"] != tc.fileName ||
				fileItem["len"] != strconv.Itoa(len(payload)) {
				t.Fatalf("unexpected file sendmessage payload: %v", msg)
			}
			if _, hasMD5 := fileItem["md5"]; hasMD5 {
				t.Fatalf("file_item unexpectedly carried md5: %v", fileItem)
			}

			// Verify mediaKey decodes the exact wire aes_key encoding back to the AES-128 key.
			decodedKey, err := mediaKey(Media{Kind: MediaFile, KeyB64: media["aes_key"].(string)})
			if err != nil || !bytes.Equal(decodedKey, key) {
				t.Fatalf("mediaKey roundtrip failed: err=%v", err)
			}
		})
	}
}

func TestUploadVideoAndSendVideo(t *testing.T) {
	tr := newMemUploadTransport(t)
	full := "https://upload.wechat.com/c2c/upload?encrypted_query_param=VID-FULL&filekey=VK"
	tr.uploadURL = func(_ *http.Request, _ map[string]any, w *httptest.ResponseRecorder) bool {
		writeJSON(w, map[string]any{"ret": 0, "upload_full_url": " " + full + " ", "upload_param": "IGNORED"})
		return true
	}
	c := tr.client("BOT-TOKEN", "https://ilinkai.wechat.com/")
	video := bytes.Repeat([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p'}, 1024)

	up, err := c.UploadVideo(context.Background(), "owner@im.wechat", video)
	if err != nil {
		t.Fatalf("UploadVideo: %v", err)
	}
	if tr.uploadReq[0]["media_type"] != float64(mediaVideo) {
		t.Fatalf("media_type = %v, want %d", tr.uploadReq[0]["media_type"], mediaVideo)
	}
	if len(tr.cdnReqs) != 1 || tr.cdnReqs[0].host != "upload.wechat.com" || tr.cdnReqs[0].query != "encrypted_query_param=VID-FULL&filekey=VK" {
		t.Fatalf("CDN request = %+v", tr.cdnReqs)
	}

	msgID, err := c.SendVideo(context.Background(), "owner@im.wechat", "CTX", "vid-1", up)
	if err != nil || msgID != "9007199254740993" {
		t.Fatalf("SendVideo = (%q, %v)", msgID, err)
	}
	msg := tr.sends[0]["msg"].(map[string]any)
	item := msg["item_list"].([]any)[0].(map[string]any)
	vidItem := item["video_item"].(map[string]any)
	media := vidItem["media"].(map[string]any)
	if item["type"] != float64(itemVideo) ||
		media["encrypt_query_param"] != "DL-FILE" ||
		media["aes_key"] != base64.StdEncoding.EncodeToString([]byte(up.KeyHex)) ||
		media["encrypt_type"] != float64(1) ||
		vidItem["video_size"] != float64(up.CipherSize) {
		t.Fatalf("unexpected video sendmessage payload: %v", msg)
	}
}

func TestUploadFileAndVideoValidationAndLimits(t *testing.T) {
	tr := newMemUploadTransport(t)
	c := tr.client("BOT-TOKEN", "")
	ctx := context.Background()

	if _, err := c.UploadFile(ctx, "", []byte("abc")); CodeOf(err) != CodeProtocol || Retryable(err) {
		t.Errorf("empty peer: %v", err)
	}
	if _, err := c.UploadFile(ctx, "owner@im", nil); CodeOf(err) != CodeProtocol || Retryable(err) {
		t.Errorf("empty file: %v", err)
	}
	oversize := make([]byte, MaxFile+1)
	if _, err := c.UploadFile(ctx, "owner@im", oversize); CodeOf(err) != CodeProtocol || Retryable(err) {
		t.Errorf("oversize file: %v", err)
	}
	if _, err := c.UploadVideo(ctx, "owner@im", oversize); CodeOf(err) != CodeProtocol || Retryable(err) {
		t.Errorf("oversize video: %v", err)
	}

	validUp := Uploaded{Query: "DL", KeyHex: "00112233445566778899aabbccddeeff", RawSize: 12, CipherSize: 16}
	if _, err := c.SendFile(ctx, "owner@im", "CT", "cid", "   ", validUp); CodeOf(err) != CodeProtocol || Retryable(err) {
		t.Errorf("blank filename: %v", err)
	}
	if _, err := c.SendFile(ctx, "owner@im", "CT", "cid", "bad\nname.mp3", validUp); CodeOf(err) != CodeProtocol || Retryable(err) {
		t.Errorf("control char filename: %v", err)
	}
	if _, err := c.SendFile(ctx, "owner@im", "CT", "cid", "ok.mp3", Uploaded{Query: "DL", KeyHex: validUp.KeyHex, RawSize: 0, CipherSize: 16}); CodeOf(err) != CodeProtocol || Retryable(err) {
		t.Errorf("zero RawSize: %v", err)
	}
	if _, err := c.SendVideo(ctx, "owner@im", "CT", "cid", Uploaded{Query: "DL", KeyHex: validUp.KeyHex, RawSize: 12, CipherSize: 0}); CodeOf(err) != CodeProtocol || Retryable(err) {
		t.Errorf("zero CipherSize: %v", err)
	}
	if len(tr.uploadReq) != 0 || len(tr.cdnReqs) != 0 || len(tr.sends) != 0 {
		t.Fatalf("validation failures should not perform HTTP calls: uploads=%d cdn=%d sends=%d", len(tr.uploadReq), len(tr.cdnReqs), len(tr.sends))
	}
}

func TestUploadFileAndSendFileFailureModesAndRedaction(t *testing.T) {
	statusCDN := func(code int) func(*http.Request, []byte, *httptest.ResponseRecorder) bool {
		return func(_ *http.Request, _ []byte, w *httptest.ResponseRecorder) bool {
			w.WriteHeader(code)
			return true
		}
	}
	jsonURL := func(v map[string]any) func(*http.Request, map[string]any, *httptest.ResponseRecorder) bool {
		return func(_ *http.Request, _ map[string]any, w *httptest.ResponseRecorder) bool {
			writeJSON(w, v)
			return true
		}
	}

	cases := []struct {
		name      string
		uploadURL func(*http.Request, map[string]any, *httptest.ResponseRecorder) bool
		cdn       func(*http.Request, []byte, *httptest.ResponseRecorder) bool
		wantCode  Code
		wantRetry bool
		wantCDN   int
	}{
		{name: "getuploadurl ret -1", uploadURL: jsonURL(map[string]any{"ret": -1}), wantCode: CodeProtocol, wantRetry: false, wantCDN: 0},
		{name: "getuploadurl empty url", uploadURL: jsonURL(map[string]any{"ret": 0}), wantCode: CodeBadResponse, wantRetry: true, wantCDN: 0},
		{name: "foreign upload_full_url rejected without leaking query", uploadURL: jsonURL(map[string]any{"ret": 0, "upload_full_url": "https://evil.example/upload?secret=TOPSECRET"}), wantCode: CodeProtocol, wantRetry: false, wantCDN: 0},
		{name: "CDN 400 non-retryable", cdn: statusCDN(http.StatusBadRequest), wantCode: CodeHTTP, wantRetry: false, wantCDN: 1},
		{name: "CDN 429 retryable", cdn: statusCDN(http.StatusTooManyRequests), wantCode: CodeHTTP, wantRetry: true, wantCDN: 1},
		{name: "CDN 502 retryable", cdn: statusCDN(http.StatusBadGateway), wantCode: CodeHTTP, wantRetry: true, wantCDN: 1},
		{name: "CDN missing x-encrypted-param retryable", cdn: statusCDN(http.StatusOK), wantCode: CodeBadResponse, wantRetry: true, wantCDN: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := newMemUploadTransport(t)
			tr.uploadURL, tr.cdn = tc.uploadURL, tc.cdn
			_, err := tr.client("SECRET-BOT-TOKEN", "").UploadFile(context.Background(), "owner@im", []byte("mp3-bytes"))
			if CodeOf(err) != tc.wantCode || Retryable(err) != tc.wantRetry {
				t.Fatalf("err=%v code=%q retry=%v; want code=%q retry=%v", err, CodeOf(err), Retryable(err), tc.wantCode, tc.wantRetry)
			}
			if len(tr.cdnReqs) != tc.wantCDN {
				t.Fatalf("cdn requests = %d, want %d", len(tr.cdnReqs), tc.wantCDN)
			}
			if strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), "SECRET-BOT-TOKEN") {
				t.Fatalf("sensitive value leaked in error: %q", err.Error())
			}
			if slices.Contains(tr.hosts, "evil.example") {
				t.Fatalf("foreign upload host was contacted: %v", tr.hosts)
			}
		})
	}

	// SendFile ret=-2 context rejection vs non-context refusal.
	tr := newMemUploadTransport(t)
	up := Uploaded{Query: "DL", KeyHex: "00112233445566778899aabbccddeeff", RawSize: 100, CipherSize: 112}
	tr.send = func(_ *http.Request, _ map[string]any, w *httptest.ResponseRecorder) bool {
		writeJSON(w, map[string]any{"ret": -2, "errmsg": "prepare failed"})
		return true
	}
	if _, err := tr.client("BT", "").SendFile(context.Background(), "owner@im", "CT", "cid", "song.mp3", up); !errors.Is(err, ErrSendContextRejected) || Retryable(err) {
		t.Fatalf("expected ErrSendContextRejected, got %v", err)
	}
	tr.send = func(_ *http.Request, _ map[string]any, w *httptest.ResponseRecorder) bool {
		writeJSON(w, map[string]any{"ret": -2, "errmsg": "freq limit"})
		return true
	}
	if _, err := tr.client("BT", "").SendFile(context.Background(), "owner@im", "CT", "cid", "song.mp3", up); errors.Is(err, ErrSendContextRejected) || CodeOf(err) != CodeProtocol || Retryable(err) {
		t.Fatalf("expected non-context protocol refusal, got %v", err)
	}

	// Context deadline and cancellation propagate as CodeTimeout / CodeAborted.
	for _, tc := range []struct {
		name     string
		makeCtx  func() (context.Context, context.CancelFunc)
		wantCode Code
	}{
		{
			name: "deadline exceeded",
			makeCtx: func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 20*time.Millisecond)
			},
			wantCode: CodeTimeout,
		},
		{
			name: "cancelled",
			makeCtx: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				time.AfterFunc(20*time.Millisecond, cancel)
				return ctx, cancel
			},
			wantCode: CodeAborted,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newMemUploadTransport(t)
			tr.cdn = func(r *http.Request, _ []byte, w *httptest.ResponseRecorder) bool {
				<-r.Context().Done()
				return true
			}
			ctx, cancel := tc.makeCtx()
			defer cancel()
			if _, err := tr.client("BT", "").UploadFile(ctx, "owner@im", []byte("mp3")); CodeOf(err) != tc.wantCode || !Retryable(err) {
				t.Fatalf("got err=%v code=%q retry=%v; want code=%q retry=true", err, CodeOf(err), Retryable(err), tc.wantCode)
			}
		})
	}
}
