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

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Signing in from the app with GitHub's device flow (docs/extensions/connectors.md "Login supports"): the hub asks GitHub for a code
// with the GitHub CLI's OAuth App (ghCLIClientID), the user enters it at github.com/login/device, and the token GitHub
// then grants is kept sealed in the hub (connectorwire.Secrets) and used before a computer's gh login. Nobody registers an
// OAuth App; GitHub's authorization page says "GitHub CLI".

// ghCLIClientID is the GitHub CLI's OAuth App: oauthClientID in cli/cli's internal/authflow/flow.go, which its source
// says is "safe to be embedded in version control". The device flow needs no client secret.
const ghCLIClientID = "178c6fc778ccc68e1d6a"

// deviceScopes are what the connector uses (source.go MissingScopes): repo covers reading private repositories'
// PRs, issues, comments, checks and CI logs, searching code and issues, commenting and reviewing, and notifications.
const deviceScopes = "repo"

// deviceLogin is what is kept in the hub's secrets for GitHub. Hubs before #1089 also kept the user's own OAuth
// App's client_id: it is no longer read and is dropped at the next save; a token granted to it still works.
type deviceLogin struct {
	Token string `json:"token,omitempty"`
	// Account is the account the inbox was last read as (account.go), kept with the sign-in so that a restart does
	// not forget it. It is not a secret; this is the one store the connector has.
	Account *accountRecord `json:"account,omitempty"`
	// InboxMessages preserves message identities across a restart, in the same store as the account.
	InboxMessages map[string]inboxMessageRecord `json:"inbox_messages,omitempty"`
}

// devicePending is a device code waiting for the user.
type devicePending struct {
	code, userCode, uri string
	interval            int
	expires             time.Time
}

func cloneDeviceLogin(d deviceLogin) deviceLogin {
	out := deviceLogin{Token: d.Token}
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

// Reload forgets the sign-in read from the secrets, to read it again: the hub gives the connector back after an
// extension's held its id (#2830), which may have signed in, out or again meanwhile under the same id.
func (c *Connector) Reload() {
	c.saving.Lock()
	c.mu.Lock()
	c.resetDevice()
	c.mu.Unlock()
	c.saving.Unlock()
	c.kickCheck()
}

// resetDevice runs with saving and c.mu held.
func (c *Connector) resetDevice() {
	c.dev, c.devLoaded, c.devUnreadable = deviceLogin{}, false, false
	c.savedDev = nil
	c.devGen++
	// The account kept there too (restore): whoever held the id may have saved over it, and the check below
	// writes it back when it is gone.
	c.acct.restored, c.acct.kept = false, accountRecord{}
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
	if err != nil {
		c.mu.Lock()
		if c.devGen == gen && !c.devLoaded {
			c.devUnreadable = true
		}
		d := cloneDeviceLogin(c.dev)
		c.mu.Unlock()
		return d
	}
	var loadedDev deviceLogin
	_ = json.Unmarshal(raw, &loadedDev)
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
			_ = json.Unmarshal(raw, &loadedDev)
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
		next.Token = c.dev.Token
		c.dev = next
		c.devGen++
	}
	c.mu.Unlock()
	return nil
}

func (p devicePending) prompt(l i18n.Lang, err string) connectorwire.Prompt {
	return connectorwire.Prompt{Step: "device", Kind: connectorwire.PromptDeviceCode, URL: p.uri, UserCode: p.userCode, Interval: p.interval, Error: err,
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
		if c.Source() != SourceDevice {
			return chooseDevicePrompt(i18n.From(ctx)), nil
		}
		return c.pollDevice(ctx)
	}
	return connectorwire.Prompt{}, fmt.Errorf("unknown step %q", step)
}

var errDeviceLoginStale = errors.New("device login superseded")

// fetchDeviceCode asks GitHub for a fresh device code without installing it yet.
func (c *Connector) fetchDeviceCode(ctx context.Context) (devicePending, error) {
	var r struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Error           string `json:"error"`
	}
	if err := c.postForm(ctx, "/login/device/code", url.Values{"client_id": {ghCLIClientID}, "scope": {deviceScopes}}, &r); err != nil {
		return devicePending{}, err
	}
	if r.DeviceCode == "" {
		why := r.Error
		if why == "" {
			why = "no device code"
		}
		return devicePending{}, i18n.Err("connector-github.no_device_code", i18n.Args{"reason": i18n.Verbatim(why)})
	}
	return devicePending{code: r.DeviceCode, userCode: r.UserCode, uri: r.VerificationURI, interval: max(r.Interval, 5),
		expires: time.Now().Add(time.Duration(r.ExpiresIn) * time.Second)}, nil
}

// startDevice asks GitHub for a code for the user to enter.
func (c *Connector) startDevice(ctx context.Context) (connectorwire.Prompt, error) {
	c.mu.Lock()
	wasDevice := c.source == SourceDevice
	c.mu.Unlock()
	p, err := c.fetchDeviceCode(ctx)
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	l := i18n.From(ctx)
	prompt := p.prompt(l, "")
	c.mu.Lock()
	if wasDevice && c.source != SourceDevice {
		c.mu.Unlock()
		return chooseDevicePrompt(l), nil
	}
	c.pending = &p
	c.mu.Unlock()
	return prompt, nil
}

// pendingPromptLocked reports whether p is still the active device login under c.mu, returning either its prompt or a
// non-completing prompt reflecting the current state.
func (c *Connector) pendingPromptLocked(l i18n.Lang, p *devicePending) (connectorwire.Prompt, bool) {
	if c.source != SourceDevice {
		return chooseDevicePrompt(l), false
	}
	if c.pending != p {
		if c.pending != nil {
			return c.pending.prompt(l, ""), false
		}
		return connectorwire.Prompt{Step: "device", Error: notSignedIn}, false
	}
	return p.prompt(l, ""), true
}

// pollDevice asks GitHub once whether the user has entered the code; the same step while not yet.
func (c *Connector) pollDevice(ctx context.Context) (connectorwire.Prompt, error) {
	l := i18n.From(ctx)
	c.mu.Lock()
	if c.source != SourceDevice {
		c.mu.Unlock()
		return chooseDevicePrompt(l), nil
	}
	p := c.pending
	c.mu.Unlock()
	if p == nil {
		return c.startDevice(ctx)
	}
	if time.Now().After(p.expires) {
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.code_expired"))
	}
	var r struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Interval    int    `json:"interval"`
	}
	err := c.postForm(ctx, "/login/oauth/access_token", url.Values{"client_id": {ghCLIClientID}, "device_code": {p.code},
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}}, &r)
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	switch {
	case r.AccessToken != "":
	case r.Error == "authorization_pending":
		c.mu.Lock()
		prompt, _ := c.pendingPromptLocked(l, p)
		c.mu.Unlock()
		return prompt, nil
	case r.Error == "slow_down":
		c.mu.Lock()
		if c.source == SourceDevice && c.pending == p {
			p.interval = max(r.Interval, p.interval+5)
		}
		prompt, _ := c.pendingPromptLocked(l, p)
		c.mu.Unlock()
		return prompt, nil
	case r.Error == "expired_token":
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.code_expired"))
	case r.Error == "access_denied":
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.access_denied"))
	default:
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.not_authorized", i18n.Args{"reason": i18n.Verbatim(r.Error)}))
	}
	err = c.updateDevice(ctx, func(d *deviceLogin) error {
		if c.source != SourceDevice || c.pending != p {
			return errDeviceLoginStale
		}
		d.Token = r.AccessToken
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
	cred := c.newCredential(r.AccessToken)
	c.pending = nil
	c.mu.Unlock()
	c.check(ctx)
	c.mu.Lock()
	if c.source != SourceDevice {
		c.mu.Unlock()
		return chooseDevicePrompt(l), nil
	}
	if c.acct.cred != cred {
		c.mu.Unlock()
		return connectorwire.Prompt{Step: "device", Error: notSignedIn}, nil
	}
	c.mu.Unlock()
	st := c.Status(ctx)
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
	c.pending = &next
	c.mu.Unlock()
	return next.prompt(l, why), nil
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
	if c.source == SourceDevice {
		c.newCredential("")
	}
	c.pending = nil
	// With the token in memory, in one step: a read between the two would take the kept one for a new sign-in and
	// put it back (tokenNow).
	c.dev.Token = ""
	c.devGen++
	c.mu.Unlock()
	if !had {
		return nil
	}
	return c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "" })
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
