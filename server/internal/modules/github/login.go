package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Signing in from the app with GitHub's device flow (docs/extensions/connectors.md "Login supports"): the hub asks GitHub for a code
// with the GitHub CLI's OAuth App (ghCLIClientID), the user enters it at github.com/login/device, and the token GitHub
// then grants is kept sealed in the hub (connectorwire.Secrets) and used before a computer's gh login. Nobody registers an
// OAuth App; GitHub's authorization page says "GitHub CLI".

const ghCLIClientID = gh.CLIClientID

// deviceLogin is what is kept in the hub's secrets for GitHub. Hubs before #1089 also kept the user's own OAuth
// App's client_id: it is no longer read and is dropped at the next save; a token granted to it still works.
type deviceLogin struct {
	Token string `json:"token,omitempty"`
	Host  string `json:"host,omitempty"`
	// Account is the account the inbox was last read as (account.go), kept with the sign-in so that a restart does
	// not forget it. It is not a secret; this is the one store the connector has.
	Account *accountRecord `json:"account,omitempty"`
	// InboxMessages preserves message identities across a restart, in the same store as the account.
	InboxMessages map[string]inboxMessageRecord `json:"inbox_messages,omitempty"`
}

type devicePending = gh.DeviceCode

func cloneDeviceLogin(d deviceLogin) deviceLogin {
	out := deviceLogin{Token: d.Token, Host: d.Host}
	if d.Account != nil {
		cp := *d.Account
		out.Account = &cp
	}
	if d.InboxMessages != nil {
		out.InboxMessages = make(map[string]inboxMessageRecord, len(d.InboxMessages))
		for k, v := range d.InboxMessages {
			out.InboxMessages[k] = v
		}
	}
	return out
}

// UseSecrets gives the connector the hub's store for its sign-in (the device flow's token).
func (c *Connector) UseSecrets(s connectorwire.Secrets) {
	c.saving.Lock()
	defer c.saving.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.secrets = s
	c.resetDevice()
}

// Reload checks the secret handed back by an extension that held this ID.
// An unchanged device login must not abort a concurrent sign-in. Serialize
// the comparison with saves, without holding the account lock across I/O.
func (c *Connector) Reload() {
	defer c.kickCheck()
	c.saving.Lock()
	defer c.saving.Unlock()
	c.mu.Lock()
	if c.acct.Source() == SourceDevice && c.devLoaded {
		c.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		raw, err := c.secrets.Load(ctx)
		cancel()
		if err == nil && bytes.Equal(raw, c.savedDev) {
			return
		}
		c.mu.Lock()
	}
	c.resetDevice()
	c.mu.Unlock()
}

// resetDevice runs with saving and c.mu held.
func (c *Connector) resetDevice() {
	c.dev, c.devLoaded, c.devUnreadable = deviceLogin{}, false, false
	c.savedDev = nil
	c.pending = nil
	c.newCredential("")
	if c.acct.Source() == SourceDevice {
		c.status = statusWaiting(notSignedIn)
	}
	c.devGen++
	// The account kept there too (restore): whoever held the id may have saved over it, and the check below
	// writes it back when it is gone.
	c.accountRestored, c.keptAccount = false, accountRecord{}
}

// A partial decode could keep a token while losing its host binding.
func decodeDevice(raw []byte) (deviceLogin, error) {
	var d deviceLogin
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &d); err != nil {
			return deviceLogin{}, err
		}
	}
	return d, nil
}

// deviceState is what the secrets keep, read once (again after Reload).
func (c *Connector) deviceState(ctx context.Context) deviceLogin {
	c.mu.Lock()
	s, loaded, gen := c.secrets, c.devLoaded, c.devGen
	if loaded || s == nil {
		d := cloneDeviceLogin(c.dev)
		c.mu.Unlock()
		return d
	}
	c.mu.Unlock()
	raw, err := s.Load(ctx)
	var loadedDev deviceLogin
	if err == nil {
		loadedDev, err = decodeDevice(raw)
	}
	if err != nil {
		c.mu.Lock()
		if c.devGen == gen && !c.devLoaded {
			c.devUnreadable = true
		}
		d := cloneDeviceLogin(c.dev)
		c.mu.Unlock()
		return d
	}
	c.saving.Lock()
	defer c.saving.Unlock()
	c.mu.Lock()
	if c.devGen == gen && !c.devLoaded {
		c.dev, c.devLoaded, c.devUnreadable = loadedDev, true, false
		c.savedDev = bytes.Clone(raw)
		c.devGen++
	}
	d := cloneDeviceLogin(c.dev)
	c.mu.Unlock()
	return d
}

// saveDevice changes what the secrets keep (change runs under c.mu) and saves it, one save at a time so that the
// last change is the one kept.
func (c *Connector) saveDevice(ctx context.Context, change func(*deviceLogin)) error {
	return c.updateDevice(ctx, func(d *deviceLogin) error {
		change(d)
		return nil
	})
}

// updateDevice lets a change reject the current state before it is written.
func (c *Connector) updateDevice(ctx context.Context, change func(*deviceLogin) error) error {
	c.saving.Lock()
	defer c.saving.Unlock()
	var s connectorwire.Secrets
	var next deviceLogin
	var gen uint64
	for try := 0; ; try++ {
		c.mu.Lock()
		s = c.secrets
		if s == nil {
			c.mu.Unlock()
			return errors.New("no secrets store")
		}
		if c.devLoaded || c.devUnreadable {
			next = cloneDeviceLogin(c.dev)
			gen = c.devGen
			break
		}
		loadGen := c.devGen
		c.mu.Unlock()

		raw, err := s.Load(ctx)
		var loadedDev deviceLogin
		if err == nil {
			loadedDev, err = decodeDevice(raw)
		}
		c.mu.Lock()
		if c.devLoaded || c.devUnreadable {
			next = cloneDeviceLogin(c.dev)
			gen = c.devGen
			break
		}
		if c.devGen == loadGen {
			if err != nil {
				c.devUnreadable = true
			} else {
				c.dev, c.devLoaded, c.devUnreadable = loadedDev, true, false
				c.savedDev = bytes.Clone(raw)
				c.devGen++
			}
			next = cloneDeviceLogin(c.dev)
			gen = c.devGen
			break
		}
		// Sign-out changed the in-memory state during the load. Retry before using the latest store snapshot
		// without marking it loaded until the save succeeds.
		if try < 2 {
			c.mu.Unlock()
			continue
		}
		if err == nil {
			next = loadedDev
		}
		gen = c.devGen
		break
	}
	if err := change(&next); err != nil {
		c.mu.Unlock()
		return err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	writingToken := next.Token != ""
	if writingToken {
		c.devSavingToken = true
	}
	c.mu.Unlock()
	if !bytes.Equal(raw, c.savedDev) {
		err = s.Save(ctx, raw)
		if err == nil {
			c.savedDev = bytes.Clone(raw)
		}
	}
	// A sign-in can match the saved bytes after a failed sign-out cleared the token in memory.
	c.mu.Lock()
	if writingToken {
		c.devSavingToken = false
	}
	if err != nil {
		c.mu.Unlock()
		return err
	}
	switch {
	case c.devGen == gen:
		c.dev, c.devLoaded, c.devUnreadable = next, true, false
		c.devGen++
	case c.devLoaded:
		// forgetDevice cleared the token in memory while s.Save was in flight (and will serialize its own save next):
		// preserve its cleared token while keeping the other fields persisted by this save.
		next.Token, next.Host = c.dev.Token, c.dev.Host
		c.dev = next
		c.devGen++
	}
	c.mu.Unlock()
	return nil
}

func devicePrompt(p *devicePending, l i18n.Lang, err string) connectorwire.Prompt {
	code, uri, interval := p.Prompt()
	return connectorwire.Prompt{Step: "device", Kind: connectorwire.PromptDeviceCode, URL: uri, UserCode: code, Interval: interval, Error: err,
		Hint: i18n.T(l, "connector-github.device_hint")}
}

// chooseDevicePrompt answers a device step taken while another sign-in source is chosen.
func chooseDevicePrompt(l i18n.Lang) connectorwire.Prompt {
	return connectorwire.Prompt{Step: "device", Error: i18n.T(l, "connector-github.choose_device")}
}

// LoginStep signs in with the device flow: the code, then waiting for the user.
func (c *Connector) LoginStep(ctx context.Context, step string, _ map[string]string) (connectorwire.Prompt, error) {
	switch step {
	case "":
		return c.startDevice(ctx)
	case "device":
		return c.pollDevice(ctx)
	}
	return connectorwire.Prompt{}, i18n.Err("http-status.bad_request")
}

var errDeviceLoginStale = errors.New("device login superseded")

// fetchDeviceCode asks GitHub for a fresh device code without installing it yet.
func (c *Connector) fetchDeviceCode(ctx context.Context) (*devicePending, error) {
	p, err := gh.DeviceFlow(c.postForm).Start(ctx)
	var denied gh.CodeDenied
	if errors.As(err, &denied) {
		return nil, i18n.Err("connector-github.no_device_code", i18n.Args{"reason": i18n.Verbatim(denied.Error())})
	}
	return p, err
}

// startDevice asks GitHub for a code for the user to enter.
func (c *Connector) startDevice(ctx context.Context) (connectorwire.Prompt, error) {
	c.mu.Lock()
	generation, previous := c.acct.Generation(), c.pending
	c.mu.Unlock()
	p, err := c.fetchDeviceCode(ctx)
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	l := i18n.From(ctx)
	prompt := devicePrompt(p, l, "")
	c.mu.Lock()
	if generation != c.acct.Generation() || c.pending != previous {
		prompt, _ = c.pendingPromptLocked(l, p)
		c.mu.Unlock()
		return prompt, nil
	}
	c.pending = p
	c.mu.Unlock()
	return prompt, nil
}

// pendingPromptLocked reports whether p is still the active device login under c.mu, returning either its prompt or a
// non-completing prompt reflecting the current state.
func (c *Connector) pendingPromptLocked(l i18n.Lang, p *devicePending) (connectorwire.Prompt, bool) {
	if c.acct.Source() != SourceDevice {
		return chooseDevicePrompt(l), false
	}
	if c.pending != p {
		if c.pending != nil {
			return devicePrompt(c.pending, l, ""), false
		}
		return connectorwire.Prompt{Step: "device", Error: notSignedIn}, false
	}
	return devicePrompt(p, l, ""), true
}

// pollDevice asks GitHub once whether the user has entered the code; the same step while not yet.
func (c *Connector) pollDevice(ctx context.Context) (connectorwire.Prompt, error) {
	l := i18n.From(ctx)
	c.mu.Lock()
	if c.acct.Source() != SourceDevice {
		c.mu.Unlock()
		return chooseDevicePrompt(l), nil
	}
	p := c.pending
	c.mu.Unlock()
	if p == nil {
		return c.startDevice(ctx)
	}
	r, err := gh.DeviceFlow(c.postForm).Poll(ctx, p)
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	switch r.Restart() {
	case "expired_token":
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.code_expired"))
	case "access_denied":
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.access_denied"))
	case "":
		if r.Token() == "" {
			c.mu.Lock()
			if c.acct.Source() == SourceDevice && c.pending == p {
				p.Wait(r)
			}
			prompt, _ := c.pendingPromptLocked(l, p)
			c.mu.Unlock()
			return prompt, nil
		}
	default:
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.not_authorized", i18n.Args{"reason": i18n.Verbatim(r.Restart())}))
	}
	err = c.updateDevice(ctx, func(d *deviceLogin) error {
		if c.acct.Source() != SourceDevice || c.pending != p {
			return errDeviceLoginStale
		}
		d.Token, d.Host = r.Token(), gh.Host(c.cfg.Auth.Host)
		return nil
	})
	if errors.Is(err, errDeviceLoginStale) {
		c.mu.Lock()
		prompt, _ := c.pendingPromptLocked(l, p)
		c.mu.Unlock()
		return prompt, nil
	}
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	c.mu.Lock()
	if prompt, active := c.pendingPromptLocked(l, p); !active {
		c.mu.Unlock()
		return prompt, nil
	}
	cred := c.newCredential(r.Token())
	c.pending = nil
	c.mu.Unlock()
	c.check(ctx)
	c.mu.Lock()
	if c.acct.Source() != SourceDevice {
		c.mu.Unlock()
		return chooseDevicePrompt(l), nil
	}
	if c.acct.Generation() != cred {
		c.mu.Unlock()
		return connectorwire.Prompt{Step: "device", Error: notSignedIn}, nil
	}
	st := c.statusLocked(ctx)
	c.mu.Unlock()
	if st.State != connectorwire.StateOK {
		return connectorwire.Prompt{Step: "device", Error: st.Error}, nil
	}
	return connectorwire.Prompt{Done: true, Account: st.Account}, nil
}

func (c *Connector) restartPending(ctx context.Context, p *devicePending, why string) (connectorwire.Prompt, error) {
	l := i18n.From(ctx)
	c.mu.Lock()
	if prompt, active := c.pendingPromptLocked(l, p); !active {
		c.mu.Unlock()
		return prompt, nil
	}
	c.mu.Unlock()
	next, err := c.fetchDeviceCode(ctx)
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	c.mu.Lock()
	if prompt, active := c.pendingPromptLocked(l, p); !active {
		c.mu.Unlock()
		return prompt, nil
	}
	c.pending = next
	prompt := devicePrompt(next, l, why)
	c.mu.Unlock()
	return prompt, nil
}

// Logout forgets the device flow's token. A computer's gh login is not
// the hub's to end: choosing another source leaves it (source.go).
func (c *Connector) Logout(ctx context.Context) error {
	if err := c.forgetDevice(ctx); err != nil {
		return err
	}
	c.check(ctx)
	return nil
}

func (c *Connector) forgetDevice(ctx context.Context) error {
	c.mu.Lock()
	c.pending = nil
	c.mu.Unlock()
	c.deviceState(ctx)
	c.mu.Lock()
	had := c.dev.Token != "" || c.devSavingToken
	if c.acct.Source() == SourceDevice {
		c.newCredential("")
	}
	c.pending = nil
	// With the token in memory, in one step: a read between the two would take the kept one for a new sign-in and
	// put it back (tokenNow).
	c.dev.Token, c.dev.Host = "", ""
	c.devGen++
	c.mu.Unlock()
	if !had {
		return nil
	}
	return c.saveDevice(ctx, func(d *deviceLogin) { d.Token, d.Host = "", "" })
}

// postForm posts to GitHub's web host (the device flow is not the API's), answers as JSON.
func (c *Connector) postForm(ctx context.Context, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.web+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		// Transport errors may contain a proxy address or credentials, which Scrub only masks for GitHub tokens.
		// Keep the remediation, not the underlying network diagnostic. Response read errors remain scrubbed below.
		return i18n.Err("connector-github.device_unreachable")
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("GitHub %s: %d", path, resp.StatusCode)
	}
	if readErr != nil {
		return fmt.Errorf("GitHub %s: read response: %s", path, Scrub(readErr.Error()))
	}
	return json.Unmarshal(raw, out)
}
