package github

import (
	"context"
	"sync"
	"testing"
)

// signedInAs puts token in memory as one GitHub has named the account of already, for a fake GitHub that serves
// no /user: what is read as an account (the thread cache, the inbox) asks whose a new token is first.
func signedInAs(c *Connector, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cred := c.newCredential(token)
	c.acct.Adopt(cred, "example-user", c.cfg.Auth.Host)
}

// Sign-out while reads run: once Logout has returned and the reads have ended, no token is in memory. (Logout
// drops the token in memory before the one kept for the device flow, and a read in between puts it back.)
func TestLogoutLeavesNoToken(t *testing.T) {
	f := newTwoAccounts(t)
	d := &deviceWeb{}
	c := f.deviceConnector(t, d, tokenA)
	ctx := context.Background()
	for i := range 300 {
		stop := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						_, _ = c.tokenNow(ctx)
					}
				}
			}()
		}
		if err := c.Logout(ctx); err != nil {
			t.Fatal(err)
		}
		close(stop)
		wg.Wait()
		c.mu.Lock()
		tok := c.acct.Token()
		c.mu.Unlock()
		if tok != "" {
			c.check(ctx)
			t.Fatalf("round %d: signed out, and the token is back in memory; status %+v", i, c.Status(ctx))
		}
		signInDevice(t, c, d, tokenA)
	}
}

func TestReloadDropsThePreviousGrant(t *testing.T) {
	ctx := t.Context()
	f := newTwoAccounts(t)
	sec := &memSecrets{data: []byte(`{"token":"` + tokenA + `"}`)}
	c := New(Config{APIRoot: f.srv.URL}, "", nil)
	c.UseSecrets(sec)
	c.check(ctx)
	if !c.accountKnown(ctx) {
		t.Fatal("legacy sign-in was not inherited")
	}
	// A different owner of this slot independently used epoch zero for B.
	if err := sec.Save(ctx, []byte(`{"token":"`+tokenB+`","account":{"login":"`+loginB+`"}}`)); err != nil {
		t.Fatal(err)
	}
	c.Reload()
	c.check(ctx)
	if c.Status(ctx).Account != loginB || c.epochNow(ctx) != 1 {
		t.Fatal("handback ignored the rotated secret")
	}
	if err := sec.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	c.Reload()
	if _, err := c.Get(ctx, "/user", nil); err != errNoDeviceLogin || c.accountKnown(ctx) {
		t.Fatal("handback restored a revoked sign-in")
	}
}

func TestRejectedMachineTokenLosesAccountAccess(t *testing.T) {
	ctx := t.Context()
	f := newTwoAccounts(t)
	m := &machine{tokens: []string{tokenA}}
	c := New(Config{APIRoot: f.srv.URL}, "computer", m.fetch)
	c.check(ctx)
	if !c.accountKnown(ctx) {
		t.Fatal("machine was not authenticated")
	}
	f.revoke(tokenA)
	m.err = ErrNotSignedIn
	if _, err := c.Get(ctx, "/user", nil); err != ErrNotSignedIn {
		t.Fatal("a refused token should trigger a fresh machine read", err)
	}
	if c.accountKnown(ctx) || c.signedIn() {
		t.Fatal("refused account still has cached access")
	}
	if _, err := c.Get(ctx, "/user", nil); err != ErrNotSignedIn {
		t.Fatalf("machine sign-out: %v", err)
	}
	m.err = nil
	m.tokens = []string{tokenB}
	c.check(ctx)
	if c.Status(ctx).Account != loginB || c.epochNow(ctx) != 1 {
		t.Fatal("the replacement account inherited the previous epoch")
	}
}

func TestDeviceGrantIsHostBoundAndRevokedInPlace(t *testing.T) {
	ctx := t.Context()
	f := newTwoAccounts(t)
	sec := &memSecrets{data: []byte(`{"token":"` + tokenA + `"}`)}
	open := func(host string) *Connector {
		c := New(Config{Auth: AuthConfig{Host: host}, APIRoot: f.srv.URL}, "", nil)
		c.UseSecrets(sec)
		return c
	}
	c := open("Code.Example.org")
	if _, err := c.Get(ctx, "/user", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := open("").Get(ctx, "/user", nil); err != errNoDeviceLogin {
		t.Fatal("a different host used the stored grant")
	}
	c = open("code.example.org")
	c.check(ctx)
	if !c.accountKnown(ctx) {
		t.Fatal("the original host lost its grant")
	}
	f.revoke(tokenA)
	c.check(ctx)
	if !c.Status(ctx).LoginRefused || c.accountKnown(ctx) {
		t.Fatal("revocation left the account usable")
	}
	if _, err := open("code.example.org").Get(ctx, "/user", nil); err != errNoDeviceLogin {
		t.Fatal("revoked token survived a restart")
	}
	if err := sec.Save(ctx, []byte(`{"token":"`+tokenB+`","host":123}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := open("").Get(ctx, "/user", nil); err != errNoDeviceLogin {
		t.Fatal("a malformed host was treated as a legacy login")
	}
}
