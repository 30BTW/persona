// Package kbhistory retains the original installation for marketplace handoff.
// It never accepts import work.
//
//persona:layer application
package kbhistory

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed manifest.json
var Manifest []byte

//go:embed locales/en.json
var english []byte

//go:embed locales/zh-Hans.json
var chinese []byte

//go:embed locales/ja.json
var japanese []byte

var Locales = map[string][]byte{"en": english, "zh-Hans": chinese, "ja": japanese}

func program() ext.Program {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /step", func(out http.ResponseWriter, _ *http.Request) {
		out.WriteHeader(http.StatusUpgradeRequired)
	})
	return ext.Program{ID: "knowledge-history", Version: "1.0.0", Manifest: Manifest, HTTP: mux}
}

func Run(ctx context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(Manifest)
		return err
	}
	program := program()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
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
