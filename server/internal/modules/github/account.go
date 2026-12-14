package github

import (
	"context"
	"errors"
	"net/http"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// The account the connector reads as, and what was read as it (#7832).
//
// A token does not say whose it is: GitHub does (/user). So a token new to the connector — the first one, one a
// computer hands over after GitHub refused the last, one from another source — reads or answers nothing that
// belongs to an account until GitHub has named its account (credential), and the connector counts the accounts it
// has read as: the epoch. What is read as one account (the inbox's things, the notifications cursor, the answers
// kept for If-None-Match) belongs to the epoch it was read under. A change of account retires and resets all of it
// in one step (adopt); a read or a reply that began under the epoch before is refused before it is sent (asEpoch)
// and writes nothing back. What belongs to no account (a tool's read, a write the user allowed) goes out with
// the token in use as before.
//
// The hub keeps the inbox's items longer than this process lives, and gives back only an item's thread and the
// move it holds (InboxThing.Last). So the login and the epoch are kept across restarts (accountRecord), and every
// move read after the first change of account carries its epoch (gh.MarkLast): a reply is admitted by the epoch of
// the move it answers, whether or not the connector still holds the thing, and the items of the account before
// are closed through Settle (inboxState.unsettled).

var errAccountChanged = gh.ErrAccountChanged

type accountRecord = gh.AccountRecord

// restore reads the account kept before this process started, before anything is read or answered as an account:
// the first login GitHub names is compared with it, so a login that changed while the manager was down is a change
// like any other. It reads again after Reload, and after a read that failed: until the store can be read the
// connector goes on with what it has in memory, as it does without a store (a computer's gh login must not stop
// working because the hub's secret no longer opens). A record ahead of what this process has (read late, or saved
// by whoever held the id meanwhile) replaces it, and GitHub is asked again whose the token is.
func (c *Connector) restore(ctx context.Context) {
	c.mu.Lock()
	done := c.accountRestored
	c.mu.Unlock()
	if done {
		return
	}
	c.deviceState(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accountRestored || c.secrets != nil && !c.devLoaded {
		return
	}
	c.accountRestored = true
	if c.dev.Account != nil {
		c.keptAccount = *c.dev.Account
	}
	if c.acct.Restore(c.dev.Account) {
		c.inbox.reset(c.acct.Epoch(), c.keptAccount.Unsettled || c.acct.Epoch() != c.keptAccount.Epoch)
		c.etags.reset(c.acct.Epoch())
	}
}

// keepAccount saves the account for the next start when it is not what the store holds. A save that fails is
// tried again the next time (every check).
func (c *Connector) keepAccount(ctx context.Context) {
	now := func() accountRecord { // c.mu is held
		return c.acct.Record(c.inbox.isUnsettled())
	}
	c.mu.Lock()
	same := c.secrets == nil || !c.accountRestored || c.acct.Login() == "" || c.keptAccount == now()
	c.mu.Unlock()
	if same {
		return
	}
	var saved accountRecord
	if err := c.saveDevice(ctx, func(d *deviceLogin) {
		saved = now()
		d.Account = &saved
	}); err != nil {
		return
	}
	c.mu.Lock()
	c.keptAccount = saved
	c.mu.Unlock()
}

// keepSettled saves, before the hub is told to close the items of the account before (Settle), that this is done
// for epoch, and says whether it is saved: a restart that still found them unsettled would close, by the same
// exclusion, items of the account in use that the new process holds no thing of yet. Without a store there is
// nothing a restart could find. A store that cannot be written keeps the old items open (and unanswerable).
func (c *Connector) keepSettled(ctx context.Context, epoch uint64) bool {
	c.mu.Lock()
	none, restored := c.secrets == nil, c.accountRestored
	c.mu.Unlock()
	if none {
		return true
	}
	if !restored {
		return false
	}
	var saved accountRecord
	err := c.saveDevice(ctx, func(d *deviceLogin) {
		if !c.accountRestored || c.acct.Epoch() != epoch {
			return // the account changed again meanwhile: that change's own save says what holds
		}
		saved = c.acct.Record(false)
		d.Account = &saved
	})
	if err != nil || saved.Login == "" {
		return false
	}
	c.mu.Lock()
	c.keptAccount = saved
	c.mu.Unlock()
	return true
}

// newCredential invalidates both the identity and the grants of the previous token under c.mu.
func (c *Connector) newCredential(tok string) uint64 {
	c.scopes, c.scopesKnown = nil, false
	return c.acct.Replace(tok)
}

// tokenNow reads the chosen source outside the lock. A result from a replaced
// credential, even a failed fetch, is irrelevant to the current source.
func (c *Connector) tokenNow(ctx context.Context) (gh.Account, error) {
	c.mu.Lock()
	before, fetch := c.acct, c.fetch
	c.mu.Unlock()
	if before.Token() != "" {
		return before, nil
	}

	var fresh string
	var err error
	host := gh.Host(c.cfg.Auth.Host)
	switch {
	case before.Source() == SourceDevice:
		d := c.deviceState(ctx)
		fresh = d.Token
		switch {
		case fresh == "" || !gh.MatchesHost(d.Host, host):
			err = errNoDeviceLogin
		case d.Host == "":
			// Bind legacy logins in the same sealed row on first use, including
			// a tool call that arrives before the background /user check.
			err = c.updateDevice(ctx, func(stored *deviceLogin) error {
				if before.Generation() != c.acct.Generation() || stored.Token != fresh {
					return errAccountChanged
				}
				stored.Host = host
				return nil
			})
		}
	case fetch == nil:
		err = ErrNoMachine
	default:
		fresh, err = fetch(ctx, host)
		if err == nil && fresh == "" {
			err = ErrNotSignedIn
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if before.Generation() != c.acct.Generation() {
		return gh.Account{}, errAccountChanged
	}
	if err != nil {
		if before.Source() == SourceMachine && c.status.LoginRefused {
			c.status.State, c.status.Reason, c.status.Error = c.explain(err)
		}
		return before, err
	}
	c.newCredential(fresh)
	return c.acct, nil
}

func (c *Connector) credential(ctx context.Context, retry bool, need int) (gh.Account, error) {
	if need != gh.AsIs {
		c.restore(ctx)
	}
	return gh.Resolve(ctx, retry, need, c.tokenNow, c.identify)
}

// reject drops a refused credential before any refresh, even if the machine
// has gone offline. A late 401 cannot sign out a newer login.
func (c *Connector) reject(ctx context.Context, current gh.Account) (gh.Account, error) {
	c.mu.Lock()
	if current.Generation() != c.acct.Generation() {
		c.mu.Unlock()
		return gh.Account{}, errAccountChanged
	}
	c.newCredential("")
	rejected := c.acct
	device := c.acct.Source() == SourceDevice
	c.status.LoginRefused = true
	if device {
		c.status.State, c.status.Reason, c.status.Error = c.explain(errUnauthorized)
		c.dev.Token, c.dev.Host = "", ""
		c.devGen++
	}
	c.mu.Unlock()
	if device {
		err := c.updateDevice(ctx, func(d *deviceLogin) error {
			if rejected.Generation() != c.acct.Generation() {
				return errAccountChanged
			}
			d.Token, d.Host = "", ""
			return nil
		})
		return rejected, errors.Join(errUnauthorized, err)
	}
	return rejected, errUnauthorized
}

func (c *Connector) identify(ctx context.Context, current gh.Account) (gh.Account, error) {
	var u struct {
		Login string `json:"login"`
	}
	_, h, err := c.roundTrip(ctx, http.MethodGet, "/user", nil, nil, &u, current.Token())
	if errors.Is(err, errUnauthorized) {
		return c.reject(ctx, current)
	}
	if err != nil {
		return current, err
	}
	if u.Login == "" {
		return current, errors.New("GitHub GET /user: no login in the answer")
	}
	c.mu.Lock()
	taken := c.adopt(current.Generation(), u.Login, h)
	verified := c.acct
	c.mu.Unlock()
	if !taken {
		return gh.Account{}, errAccountChanged
	}
	c.keepAccount(ctx)
	// An account save may have waited behind a sign-out or source change.
	c.mu.Lock()
	defer c.mu.Unlock()
	if verified.Generation() != c.acct.Generation() {
		return gh.Account{}, errAccountChanged
	}
	return verified, nil
}

// adopt records GitHub's answer to whose the credential cred is: login, and h, the answer's headers (the token's
// scopes). An answer to a credential since replaced is dropped (false): it would put the account before back.
// A login other than the last is another account: everything read as the last one is retired and reset here, in
// the same step that makes the new one the account in use, so nothing read as one is ever served or answered as
// the other. The same login again (a token refreshed, the same account from another source) keeps everything.
// c.mu is held; the inbox's and the cache's own locks are taken under it, never the other way round.
func (c *Connector) adopt(cred uint64, login string, h http.Header) bool {
	epoch := c.acct.Epoch()
	if !c.acct.Adopt(cred, login, c.cfg.Auth.Host) {
		return false
	}
	now := time.Now()
	if epoch != c.acct.Epoch() {
		c.inbox.retire(c.acct.Epoch())
		c.etags.reset(c.acct.Epoch())
		select {
		case c.repoll <- struct{}{}: // Watch tells the hub now, and reads the new account's inbox
		default:
		}
	}
	c.scopes, c.scopesKnown = gh.ScopesOf(h)
	c.status = connectorwire.Status{State: connectorwire.StateOK, Account: login, LastSync: now.UTC(), LastEvent: c.status.LastEvent}
	return true
}

// accountKnown says whether GitHub has named the account of the token in memory. Until it has, nothing kept for
// the account before is served: the read is sent, which asks first (gh.Known).
func (c *Connector) accountKnown(ctx context.Context) bool {
	c.restore(ctx) // a read that binds itself to an epoch does so to the one kept
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acct.Known()
}

// epochNow is the epoch of the account the connector reads as.
func (c *Connector) epochNow(ctx context.Context) uint64 {
	c.restore(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acct.Epoch()
}

func asEpoch(ctx context.Context, epoch uint64) context.Context { return gh.AsEpoch(ctx, epoch) }
func boundEpoch(ctx context.Context) (uint64, bool)             { return gh.BoundEpoch(ctx) }
