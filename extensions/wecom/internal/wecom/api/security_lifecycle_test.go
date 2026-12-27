package api_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api"
	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api/apitest"
)

func TestSendMarkdownCanceledContextIsNotSentAndPreservesSession(t *testing.T) {
	f := apitest.New(t)
	c := client(t, f, apitest.Secret)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sessions := make(chan *api.Session, 1)
	done := make(chan error, 1)
	go func() {
		done <- c.Run(ctx, func(s *api.Session) { sessions <- s }, nil)
	}()
	f.WaitConnected(t)
	s := <-sessions

	canceledCtx, cancelReq := context.WithCancel(context.Background())
	cancelReq()

	for range 12 {
		err := s.SendMarkdown(canceledCtx, "user-1", "should not send")
		if !errors.Is(err, api.ErrNotSent) {
			t.Fatalf("SendMarkdown with canceled ctx = %v, want ErrNotSent", err)
		}
		if errors.Is(err, api.ErrNoAnswer) {
			t.Fatalf("SendMarkdown with canceled ctx returned ErrNoAnswer: %v", err)
		}
	}
	if sent := f.Sent(); len(sent) != 0 {
		t.Fatalf("canceled SendMarkdown delivered %d messages, want 0", len(sent))
	}

	// The shared WebSocket session must remain healthy for subsequent sends.
	if err := s.SendMarkdown(ctx, "user-1", "still alive"); err != nil {
		t.Fatalf("session died after canceled caller send: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("Run terminated unexpectedly after canceled caller send: %v", err)
	default:
	}

	cancel()
	<-done
}

func TestRunGuardsNonPositivePingIntervalAndSubscribesOnlyOnAnswerFrame(t *testing.T) {
	old := api.PingEvery
	api.PingEvery = 0
	defer func() { api.PingEvery = old }()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()

		ctx := r.Context()
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var req api.Frame
		if json.Unmarshal(data, &req) != nil {
			return
		}
		// First send a non-answer server frame echoing the same req_id; open() must ignore it.
		echo, _ := json.Marshal(api.Frame{
			Cmd:     api.CmdEvent,
			Headers: map[string]string{"req_id": req.ReqID()},
			Body:    json.RawMessage(`{"event":{"eventtype":"noise"}}`),
		})
		_ = conn.Write(ctx, websocket.MessageText, echo)

		// Then send the real subscribe refusal so open() sees the real answer rather than mistaking the echo for success.
		code := 853000
		ans, _ := json.Marshal(api.Frame{
			Headers: map[string]string{"req_id": req.ReqID()},
			ErrCode: &code,
			ErrMsg:  "invalid bot_id or secret",
		})
		_ = conn.Write(ctx, websocket.MessageText, ans)
	}))
	t.Cleanup(srv.Close)

	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	c, err := api.New(api.Options{
		BotID:       "b",
		Secret:      "s",
		URL:         "wss://" + strings.TrimPrefix(srv.URL, "https://") + "/",
		HTTP:        &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, TLSHandshakeTimeout: 5 * time.Second}},
		DialTimeout: 3 * time.Second,
		AnswerWait:  time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = c.Subscribe(context.Background())
	if !api.Unauthorized(err) {
		t.Fatalf("Subscribe with echoed command frame before refusal = %v, want Unauthorized", err)
	}

	// Verify Run does not panic when PingEvery <= 0.
	f := apitest.New(t)
	c2 := client(t, f, apitest.Secret)
	ctx, cancel := context.WithCancel(context.Background())
	sessions := make(chan *api.Session, 1)
	done := make(chan error, 1)
	go func() {
		done <- c2.Run(ctx, func(s *api.Session) { sessions <- s }, nil)
	}()
	f.WaitConnected(t)
	<-sessions
	cancel()
	<-done
}

func TestNewURLValidationAndSecretRedaction(t *testing.T) {
	invalidURLs := []struct {
		name      string
		raw       string
		forbidden []string
	}{
		{"empty hostname with port", "wss://:443/", nil},
		{"dangling colon port", "wss://openws.work.weixin.qq.com:/", nil},
		{"out of range port", "wss://openws.work.weixin.qq.com:99999/", nil},
		{"zero port", "wss://openws.work.weixin.qq.com:0/", nil},
		{"userinfo credentials", "wss://alice:top-secret-pw@openws.work.weixin.qq.com/", []string{"alice", "top-secret-pw"}},
		{"plain ws with signed query", "ws://openws.work.weixin.qq.com/?token=top-secret-qs", []string{"top-secret-qs"}},
	}
	for _, tt := range invalidURLs {
		t.Run(tt.name, func(t *testing.T) {
			_, err := api.New(api.Options{BotID: "bot", Secret: "sec", URL: tt.raw})
			if err == nil {
				t.Fatalf("New accepted invalid URL %q", tt.raw)
			}
			for _, secret := range tt.forbidden {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("New error %q leaked sensitive substring %q", err.Error(), secret)
				}
			}
		})
	}
}

func TestRedactNestedURLErrorsAndEmbeddedCredentials(t *testing.T) {
	inner := &url.Error{
		Op:  "proxyconnect tcp",
		URL: "http://proxyuser:proxypass@proxy.example.test:8080/connect?token=inner-secret",
		Err: io.ErrUnexpectedEOF,
	}
	outer := &url.Error{
		Op:  "Get",
		URL: "https://a.qpic.cn/media?sign=outer-secret",
		Err: inner,
	}
	got := api.Redact(outer)
	for _, secret := range []string{"proxyuser", "proxypass", "inner-secret", "outer-secret"} {
		if strings.Contains(got, secret) {
			t.Fatalf("Redact(nested url.Error) = %q, leaked %q", got, secret)
		}
	}
	if !strings.Contains(got, "a.qpic.cn") || !strings.Contains(got, "proxy.example.test") {
		t.Fatalf("Redact(nested url.Error) = %q, dropped safe host context", got)
	}

	plain := errors.New("dial proxy http://alice:sec,ret;p)ass@proxy.example.test:8080/path?sign=tok while fetching (https://b.qpic.cn/img?sign=signed-query)")
	gotPlain := api.Redact(plain)
	for _, secret := range []string{"alice", "sec,ret", "ass", "tok", "signed-query"} {
		if strings.Contains(gotPlain, secret) {
			t.Fatalf("Redact(embedded URL error) = %q, leaked %q", gotPlain, secret)
		}
	}
	if !strings.Contains(gotPlain, "proxy.example.test") || !strings.Contains(gotPlain, "(https://b.qpic.cn)") {
		t.Fatalf("Redact(embedded URL error) = %q, unexpected formatting", gotPlain)
	}
}

func TestRedactPreservesOffsetsWithLengthChangingUnicode(t *testing.T) {
	// U+023A (2 UTF-8 bytes) lowercases to U+2C65 (3 UTF-8 bytes), U+0130 (2 bytes)
	// lowercases to "i\u0307" (3 bytes), and U+023E (2 bytes) lowercases to U+2C66 (3 bytes).
	// Redacting embedded URLs must never slice the original string using indices computed
	// from strings.ToLower, which either panics out of bounds or shifts start into the URL
	// and copies userinfo/query credentials verbatim.
	cases := []struct {
		name      string
		raw       string
		wantSub   []string
		forbidden []string
	}{
		{
			name:      "many U+023A prefix would panic out of bounds",
			raw:       strings.Repeat("\u023a", 80) + " https://alice:supersecret@proxy.example.test:8080/p?sig=tok",
			wantSub:   []string{strings.Repeat("\u023a", 80) + " https://proxy.example.test"},
			forbidden: []string{"alice", "supersecret", "tok"},
		},
		{
			name:      "U+023A prefix equal to scheme length would expose userinfo",
			raw:       strings.Repeat("\u023a", 15) + " https://alice:supersecret@proxy.example.test:8080/media?sign=signed-tok",
			wantSub:   []string{strings.Repeat("\u023a", 15) + " https://proxy.example.test"},
			forbidden: []string{"alice", "supersecret", "signed-tok"},
		},
		{
			name:      "short U+023A prefix adjacent to URL",
			raw:       "\u023a\u023ahttps://alice:pw@a.qpic.cn/x?k=secret1",
			wantSub:   []string{"\u023a\u023ahttps://a.qpic.cn"},
			forbidden: []string{"alice", "pw", "secret1"},
		},
		{
			name:      "non-ASCII lookalike scheme does not shift following URL",
			raw:       "http\u017f://ignored " + strings.Repeat("\u023a", 12) + " https://bob:secret2@c.qpic.cn/y?sig=s2",
			wantSub:   []string{"http\u017f://ignored", strings.Repeat("\u023a", 12) + " https://c.qpic.cn"},
			forbidden: []string{"bob", "secret2", "s2"},
		},
		{
			name:      "multiple URLs with U+0130 U+023E mixed case schemes and unknown scheme",
			raw:       strings.Repeat("\u0130", 12) + " ftp://ignored " + strings.Repeat("\u023e", 12) + " HTTPS://u1:p1@a.example.test/1?s=sec1 " + strings.Repeat("\u023a", 18) + " SOCKS5H://u2:p2@b.example.test:1080/2?q=sec2",
			wantSub:   []string{"ftp://ignored", "https://a.example.test", "socks5h://b.example.test"},
			forbidden: []string{"u1", "p1", "sec1", "u2", "p2", "sec2"},
		},
		{
			name:      "invalid utf8 prefix with U+023A and ws/wss/socks5",
			raw:       "\xff\xfe" + strings.Repeat("\u023a", 10) + " WSS://bot:cred@ws.example.test/sub?tk=abc (SOCKS5://u:pass@p.example.test:1080)",
			wantSub:   []string{"wss://ws.example.test", "(socks5://p.example.test)"},
			forbidden: []string{"cred", "abc", "pass"},
		},
		{
			name:      "trailing scheme without host after U+023A",
			raw:       strings.Repeat("\u023a", 20) + " https://",
			wantSub:   []string{strings.Repeat("\u023a", 20) + " [redacted-url]"},
			forbidden: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := api.Redact(errors.New(tc.raw))
			for _, secret := range tc.forbidden {
				if strings.Contains(got, secret) {
					t.Fatalf("Redact leaked %q in %q", secret, got)
				}
			}
			for _, sub := range tc.wantSub {
				if !strings.Contains(got, sub) {
					t.Fatalf("Redact = %q, missing expected %q", got, sub)
				}
			}
		})
	}
}

func TestSanitizeFileNameRejectsControlDisguisedTraversalAndBiDi(t *testing.T) {
	for _, raw := range []string{
		"..\x00",
		".\r.",
		"a/.. \x00",
		".\x00",
		"a/..\x07",
		"dir/.\u202e.",
		".. ",
		". ",
		"\x00\x01\x02",
	} {
		if got := api.SanitizeFileName(raw); got != "" {
			t.Fatalf("SanitizeFileName(%q) = %q, want empty", raw, got)
		}
	}
	if got := api.SanitizeFileName("invoice_\u202egnp.exe"); strings.ContainsRune(got, '\u202e') || got != "invoice_gnp.exe" {
		t.Fatalf("SanitizeFileName(bidi) = %q, want %q", got, "invoice_gnp.exe")
	}
	if got := api.SanitizeFileName("report\u009b[31m.pdf"); strings.ContainsRune(got, '\u009b') {
		t.Fatalf("SanitizeFileName(C1 control) = %q, still contains U+009B", got)
	}

	f := apitest.New(t)
	c := client(t, f, apitest.Secret)
	mediaURL, mediaKey := f.MediaNamed("traversal", "..%00", []byte("synthetic"))
	_, name, err := c.Download(context.Background(), mediaURL, mediaKey, 1<<20)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if name != "" {
		t.Fatalf("Download Content-Disposition '..%%00' returned filename %q, want empty", name)
	}
}

func TestDownloadRejectsNegativeAndOverflowLimitsAndMalformedPorts(t *testing.T) {
	f := apitest.New(t)
	c := client(t, f, apitest.Secret)
	plain := []byte("small payload")
	mediaURL, mediaKey := f.Media("small", plain)

	if _, _, err := c.Download(context.Background(), mediaURL, mediaKey, -33); !errors.Is(err, api.ErrTooLarge) {
		t.Fatalf("Download with negative limit = %v, want ErrTooLarge", err)
	}

	got, _, err := c.Download(context.Background(), mediaURL, mediaKey, math.MaxInt64)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("Download with MaxInt64 limit = (%q, %v), want (%q, nil)", got, err, plain)
	}

	for _, badURL := range []string{
		"https://a.qpic.cn:/media",
		"https://a.qpic.cn:99999/media",
		"https://a.qpic.cn:0/media",
	} {
		if _, _, err := c.Download(context.Background(), badURL, mediaKey, 1024); err == nil {
			t.Fatalf("Download accepted malformed port URL %q", badURL)
		}
	}
}
