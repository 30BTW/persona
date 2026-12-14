package imessage

import (
	"context"
	"errors"

	"github.com/nwverse/persona/sdk/go/ext"
	standard "github.com/nwverse/persona/server/extensions/imessage"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

const (
	ID           = imessagewire.ID
	KeepContacts = imessagewire.KeepContacts
	KeepAll      = imessagewire.KeepAll
)

type (
	Config = imessagewire.Config
	Caller = imessagewire.Caller
	Detail = imessagewire.Detail
)

var (
	ErrOffline      = imessagewire.ErrOffline
	ErrNodeTooOld   = imessagewire.ErrNodeTooOld
	ErrNoPermission = imessagewire.ErrNoPermission
	ErrNoChat       = imessagewire.ErrNoChat
)

// Remote adapts the standard connector to the in-process SPI. Owner pages
// use the host's caller directly so route errors retain their identity.
type Remote struct {
	*standard.Remote
	imessagewire.OwnerPages
}

func NewRemote(cfg Config, machine string, call Caller) *Remote {
	c := standard.NewRemote(cfg.Machine, machine, func(ctx context.Context, method string, params, out any) error {
		return readerError(call(ctx, method, params, out))
	})
	return &Remote{Remote: c, OwnerPages: imessagewire.NewOwnerPages(call, c.Refresh)}
}

func readerError(err error) error {
	var code string
	switch {
	case errors.Is(err, ErrOffline):
		code = "offline"
	case errors.Is(err, ErrNodeTooOld):
		code = "node_too_old"
	case errors.Is(err, ErrNoPermission):
		code = "no_permission"
	case errors.Is(err, ErrNoChat):
		code = "no_chat"
	default:
		return err
	}
	return &ext.Error{Code: code, Message: err.Error()}
}

func Provider(cfg Config, machine string, call Caller) imessagewire.Remote {
	return NewRemote(cfg, machine, call)
}

func (c *Remote) BuiltinIMessage() {}

func (c *Remote) Explain(err error) string { return c.Remote.Explain(readerError(err)) }

func (c *Remote) Manifest() connectorwire.Manifest {
	m := standard.ConnectorManifest()
	out := connectorwire.Manifest{Kinds: m.Kinds}
	for _, cap := range m.Capabilities {
		out.Capabilities = append(out.Capabilities, connectorwire.Capability(cap))
	}
	return out
}

func (c *Remote) Status(ctx context.Context) connectorwire.Status {
	s := c.Remote.Status(ctx)
	return connectorwire.Status{State: s.State, Error: s.Error, Account: s.Account, Via: s.Via, Guide: s.Guide, LastSync: s.LastSync}
}

func (c *Remote) Detail(_ context.Context) Detail {
	s, via := c.ReaderStatus()
	return Detail{Machine: s.Account, Status: s.State, Error: s.Error, Guide: s.Guide, Via: via, AI: c.AI()}
}
