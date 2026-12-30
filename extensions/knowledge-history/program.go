package main

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed l10n/en.json
var english []byte

//go:embed l10n/zh-Hans.json
var chinese []byte

//go:embed l10n/ja.json
var japanese []byte

var Locales = map[string][]byte{"en": english, "zh-Hans": chinese, "ja": japanese}

func program(ctx context.Context) ext.Program {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /step", (&rounds{root: ctx, run: runEngine}).serve)
	return ext.Program{ID: "knowledge-history", Version: version, Manifest: manifest, HTTP: mux}
}

func Run(ctx context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(manifest)
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	program := program(ctx)
	serveHTTP, err := ext.BindHTTP(ctx, ext.Env().Socket, program.HTTP)
	if err != nil {
		return err
	}
	httpDone := make(chan error, 1)
	go func() {
		httpDone <- serveHTTP()
		stop()
	}()
	rpcDone := make(chan error, 1)
	go func() { rpcDone <- ext.Serve(ctx, os.Stdin, os.Stdout, program) }()
	select {
	case <-ctx.Done():
	case err = <-rpcDone:
		if errors.Is(err, io.EOF) {
			err = nil
		}
	}
	stop()
	return errors.Join(err, <-httpDone)
}
