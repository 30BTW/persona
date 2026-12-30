// Host-file relay orchestration for extension connectors.
//
//persona:layer library
package sandboxmedia

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Owner resolves the active connector for a tool name.
type Owner interface {
	Owner(string) connector.Connector
}

// SandboxActive reports whether an extension is running in an active sandbox.
type SandboxActive func(context.Context, *extension.Extension) bool

// PrepareCall strips forged commitments and relays declared files for an
// active sandboxed extension. Other calls pass through unchanged.
func PrepareCall(ctx context.Context, lang i18n.Lang, name string, args json.RawMessage,
	owner Owner, fromExtension func(string) bool, reg *extension.Registry, active SandboxActive) (json.RawMessage, error) {
	args = StripCommitment(args)
	if runtime.GOOS != "linux" || owner == nil || fromExtension == nil || reg == nil || active == nil {
		return args, nil
	}
	c := owner.Owner(name)
	if c == nil {
		return args, nil
	}
	declared := c.Manifest().LocalFileArgs
	if len(declared) == 0 || !fromExtension(c.ID()) {
		return args, nil
	}
	p := ProvidingConnector(reg, c.ID())
	if p == nil || !active(ctx, p) {
		return args, nil
	}
	relay, err := Prepare(ctx, reg.DataDir(p.Record.ID), args, setOf(declared))
	if err != nil {
		var refused *ErrRefused
		if errors.As(err, &refused) {
			return args, &MediaError{text: Text(lang, refused.Code())}
		}
		return args, nil
	}
	if relay == nil {
		return args, nil
	}
	return relay.Args(), nil
}

// SweepAll removes stale relay copies for every installed extension.
func SweepAll(reg *extension.Registry) {
	if reg == nil {
		return
	}
	for _, p := range reg.List() {
		Sweep(reg.DataDir(p.Record.ID))
	}
}

// ProvidingConnector finds the installed extension contributing connectorID.
func ProvidingConnector(reg *extension.Registry, connectorID string) *extension.Extension {
	for _, p := range reg.List() {
		if p.Manifest == nil {
			continue
		}
		for _, item := range p.Manifest.Connectors() {
			if item.ID == connectorID {
				return p
			}
		}
	}
	return nil
}

// VerifyCleanup verifies and removes the relay on failure.
func VerifyCleanup(lang i18n.Lang, args json.RawMessage) error {
	if err := VerifyLocalized(lang, args); err != nil {
		Cleanup(args)
		return err
	}
	return nil
}

// CleanupIf removes a relay after a successful definite result.
func CleanupIf(ok bool, args json.RawMessage) {
	if ok {
		Cleanup(args)
	}
}

// HasLocalFiles reports whether args carries a non-empty value for any
// LocalFileArgs parameter declared by the connector owning name.
func HasLocalFiles(owner Owner, name string, args json.RawMessage) bool {
	if owner == nil || len(args) == 0 {
		return false
	}
	c := owner.Owner(name)
	if c == nil || len(c.Manifest().LocalFileArgs) == 0 {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return false
	}
	for _, declared := range c.Manifest().LocalFileArgs {
		for k, raw := range fields {
			if !strings.EqualFold(k, declared) {
				continue
			}
			var single string
			if json.Unmarshal(raw, &single) == nil {
				if strings.TrimSpace(single) != "" {
					return true
				}
				continue
			}
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
				return true
			}
		}
	}
	return false
}

// MediaError is a model-facing refusal that must not open a confirmation card.
type MediaError struct{ text string }

func (e *MediaError) Error() string { return e.text }

func setOf(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}
	return out
}
