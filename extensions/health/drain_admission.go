package main

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// errHealthDraining answers a model's tool call; people get healthDraining's words.
var errHealthDraining = &ext.Error{Code: "unavailable", Message: "Health is draining for package replacement"}

func healthDraining(lang string) error {
	return &ext.Error{Code: errHealthDraining.Code, Message: text(lang, "compat.error.unavailable")}
}

func (svc *service) admitRender(next func(context.Context, *ext.UIRequest) (*wire.View, error)) func(context.Context, *ext.UIRequest) (*wire.View, error) {
	return func(ctx context.Context, req *ext.UIRequest) (*wire.View, error) {
		finish, ok := svc.business.Begin()
		if !ok {
			return nil, healthDraining(svc.language(req))
		}
		defer finish()
		return next(ctx, req)
	}
}

func (svc *service) admitAction(next func(context.Context, *ext.UIRequest) (*wire.ActionResult, error)) func(context.Context, *ext.UIRequest) (*wire.ActionResult, error) {
	return func(ctx context.Context, req *ext.UIRequest) (*wire.ActionResult, error) {
		finish, ok := svc.business.Begin()
		if !ok {
			return nil, healthDraining(svc.language(req))
		}
		defer finish()
		return next(ctx, req)
	}
}

func (svc *service) admitHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		finish, ok := svc.business.Begin()
		if !ok {
			compatWriteError(w, http.StatusServiceUnavailable, "unavailable", compatMessage(svc.compatLanguage(r), "compat.error.unavailable"))
			return
		}
		defer finish()
		next.ServeHTTP(w, r)
	})
}

func (svc *service) admitMCP(next func(context.Context, json.RawMessage) (any, error)) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		finish, ok := svc.business.Begin()
		if !ok {
			return nil, errHealthDraining
		}
		defer finish()
		return next(ctx, raw)
	}
}

func combineDrain(loop, business wire.DrainResult) wire.DrainResult {
	return wire.DrainResult{
		Drained:       loop.Drained && business.Drained,
		SafeToCutover: loop.SafeToCutover && business.SafeToCutover,
		Resumed:       loop.Resumed || business.Resumed,
	}
}

func (svc *service) handleDrain(ctx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
	if !svc.drainEnabledNow() {
		return wire.DrainResult{}, errUnknownDrain
	}
	gate := svc.business.Handler()
	switch req.Action {
	case wire.DrainActionDrain:
		svc.drainMu.Lock()
		business, err := gate(ctx, req)
		if err != nil {
			svc.drainMu.Unlock()
			return wire.DrainResult{}, err
		}
		loop := svc.pauseBackground()
		svc.drainMu.Unlock()
		return combineDrain(loop, business), nil
	case wire.DrainActionStatus:
		svc.drainMu.Lock()
		business, err := gate(ctx, req)
		if err != nil {
			svc.drainMu.Unlock()
			return wire.DrainResult{}, err
		}
		loop := svc.drainResult(false)
		svc.drainMu.Unlock()
		return combineDrain(loop, business), nil
	case wire.DrainActionResume:
		return svc.resumeDrain(ctx, gate, req)
	default:
		return wire.DrainResult{}, errInvalidDrain
	}
}
