// Package inboxjob collects the Inbox in the extension (docs/extensions/lark-migration.md "The Inbox in the extension").
// The host says how to read, in the config record. Without one nothing here runs lark-cli or writes.
//
//persona:layer application
package inboxjob

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/inboxread"
	larkwire "github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkcli"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
)

// ConnectorID is the contribution. It is in no item: those keep the names the built-in connector gives them.
const ConnectorID = "larkinbox"

const (
	firstRound = 30 * time.Second // a host that has just started has more pressing things to do
	idleEvery  = time.Minute      // between looks for a config
)

// Config is what the host decides about the collection.
type Config = larkwire.InboxConfig

// Host is what the collection asks of the host (*ext.Hub).
type Host interface {
	syncstore.Records
	ConnectorChanged(contribution, scope string) error
}

var (
	errRetired = errors.New("the Inbox settings changed")
	errAccount = errors.New("another Lark account is signed in")
)

// Job is the extension's one collection.
type Job struct {
	host Host
	now  func() time.Time

	mu        sync.Mutex
	collector *inboxread.Collector // nil without a config
	reader    *larkcli.Runner      // the collector's
	revision  int64                // of the config the collector was made from
	account   string               // whose messages the collector has (Account); empty until somebody is signed in
	untold    bool                 // the host has not heard that the collector is another one
	failed    error                // the last round's
}

func New(now func() time.Time) *Job { return &Job{now: now} }

// Use is called once, before anything else.
func (j *Job) Use(host Host) { j.host = host }

// Loop collects until ctx ends.
func (j *Job) Loop(ctx context.Context) {
	next := time.NewTimer(firstRound)
	defer next.Stop()
	said := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-next.C:
		}
		err := j.Round(ctx)
		if ctx.Err() != nil {
			return
		}
		text := ""
		if err != nil {
			text = err.Error()
		}
		if text != "" && text != said { // a lasting failure is one line, not one a minute
			log.Printf("lark inbox: %s", text)
		}
		said = text
		wait := idleEvery
		if c := j.current(); c != nil {
			wait = c.Interval()
		}
		next.Reset(wait)
	}
}

// Round reads the config and polls once under it. Without a config that can be read nothing is collected or shown.
func (j *Job) Round(ctx context.Context) error {
	c, err := j.prepare(ctx)
	moved := false
	if c != nil && err == nil {
		moved, err = c.Poll(ctx)
		// Not every read reports why it failed, and a commit is refused with an error of the host's.
		if gone := j.confirm(ctx, j.revision); gone != nil {
			err = gone
		}
		if errors.Is(err, errAccount) {
			j.retire(j.revision)
		}
	}
	if errors.Is(err, errRetired) || errors.Is(err, errAccount) {
		moved, err = false, nil // the next round has the new settings, or the new account
	}
	j.mu.Lock()
	j.failed = err
	tell := moved || j.untold && (j.collector == nil || err == nil)
	j.untold = j.untold && !tell
	j.mu.Unlock()
	if tell {
		err = errors.Join(err, j.host.ConnectorChanged(ConnectorID, wire.ConnectorScopeInbox))
	}
	return err
}

// prepare gives the collector for the config and the account as they are now, nil without a config.
func (j *Job) prepare(ctx context.Context) (*inboxread.Collector, error) {
	cfg, revision, err := readConfig(ctx, j.host)
	if err != nil || revision == 0 {
		j.replace(nil, nil, 0, "")
		return nil, err
	}
	c, reader := j.current(), j.reader
	if c == nil || revision != j.revision {
		j.retire(j.revision) // before anything else is asked under the new settings
		c, reader = nil, j.read(cfg, revision)
	}
	auth, err := reader.FreshAuthStatus(ctx)
	if err != nil {
		if c == nil {
			j.replace(nil, nil, 0, "")
		}
		return c, err
	}
	account := Account(auth)
	if c != nil && (account == "" || account == j.account) {
		return c, nil // nobody signed in says nothing about who comes next: the poll hides what there is
	}
	if c != nil {
		reader = j.read(cfg, revision) // what the old one remembers of chats is the other account's
	}
	if c, err = j.collect(cfg, revision, reader, account); err != nil {
		j.replace(nil, nil, 0, "")
		return nil, err
	}
	j.replace(c, reader, revision, account)
	return c, nil
}

func (j *Job) replace(c *inboxread.Collector, reader *larkcli.Runner, revision int64, account string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.untold = j.untold || j.collector != nil || c != nil
	j.collector, j.reader, j.revision, j.account = c, reader, revision, account
}

// confirm reads the config again. What was collected under another one, or under one that can no longer be read, is
// neither shown nor kept from that moment on.
func (j *Job) confirm(ctx context.Context, revision int64) error {
	_, now, err := readConfig(ctx, j.host)
	if err == nil && now == revision {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	j.retire(revision)
	if err == nil {
		err = errRetired
	}
	return err
}

// retire withdraws the collector of a config, and with it everything it handed over.
func (j *Job) retire(revision int64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.collector != nil && j.revision == revision {
		j.collector, j.untold = nil, true
	}
}

// Account names whose messages a sign-in reads: the cloud, its app and the user. It is empty while nobody is signed in.
func Account(auth larkcli.AuthStatus) string {
	if !auth.LoggedIn || auth.OpenID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(auth.Brand + "/" + auth.AppID + "/" + auth.OpenID))
	return hex.EncodeToString(sum[:16])
}

func (j *Job) read(cfg Config, revision int64) *larkcli.Runner {
	return larkcli.New(larkcli.Config{Bin: cfg.CLI, Now: j.now, ResolveProfile: func(ctx context.Context) (string, error) {
		// Every read asks again: what a chat may be read for can have changed since the round began.
		return cfg.Profile, j.confirm(ctx, revision)
	}})
}

func (j *Job) collect(cfg Config, revision int64, reader *larkcli.Runner, account string) (*inboxread.Collector, error) {
	c := inboxread.New(reader, j.now)
	c.Serve(func(context.Context) string { return cfg.Lang }, func(context.Context) string { return cfg.OwnApp })
	c.SetPollInterval(time.Duration(cfg.PollSeconds) * time.Second)
	c.SetPageLimit(cfg.PageLimit)
	if err := c.SetManagedInboxVisibility(cfg.ExcludeChats, cfg.ExcludeDirectChats); err != nil {
		return nil, err
	}
	options, err := json.Marshal(cfg.Options)
	if err == nil {
		err = c.SetOptions(options)
	}
	if err != nil {
		return nil, err
	}
	c.SetOncallTrustedSources(cfg.OncallSenders, cfg.OncallChats)
	c.SetInboxSource(cfg.Prefer, func(context.Context) bool { return cfg.Gateway })
	c.SetStateStore(&records{host: j.host, config: revision, account: account, signedIn: func(ctx context.Context) (string, error) {
		auth, err := reader.FreshAuthStatus(ctx)
		return Account(auth), err
	}})
	return c, nil
}

func (j *Job) current() *inboxread.Collector {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.collector
}

// Handler answers the host for the connector, from memory.
func (j *Job) Handler() ext.Handler {
	return ext.Methods{
		"status": ext.Method(j.status),
		"inbox.collect": ext.Method(func(ctx context.Context, _ wire.ConnectorParams) (out wire.ConnectorCollectResult, err error) {
			if c := j.current(); c != nil {
				out.Things, err = c.Collect(ctx)
			}
			return out, err
		}),
	}.For(ConnectorID)
}

func (j *Job) status(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorStatus, error) {
	j.mu.Lock()
	c, failed := j.collector, j.failed
	j.mu.Unlock()
	out := wire.ConnectorStatus{State: wire.ConnectorStateNotConfigured, Via: "lark-cli"}
	if c != nil {
		out.State, out.Error, out.MissingScopes = wire.ConnectorStateOk, c.Warning(ctx), c.MissingScopes()
		if c.Known() == nil {
			out.State = wire.ConnectorStateStarting // before the first round, or another source has the Inbox
		}
	}
	switch {
	case failed == nil:
	case larkcli.SignedOut(larkcli.KindOf(failed)):
		out.State = wire.ConnectorStateNotSignedIn
	default:
		out.State = wire.ConnectorStateError
		out.MissingScopes = append(out.MissingScopes, larkcli.MissingScopes(failed)...)
	}
	return out, nil
}

func readConfig(ctx context.Context, host Host) (cfg Config, revision int64, err error) {
	got, err := host.RecordsGet(ctx, wire.RecordsGetParams{Collection: Collection, Keys: []string{configKey}})
	if err != nil || len(got.Results) == 0 || !got.Results[0].Found || got.Results[0].Record == nil {
		return cfg, 0, err
	}
	data, revision, err := decode(*got.Results[0].Record)
	if err == nil {
		err = json.Unmarshal(data, &cfg)
	}
	if err != nil {
		return cfg, 0, fmt.Errorf("the Inbox settings: %w", err)
	}
	return cfg, revision, nil
}
