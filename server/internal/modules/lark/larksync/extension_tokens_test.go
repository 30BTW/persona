package larksync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/larktest"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/modules/lark/larkauth"
)

// extensionTokens asks the running Lark extension, as the manager's token source does.
type extensionTokens struct {
	primaryTokens
	ext    *larktest.Program
	domain string
	fail   error
	calls  int
}

func (e *extensionTokens) UserToken(_ context.Context, g larksyncwire.UserTokenGrant) (larksyncwire.UserTokenAnswer, error) {
	e.calls++
	if e.fail != nil {
		return larksyncwire.UserTokenAnswer{}, e.fail
	}
	r, err := e.ext.Refresh(e.domain, g.RefreshToken)
	return larksyncwire.UserTokenAnswer{AccessToken: r.AccessToken, ExpiresIn: int64(r.ExpiresIn), RefreshToken: r.RefreshToken,
		RefreshExpiresIn: int64(r.RefreshTokenExpiresIn), Scope: r.Scope}, err
}

// While the extension has the sync, the host refreshes its accounts on time through the extension, once per token, and
// is the only one to keep the refresh token. A day passes without a run.
func TestHostKeepsGrantsWhileAnExtensionHasTheSync(t *testing.T) {
	const day = 24 * time.Hour
	w := newServiceWorld(t)
	ctx := t.Context()
	var mu sync.Mutex
	live, pairs := "ref-0", 0
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/open-apis/authen/v2/oauth/token":
			if body["refresh_token"] != live || body["client_secret"] != larktest.AppSecret {
				t.Errorf("refresh with %q, the live token is %q", body["refresh_token"], live)
				rw.WriteHeader(http.StatusBadRequest)
				return
			}
			pairs++
			live = fmt.Sprintf("ref-%d", pairs)
			_ = json.NewEncoder(rw).Encode(map[string]any{"code": 0, "access_token": fmt.Sprintf("acc-%d", pairs), "expires_in": 7200, "refresh_token": live})
		case "/open-apis/authen/v1/user_info":
			_ = json.NewEncoder(rw).Encode(map[string]any{"code": 0, "data": map[string]string{"open_id": "ou_a", "tenant_key": "t1"}})
		default:
			http.NotFound(rw, r)
		}
	}))
	defer srv.Close()
	program := larktest.Start(t, "cli_primary")
	src := &extensionTokens{ext: program, domain: srv.URL}
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc-0", "ref-0", 2*time.Hour)
	w.host.primaryApp = larksyncwire.App{AppID: "cli_primary", Domain: "feishu", Tokens: src}
	ua := larkauth.NewUserAuth(srv.URL, srv.URL, srv.Client())
	w.ua.refreshCtx = func(ctx context.Context, app larksyncwire.App, refresh string) (larksyncwire.Token, error) {
		tok, err := ua.Refresh(ctx, app, refresh)
		tok.ExpiresAt = w.now().Add(2 * time.Hour) // the real protocol code reads the real clock
		return tok, err
	}
	w.store.changeOwner(capabilitywire.OwnerExtension)

	for range int(day / time.Minute) {
		w.advance(time.Minute)
		w.svc.tickOnce(ctx)
		if b := w.binding(t, key); !b.TokenExpiresAt.After(w.now()) || b.Health == larksyncwire.HealthNeedsReauth {
			t.Fatalf("at %s the account has no working token: %+v", w.now(), b)
		}
	}
	// 7200 s tokens, each refreshed 15 minutes before its end.
	if src.calls != pairs || pairs < 12 || pairs > 14 {
		t.Fatalf("%d refreshes, %d asked of the extension, want one about every 105 minutes", pairs, src.calls)
	}
	b := w.binding(t, key)
	if refresh, err := w.svc.open(b.RefreshTokenEnc); err != nil || refresh != live {
		t.Fatalf("the host holds %q (%v), the live one is %q", refresh, err, live)
	}
	// What the extension kept is its own access token.
	select {
	case raw := <-program.Kept:
		if strings.Contains(raw, "ref-") || !strings.Contains(raw, "acc-") {
			t.Fatalf("the extension kept %s", raw)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the extension kept no access token")
	}
	if w.store.commits != 0 || len(w.ran) != 0 {
		t.Fatalf("the built-in ran: %v", w.ran)
	}

	// A provider that cannot answer is asked again every few minutes, not at every look, and the grant stays.
	src.fail, src.calls = errors.New("not running"), 0
	w.advance(2 * time.Hour)
	for range 11 {
		w.svc.tickOnce(ctx)
		w.advance(time.Minute)
	}
	if src.calls != 3 {
		t.Fatalf("asked %d times in 11 minutes, want 3", src.calls)
	}
	src.fail = nil
	w.advance(grantRetryEvery)
	w.svc.tickOnce(ctx)
	if b := w.binding(t, key); !b.TokenExpiresAt.After(w.now()) || b.Health != larksyncwire.HealthOK {
		t.Fatalf("after the extension came back: %+v", b)
	}
}

// With the built-in in charge nothing new refreshes: a binding that is not due keeps its token as before.
func TestBuiltinDoesNotRefreshAhead(t *testing.T) {
	w := newServiceWorld(t)
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc", "ref", 2*time.Hour)
	if _, err := w.svc.change(t.Context(), func(st *syncState) error {
		st.binding(key).NextRunAt = w.now().Add(24 * time.Hour)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w.advance(119 * time.Minute)
	w.svc.tickOnce(t.Context())
	if n := w.ua.refreshes.Load(); n != 0 {
		t.Fatalf("%d refreshes without a run", n)
	}
}
