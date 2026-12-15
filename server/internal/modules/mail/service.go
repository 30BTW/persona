package mail

import (
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/nwverse/persona/server/extensions/mail/program"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type (
	Records    = mailwire.Records
	AccountRow = mailwire.AccountRow
)

// Open imports the legacy sealed file when the connector first loads its accounts.
// With a hosted runtime the bridge never opens accounts or runs a sweeper.
func Open(cfg mailwire.Config) (mailwire.Service, error) {
	st, err := openStore(cfg.DataDir, cfg.SecretKey, cfg.Store)
	if err != nil {
		return nil, err
	}
	if cfg.Runtime != nil {
		return cfg.Runtime, nil
	}
	s, err := program.Open(cfg.DataDir, cfg.Store, st.box)
	if err != nil {
		return nil, err
	}
	s.SetGoogleClientID(cfg.GoogleClientID)
	s.SetMicrosoft(cfg.MicrosoftClientID, cfg.MicrosoftRedirect)
	if err := s.SetGoogleProxy(cfg.GoogleProxy); err != nil {
		s.Close()
		return nil, err
	}
	return &Service{s}, nil
}

// Service adapts the program to callers that supply a Records fixture directly.
type Service struct{ *program.Service }

func New(dir string, store mailwire.Store) (mailwire.Service, error) {
	return Open(mailwire.Config{DataDir: dir, SecretKey: filepath.Join(dir, "secret.key"), Store: store})
}

func (*Service) Tools() []proto.Tool {
	var tools []proto.Tool
	for _, t := range (*program.Service)(nil).Tools() {
		tools = append(tools, proto.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return tools
}

type approvalFunc = func(context.Context, string, json.RawMessage) bool

func (s *Service) Call(ctx context.Context, name string, args json.RawMessage, approve approvalFunc) proto.ToolResult {
	result, _ := s.CallRef(ctx, name, args, approve)
	return result
}

func (s *Service) CallRef(ctx context.Context, name string, args json.RawMessage, approve approvalFunc) (proto.ToolResult, string) {
	r, ref := s.Service.CallRef(program.WithLanguage(ctx, string(i18n.From(ctx))), name, args, approve)
	return proto.TextResult(r.Content[0].Text, r.IsError), ref
}

func (s *Service) CallApprovedSend(ctx context.Context, args json.RawMessage, approve approvalFunc) (proto.ToolResult, string) {
	r, ref := s.Service.CallApprovedSend(program.WithLanguage(ctx, string(i18n.From(ctx))), args, approve)
	return proto.TextResult(r.Content[0].Text, r.IsError), ref
}

func (s *Service) PrepareMove(ctx context.Context, args json.RawMessage) (string, mailwire.PreparedMove, error) {
	return s.Service.PrepareMove(program.WithLanguage(ctx, string(i18n.From(ctx))), args)
}
