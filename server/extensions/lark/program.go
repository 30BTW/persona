// Package larkext is the Lark extension that will take over from the built-in Lark module
// (docs/extensions/lark-migration.md "Moving to a standalone extension"). It is a candidate that no host registers: it
// reports that it is not enabled, trades the app's tokens when the host asks (tokens.go), and reads the accounts the host
// hands it (syncjob), of which there are none. The packages below it are the rules it shares with the module.
//
//persona:layer application
package larkext

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncjob"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

const statusPage = "status"

//go:embed manifest.json
var Manifest []byte

//go:embed locales/messages
var messages embed.FS

func Program() ext.Program { return program(newTokenSource()) }

func program(tokens *tokenSource) ext.Program {
	sync := syncjob.New(tokens, tokens.now)
	return ext.Program{ID: "lark", Version: "0.1.0", Manifest: Manifest, Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
		if err := tokens.start(ctx, init, hub); err != nil {
			return nil, err
		}
		sync.Use(hub)
		sync.ConfigureSites(*siteConfig(init))
		go sync.Loop(ctx)
		return nil, nil
	}, Namespaces: map[string]ext.Handler{tokensNamespace: tokens.handler(), ext.ConnectorNamespace: sync.Handler()}, UI: map[string]ext.Page{
		statusPage: {Render: func(_ context.Context, request *ext.UIRequest) (*wire.View, error) {
			return &wire.View{Title: "Lark", Sections: []wire.Section{{Items: []wire.Component{
				{Type: wire.ComponentText, Text: status(request.Locale)},
			}}}}, nil
		}},
	}}
}

// A clean extension environment has no access to the built-in reader's site variables.
func siteConfig(init *ext.Init) *syncread.SiteConfig {
	var cfg syncread.SiteConfig
	if err := init.Config(&cfg); err != nil {
		// Discard partially decoded fields, including a missing deny list.
		return &syncread.SiteConfig{}
	}
	return &cfg
}

// Run serves the program as a subcommand of the binaries that bundle it.
func Run(ctx context.Context, _ string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := ext.Serve(ctx, os.Stdin, os.Stdout, Program()); !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func status(locale string) string {
	lang := "en"
	switch {
	case strings.HasPrefix(locale, "zh"):
		lang = "zh-Hans"
	case strings.HasPrefix(locale, "ja"):
		lang = "ja"
	}
	var text struct {
		NotEnabled string `json:"not_enabled"`
	}
	raw, err := messages.ReadFile("locales/messages/" + lang + ".json")
	if err == nil {
		err = json.Unmarshal(raw, &text)
	}
	if err != nil {
		panic(err) // embedded at build time
	}
	return text.NotEnabled
}
