package wechat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/wechat/internal/wechat/ilink"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type controllableSecrets struct {
	mu      sync.Mutex
	data    []byte
	saveErr error
	saves   int
}

func (s *controllableSecrets) Load(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.data...), nil
}

func (s *controllableSecrets) Save(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves++
	if s.saveErr != nil {
		return s.saveErr
	}
	s.data = append([]byte(nil), data...)
	return nil
}

func (s *controllableSecrets) Delete(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = nil
	return nil
}

func (s *controllableSecrets) storedState(t testing.TB) state {
	t.Helper()
	s.mu.Lock()
	raw := append([]byte(nil), s.data...)
	s.mu.Unlock()
	var st state
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func newTestQRBot(sec Secrets) *Bot {
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = drainReqBody(req)
		var body string
		switch req.URL.Path {
		case "/ilink/bot/get_bot_qrcode":
			body = `{"ret":0,"qrcode":"qr-persist","qrcode_img_content":"https://liteapp.weixin.qq.com/q/persist"}`
		case "/ilink/bot/get_qrcode_status":
			body = `{"ret":0,"status":"confirmed","bot_token":"NEW-TOK","ilink_bot_id":"bot-new","ilink_user_id":"new@im.wechat","baseurl":"https://ilinkai.weixin.qq.com/"}`
		default:
			body = `{"ret":0}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})
	return New(Options{
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, sec)
}

func TestConfirmQRReturnsSaveErrorWithoutMutatingMemory(t *testing.T) {
	sec := &controllableSecrets{}
	bot := newTestQRBot(sec)

	oldCreds := ilink.Credentials{
		Token:   "OLD-TOK",
		BotID:   "bot-old",
		UserID:  "old@im.wechat",
		BaseURL: ilink.AuthOrigin,
	}
	bot.bound(t.Context(), oldCreds)

	if _, err := bot.LoginStep(t.Context(), "", nil); err != nil {
		t.Fatal(err)
	}

	sec.mu.Lock()
	sec.saveErr = errors.New("hub secret store unavailable")
	sec.mu.Unlock()

	prompt, err := bot.LoginStep(t.Context(), stepQR, nil)
	if err == nil {
		t.Fatalf("LoginStep confirm succeeded despite secrets.Save failure: prompt=%+v", prompt)
	}
	if prompt.Done {
		t.Fatalf("LoginStep returned Done=true despite secrets.Save failure: %+v", prompt)
	}

	bot.mu.Lock()
	memCreds := bot.st.Creds
	bot.mu.Unlock()
	if memCreds == nil || *memCreds != oldCreds {
		t.Fatalf("failed confirmQR mutated in-memory credentials: got %+v, want %+v", memCreds, oldCreds)
	}
	stored := sec.storedState(t)
	if stored.Creds == nil || *stored.Creds != oldCreds {
		t.Fatalf("stored credentials changed unexpectedly: %+v", stored.Creds)
	}
}

func TestLogoutReturnsSaveErrorAndPreservesBoundState(t *testing.T) {
	sec := &controllableSecrets{}
	bot := newTestQRBot(sec)

	creds := ilink.Credentials{
		Token:   "TOK-A",
		BotID:   "bot-a",
		UserID:  "owner-a@im.wechat",
		BaseURL: ilink.AuthOrigin,
	}
	if err := bot.load(t.Context()); err != nil {
		t.Fatal(err)
	}
	bot.bound(t.Context(), creds)

	sec.mu.Lock()
	sec.saveErr = errors.New("hub secret write rejected")
	sec.mu.Unlock()

	if err := bot.Logout(t.Context()); err == nil {
		t.Fatal("Logout returned nil despite secrets.Save failure")
	}

	bot.mu.Lock()
	memCreds := bot.st.Creds
	bot.mu.Unlock()
	if memCreds == nil || *memCreds != creds {
		t.Fatalf("failed Logout wiped in-memory credentials while hub still holds them: %+v", memCreds)
	}
	if st := bot.Status(t.Context()); st.State != wire.ConnectorStateOk {
		t.Fatalf("failed Logout clobbered status to %+v, want ok", st)
	}

	// Once persistence recovers, Logout succeeds and clears both memory and hub storage.
	sec.mu.Lock()
	sec.saveErr = nil
	sec.mu.Unlock()

	if err := bot.Logout(t.Context()); err != nil {
		t.Fatalf("Logout retry failed: %v", err)
	}
	bot.mu.Lock()
	memCreds = bot.st.Creds
	bot.mu.Unlock()
	if memCreds != nil {
		t.Fatalf("successful Logout left in-memory credentials: %+v", memCreds)
	}
	if stored := sec.storedState(t); stored.Creds != nil {
		t.Fatalf("successful Logout left persisted credentials: %+v", stored.Creds)
	}
	if st := bot.Status(t.Context()); st.State != wire.ConnectorStateNotSignedIn {
		t.Fatalf("status after Logout = %+v, want not_signed_in", st)
	}
}

func TestLogoutPreCanceledContextDoesNotWipeState(t *testing.T) {
	sec := &controllableSecrets{}
	bot := newTestQRBot(sec)

	creds := ilink.Credentials{
		Token:   "TOK-A",
		BotID:   "bot-a",
		UserID:  "owner-a@im.wechat",
		BaseURL: ilink.AuthOrigin,
	}
	if err := bot.load(t.Context()); err != nil {
		t.Fatal(err)
	}
	bot.bound(t.Context(), creds)

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	err := bot.Logout(canceled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled Logout err = %v, want context.Canceled", err)
	}

	bot.mu.Lock()
	memCreds := bot.st.Creds
	bot.mu.Unlock()
	if memCreds == nil || *memCreds != creds {
		t.Fatalf("pre-canceled Logout wiped in-memory credentials: %+v", memCreds)
	}
	if stored := sec.storedState(t); stored.Creds == nil || *stored.Creds != creds {
		t.Fatalf("pre-canceled Logout changed persisted credentials: %+v", stored.Creds)
	}
}

func TestLoginLogoutPersistenceConsistencyRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sec := &controllableSecrets{}
		bot := newTestQRBot(sec)
		bot.mu.Lock()
		bot.loaded = true
		bot.mu.Unlock()

		var wantCreds *ilink.Credentials
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for i := range steps {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			failSave := rapid.Bool().Draw(rt, "failSave")
			cancelCtx := rapid.Bool().Draw(rt, "cancelCtx")

			sec.mu.Lock()
			if failSave {
				sec.saveErr = errors.New("save failure")
			} else {
				sec.saveErr = nil
			}
			sec.mu.Unlock()

			ctx := context.Background()
			if cancelCtx {
				cctx, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cctx
			}

			switch op {
			case 0: // begin QR
				_, _ = bot.LoginStep(ctx, "", nil)
			case 1: // confirm current QR if any
				bot.mu.Lock()
				p := bot.qr
				bot.mu.Unlock()
				if p == nil {
					continue
				}
				acct := rapid.SampledFrom([]string{"a", "b"}).Draw(rt, "acct")
				cr := ilink.Credentials{
					Token:   "tok-" + acct,
					BotID:   "bot-" + acct,
					UserID:  "user-" + acct + "@im.wechat",
					BaseURL: ilink.AuthOrigin,
				}
				pr, err := bot.confirmQR(ctx, p, cr)
				if cancelCtx || failSave {
					if err == nil || pr.Done {
						rt.Fatalf("step %d: confirmQR succeeded on cancel=%v failSave=%v: prompt=%+v err=%v", i, cancelCtx, failSave, pr, err)
					}
				} else {
					if err != nil || !pr.Done {
						rt.Fatalf("step %d: confirmQR failed unexpectedly: prompt=%+v err=%v", i, pr, err)
					}
					cp := cr
					wantCreds = &cp
				}
			case 2: // Logout
				hadCreds := wantCreds != nil
				err := bot.Logout(ctx)
				if cancelCtx || (hadCreds && failSave) {
					if err == nil {
						rt.Fatalf("step %d: Logout returned nil on cancel=%v hadCreds=%v failSave=%v", i, cancelCtx, hadCreds, failSave)
					}
				} else {
					if err != nil {
						rt.Fatalf("step %d: Logout failed unexpectedly: %v", i, err)
					}
					wantCreds = nil
				}
			case 3: // verify status reflects wantCreds
				st := bot.Status(context.Background())
				if wantCreds == nil && st.State != wire.ConnectorStateNotSignedIn {
					rt.Fatalf("step %d: unbound status=%+v, want not_signed_in", i, st)
				}
				if wantCreds != nil && st.State != wire.ConnectorStateOk {
					rt.Fatalf("step %d: bound status=%+v, want ok", i, st)
				}
			}

			// Core invariant: memory credentials and persisted hub credentials never diverge.
			bot.mu.Lock()
			var memCopy *ilink.Credentials
			if bot.st.Creds != nil {
				cp := *bot.st.Creds
				memCopy = &cp
			}
			bot.mu.Unlock()
			stored := sec.storedState(t)

			same := func(a, b *ilink.Credentials) bool {
				if a == nil && b == nil {
					return true
				}
				if a == nil || b == nil {
					return false
				}
				return *a == *b
			}
			if !same(memCopy, wantCreds) || !same(stored.Creds, wantCreds) {
				rt.Fatalf("step %d: memory/storage divergence: mem=%+v stored=%+v want=%+v", i, memCopy, stored.Creds, wantCreds)
			}
		}
	})
}
