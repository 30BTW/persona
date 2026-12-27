package ilink

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestDownloadHTTPStatusSanitizesReasonAndRetries429(t *testing.T) {
	key, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	key64 := base64.StdEncoding.EncodeToString(key)

	for _, tc := range []struct {
		name       string
		statusCode int
		statusLine string
		wantMsg    string
		wantRetry  bool
	}{
		{
			name:       "sanitizes status reason phrase",
			statusCode: http.StatusForbidden,
			statusLine: "403 Forbidden encrypted_query_param=SECRET_LEAK\r\ninjected",
			wantMsg:    "media download answered HTTP 403",
			wantRetry:  false,
		},
		{
			name:       "retries HTTP 429",
			statusCode: http.StatusTooManyRequests,
			statusLine: "429 Too Many Requests",
			wantMsg:    "media download answered HTTP 429",
			wantRetry:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New(Options{
				BaseURL: AuthOrigin,
				Token:   "BT",
				HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: tc.statusCode,
						Status:     tc.statusLine,
						Body:       io.NopCloser(strings.NewReader("error body")),
						Header:     make(http.Header),
						Request:    r,
					}, nil
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Download(context.Background(), Media{Kind: MediaFile, Query: "Q", KeyB64: key64})
			if err == nil {
				t.Fatal("expected HTTP error, got nil")
			}
			if CodeOf(err) != CodeHTTP || Retryable(err) != tc.wantRetry {
				t.Fatalf("code=%q retry=%v err=%v, want code=%q retry=%v", CodeOf(err), Retryable(err), err, CodeHTTP, tc.wantRetry)
			}
			if err.Error() != tc.wantMsg {
				t.Fatalf("err=%q, want %q", err.Error(), tc.wantMsg)
			}
			if strings.Contains(err.Error(), "SECRET_LEAK") || strings.ContainsAny(err.Error(), "\r\n") {
				t.Fatalf("status error leaked raw reason phrase: %q", err.Error())
			}
		})
	}
}

type blockingReadCloser struct {
	ctx context.Context
}

func (b *blockingReadCloser) Read(_ []byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *blockingReadCloser) Close() error { return nil }

func TestDownloadCancellationAndTimeoutClassification(t *testing.T) {
	key, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	key64 := base64.StdEncoding.EncodeToString(key)

	t.Run("cancelled request returns CodeAborted", func(t *testing.T) {
		c, err := New(Options{
			BaseURL: AuthOrigin,
			Token:   "BT",
			HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				<-r.Context().Done()
				return nil, r.Context().Err()
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = c.Download(ctx, Media{Kind: MediaFile, Query: "SECRET_QUERY", KeyB64: key64})
		if CodeOf(err) != CodeAborted || ErrorType(err) != string(CodeAborted) {
			t.Fatalf("cancelled Download: code=%q type=%q err=%v, want %q", CodeOf(err), ErrorType(err), err, CodeAborted)
		}
		if strings.Contains(err.Error(), "SECRET_QUERY") {
			t.Fatalf("error leaked query: %q", err.Error())
		}
	})

	t.Run("timed out request returns CodeTimeout", func(t *testing.T) {
		c, err := New(Options{
			BaseURL: AuthOrigin,
			Token:   "BT",
			HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				<-r.Context().Done()
				return nil, r.Context().Err()
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		_, err = c.Download(ctx, Media{Kind: MediaFile, Query: "SECRET_QUERY", KeyB64: key64})
		if CodeOf(err) != CodeTimeout || ErrorType(err) != string(CodeTimeout) {
			t.Fatalf("timed out Download: code=%q type=%q err=%v, want %q", CodeOf(err), ErrorType(err), err, CodeTimeout)
		}
	})

	t.Run("body read timeout returns CodeTimeout", func(t *testing.T) {
		c, err := New(Options{
			BaseURL: AuthOrigin,
			Token:   "BT",
			HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     "200 OK",
					Body:       &blockingReadCloser{ctx: r.Context()},
					Header:     make(http.Header),
					Request:    r,
				}, nil
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err = c.Download(ctx, Media{Kind: MediaFile, Query: "SECRET_QUERY", KeyB64: key64})
		if CodeOf(err) != CodeTimeout || ErrorType(err) != string(CodeTimeout) {
			t.Fatalf("body timeout Download: code=%q type=%q err=%v, want %q", CodeOf(err), ErrorType(err), err, CodeTimeout)
		}
	})
}

func TestCallNon2xxOversizedBodyPreservesHTTPStatusAndEdge524(t *testing.T) {
	oversized := bytes.Repeat([]byte("x"), maxResponse+1024)
	c, err := New(Options{
		BaseURL: "https://ilinkai.wechat.com/",
		Token:   "BT",
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: edgePollTimeoutStatus,
				Status:     "524 Origin Time-out",
				Body:       io.NopCloser(bytes.NewReader(oversized)),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	cur := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	step := 0
	c.now = func() time.Time {
		step++
		if step%2 == 0 {
			return cur.Add(30 * time.Second)
		}
		return cur
	}
	p, err := c.GetUpdates(context.Background(), "C-keep")
	if err != nil {
		t.Fatalf("sustained 524 with oversized error body should be empty poll, got %v (code=%q)", err, CodeOf(err))
	}
	if p.Cursor != "C-keep" || len(p.Messages) != 0 {
		t.Fatalf("unexpected poll result: %+v", p)
	}

	err = c.SendText(context.Background(), "owner@im", "CT", "cid", "hello")
	if CodeOf(err) != CodeHTTP || !Retryable(err) {
		t.Fatalf("non-2xx oversized body on SendText: code=%q retry=%v err=%v, want retryable CodeHTTP", CodeOf(err), Retryable(err), err)
	}
}

func TestPollQRRejectsBlankAndControlCharCredentials(t *testing.T) {
	cases := []struct {
		name string
		resp map[string]any
	}{
		{
			name: "whitespace token",
			resp: map[string]any{"status": "confirmed", "bot_token": "   ", "ilink_bot_id": "b1", "ilink_user_id": "u1", "baseurl": AuthOrigin},
		},
		{
			name: "token with CRLF",
			resp: map[string]any{"status": "confirmed", "bot_token": "tok\r\nX-Injected: 1", "ilink_bot_id": "b1", "ilink_user_id": "u1", "baseurl": AuthOrigin},
		},
		{
			name: "whitespace bot id",
			resp: map[string]any{"status": "confirmed", "bot_token": "tok", "ilink_bot_id": " \t ", "ilink_user_id": "u1", "baseurl": AuthOrigin},
		},
		{
			name: "whitespace user id",
			resp: map[string]any{"status": "confirmed", "bot_token": "tok", "ilink_bot_id": "b1", "ilink_user_id": "\n ", "baseurl": AuthOrigin},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
				writeJSON(w, tc.resp)
			})
			_, err := f.client("", "").PollQR(context.Background(), "QC", "", "", time.Second)
			if err == nil || CodeOf(err) != CodeBadResponse {
				t.Fatalf("PollQR(%s): err=%v (code=%q), want CodeBadResponse", tc.name, err, CodeOf(err))
			}
		})
	}
}

func TestGetUpdatesRejectsNonZeroOrInvalidErrcode(t *testing.T) {
	t.Run("non-zero errcode without ret does not succeed or wipe cursor", func(t *testing.T) {
		f := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			writeJSON(w, map[string]any{"errcode": -1, "get_updates_buf": ""})
		})
		_, err := f.client("BT", "").GetUpdates(context.Background(), "C-keep")
		if err == nil || CodeOf(err) != CodeProtocol || !Retryable(err) {
			t.Fatalf("errcode -1 without ret: err=%v (code=%q retry=%v), want retryable CodeProtocol", err, CodeOf(err), Retryable(err))
		}
	})

	t.Run("non-numeric errcode returns CodeBadResponse", func(t *testing.T) {
		f := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			writeJSON(w, map[string]any{"errcode": "bad"})
		})
		_, err := f.client("BT", "").GetUpdates(context.Background(), "C-keep")
		if err == nil || CodeOf(err) != CodeBadResponse {
			t.Fatalf("non-numeric errcode: err=%v (code=%q), want CodeBadResponse", err, CodeOf(err))
		}
	})

	t.Run("zero errcode succeeds", func(t *testing.T) {
		f := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			writeJSON(w, map[string]any{"ret": 0, "errcode": 0, "get_updates_buf": "C-next"})
		})
		p, err := f.client("BT", "").GetUpdates(context.Background(), "C-keep")
		if err != nil || p.Cursor != "C-next" {
			t.Fatalf("zero errcode: p=%+v err=%v", p, err)
		}
	})
}

func TestDecodeClampsNegativeFileSizeAndDownloadTrimsMediaURL(t *testing.T) {
	m := wireMessage{
		MessageID:    json.RawMessage(`42`),
		FromUserID:   "owner@im",
		ContextToken: "CT",
		Items: []wireItem{{
			Type: itemFile,
			FileItem: &struct {
				Media    *wireMedia `json:"media"`
				FileName string     `json:"file_name"`
				Len      string     `json:"len"`
			}{
				Media:    &wireMedia{EncryptQueryParam: "Q", AESKey: "k"},
				FileName: "a.bin",
				Len:      "-100",
			},
		}},
	}
	got, ok := decode(m)
	if !ok || len(got.Media) != 1 {
		t.Fatalf("decode failed: %+v %v", got, ok)
	}
	if got.Media[0].Size != 0 {
		t.Fatalf("negative file len was not clamped: got %d, want 0", got.Media[0].Size)
	}

	key, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	plain := []byte("hello trimmed media")
	enc, err := EncryptECB(plain, key)
	if err != nil {
		t.Fatal(err)
	}
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if r.URL.Path == "/c2c/download" && r.URL.Query().Get("encrypted_query_param") == "Q" {
			_, _ = w.Write(enc)
			return
		}
		http.NotFound(w, r)
	})
	data, err := f.client("BT", "").Download(context.Background(), Media{
		Kind:   MediaFile,
		URL:    "   ",
		Query:  " Q ",
		KeyB64: base64.StdEncoding.EncodeToString(key),
	})
	if err != nil || !bytes.Equal(data, plain) {
		t.Fatalf("Download with whitespace URL and padded Query: data=%q err=%v", data, err)
	}
	if _, err := f.client("BT", "").Download(context.Background(), Media{
		Kind:   MediaFile,
		URL:    "   ",
		Query:  "   ",
		KeyB64: base64.StdEncoding.EncodeToString(key),
	}); !errors.Is(err, err) || CodeOf(err) != CodeProtocol {
		t.Fatalf("Download with whitespace-only URL and Query: err=%v, want CodeProtocol", err)
	}
}
