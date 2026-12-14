package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// Where the token comes from (docs/extensions/connectors.md "Login supports"): one computer's gh login, which the user picks in the app
// (hub.json's github.auth.from_machine is only the default), or the device flow (login.go), which needs no computer.
// Choosing one leaves the other: there is no separate signing out.

var errNoDeviceLogin = errors.New("not signed in with the device flow")

// Source is where the token comes from now.
func (c *Connector) Source() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acct.Source()
}

// MachineID is the computer whose gh login is read ("" with the device flow).
func (c *Connector) MachineID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acct.Machine()
}

// UseMachine reads the token of machine id (its display name for messages) through fetch from now on; the device
// flow's token is forgotten.
func (c *Connector) UseMachine(ctx context.Context, id, name string, fetch TokenSource) {
	c.mu.Lock()
	c.acct.Choose(gh.AuthSource{Source: SourceMachine, Machine: id})
	c.machine, c.fetch = name, fetch
	c.pending = nil
	c.scopes, c.scopesKnown = nil, false
	c.status = statusWaiting("正在读取 " + name + " 上的 gh 登录…")
	c.mu.Unlock()
	_ = c.forgetDevice(ctx)
	c.kickCheck()
}

// UseDevice signs in with the device flow from now on (no computer's login is read).
func (c *Connector) UseDevice() {
	c.mu.Lock()
	changed := c.acct.Source() != SourceDevice
	c.acct.Choose(gh.AuthSource{Source: SourceDevice})
	c.machine, c.fetch = "", nil
	c.scopes, c.scopesKnown = nil, false
	if changed {
		c.status = statusWaiting(notSignedIn)
		c.status.Reason = connectorwire.ReasonNeverConfigured
	}
	c.mu.Unlock()
	c.kickCheck()
}

func (c *Connector) kickCheck() {
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

// MissingScopes are the scopes a token lacks (granted: X-OAuth-Scopes) and what goes wrong for it. repo covers
// everything the connector does — reading private repositories' PRs, issues, comments, checks and CI logs, searching,
// commenting and reviewing — and notifications; without it, notifications alone keeps the inbox.
func MissingScopes(granted []string) []RequiredScope {
	repo, public, notifications := gh.ScopeCoverage(granted)
	if repo {
		return nil
	}
	write := "评论和 review 发不了"
	if public {
		write = "评论和 review 只能发到公开仓库"
	}
	out := []RequiredScope{{Scope: "repo", Affects: []string{"私有仓库的 PR、issue、评论、代码搜索读不到", "私有仓库的 CI 失败和日志读不到", write}}}
	if !notifications {
		out = append(out, RequiredScope{Scope: "notifications", Affects: []string{"收件箱收不到 GitHub 的通知"}})
	}
	return out
}

// MissingScopes is MissingScopes(granted), for the extension manager (githubwire.Connector).
func (c *Connector) MissingScopes(granted []string) []RequiredScope { return MissingScopes(granted) }

// Scopes are what the token in use may do; known is false until GitHub said (or for tokens it says nothing for, such
// as fine-grained ones).
func (c *Connector) Scopes() (scopes []string, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.scopes), c.scopesKnown
}

// Probe asks a computer for its gh login (fetch) and GitHub who it is and what it may do; the token goes nowhere.
func (c *Connector) Probe(ctx context.Context, fetch TokenSource) MachineLogin {
	tok, err := fetch(ctx, gh.Host(c.cfg.Auth.Host))
	switch {
	case errors.Is(err, ErrOffline), errors.Is(err, ErrNoMachine):
		return MachineLogin{State: "offline"}
	case errors.Is(err, ErrNoGh):
		return MachineLogin{State: "no_gh"}
	case errors.Is(err, ErrNodeTooOld):
		return MachineLogin{State: "too_old"}
	case errors.Is(err, ErrNotSignedIn):
		return MachineLogin{State: "not_signed_in"}
	case err != nil:
		return MachineLogin{State: "error", Error: Scrub(err.Error())}
	}
	resp, err := c.send(ctx, http.MethodGet, "/user", nil, nil, tok)
	if err != nil {
		return MachineLogin{State: "error", Error: Scrub(err.Error())}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return MachineLogin{State: "not_signed_in"}
	}
	var u struct {
		Login string `json:"login"`
	}
	if resp.StatusCode >= 300 || decodeJSON(resp, &u) != nil {
		return MachineLogin{State: "error", Error: resp.Status}
	}
	m := MachineLogin{State: "signed_in", Account: u.Login}
	if scopes, known := gh.ScopesOf(resp.Header); known {
		m.Scopes, m.Missing = scopes, MissingScopes(scopes)
	}
	return m
}

func statusWaiting(why string) connectorwire.Status {
	return connectorwire.Status{State: connectorwire.StateNotSignedIn, Error: why}
}

func decodeJSON(resp *http.Response, out any) error {
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
