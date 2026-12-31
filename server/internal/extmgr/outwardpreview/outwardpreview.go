// Package outwardpreview reads an outward connector send's summary and canonical preview through the
// generic actions.describe seam, so extension-specific preview glue stays out of the manager.
//
//persona:layer library
package outwardpreview

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type invoker interface {
	Invoke(context.Context, string, any, any) error
}

type summarizer interface {
	SendSummary(json.RawMessage) (string, error)
}

// DescribeApproval reads a connector send's summary and optional canonical preview through the
// generic actions.describe RPC when the client exposes Invoke, else through SendSummary.
func DescribeApproval(ctx context.Context, client any, act connector.Action, contribution, name string, args json.RawMessage) (connector.Action, string, error) {
	if inv, ok := client.(invoker); ok {
		var out struct {
			Summary string                        `json:"summary"`
			Preview *proto.ApprovalMessagePreview `json:"preview,omitempty"`
		}
		in := struct {
			wire.ConnectorCallParams
			Language string
		}{wire.ConnectorCallParams{Contribution: contribution, Name: name, Args: args}, string(i18n.From(ctx))}
		err := inv.Invoke(ctx, "actions.describe", in, &out)
		act.Preview = out.Preview
		return act, out.Summary, err
	}
	if s, ok := client.(summarizer); ok {
		summary, err := s.SendSummary(args)
		return act, summary, err
	}
	return act, "", errors.New("connector does not support actions.describe")
}
