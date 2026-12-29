package owneraction

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// Managed rulebook writes (docs/assistant/rulebooks.md). An extension granted assistant.entries.write may write and
// withdraw rules of the rulebooks the owner set up; the assistant decides everything else. A write is the owner's own
// only when it carries a token this hub handed that extension with a ui.action the owner made on a full-access device:
// one use, within UITokenFor. Without one it is stored as the extension's (by enkeep, agent trust).

// UITokenFor is how long an owner UI token stays good.
const UITokenFor = 30 * time.Second

// UITokens are the tokens issued and not yet used or expired, by token. Its zero value is ready.
type UITokens struct {
	mu  sync.Mutex
	all map[string]uiToken
}

// uiToken is one issued token: the extension it belongs to and when it expires.
type uiToken struct {
	extension string
	expires   time.Time
}

// Issue returns a new token for extension id, good until now+UITokenFor.
func (t *UITokens) Issue(id string, now time.Time) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	token := base64.RawURLEncoding.EncodeToString(b)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.all == nil {
		t.all = map[string]uiToken{}
	}
	for k, v := range t.all {
		if !now.Before(v.expires) {
			delete(t.all, k)
		}
	}
	t.all[token] = uiToken{extension: id, expires: now.Add(UITokenFor)}
	return token
}

// Consume reports whether token is one issued to extension id that has not expired, and uses it up. A token presented
// by another extension is left alone (it proves nothing about that extension's caller).
func (t *UITokens) Consume(id, token string, now time.Time) bool {
	if token == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.all[token]
	if !ok || v.extension != id {
		return false
	}
	delete(t.all, token)
	return now.Before(v.expires)
}
