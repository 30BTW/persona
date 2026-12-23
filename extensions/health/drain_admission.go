package main

import (
	"context"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var errHealthDraining = &ext.Error{Code: "unavailable", Message: "Health is draining for package replacement"}

func (svc *service) admitRender(next func(context.Context, *ext.UIRequest) (*wire.View, error)) func(context.Context, *ext.UIRequest) (*wire.View, error) {
	return func(ctx context.Context, req *ext.UIRequest) (*wire.View, error) {
		finish, ok := svc.business.Begin()
		if !ok {
			return nil, errHealthDraining
		}
		defer finish()
		return next(ctx, req)
	}
}

func (svc *service) admitAction(next func(context.Context, *ext.UIRequest) (*wire.ActionResult, error)) func(context.Context, *ext.UIRequest) (*wire.ActionResult, error) {
	return func(ctx context.Context, req *ext.UIRequest) (*wire.ActionResult, error) {
		finish, ok := svc.business.Begin()
		if !ok {
			return nil, errHealthDraining
		}
		defer finish()
		return next(ctx, req)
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
		business, err := gate(ctx, req)
		if err != nil {
			return wire.DrainResult{}, err
		}
		return combineDrain(svc.pauseBackground(), business), nil
	case wire.DrainActionStatus:
		business, err := gate(ctx, req)
		if err != nil {
			return wire.DrainResult{}, err
		}
		return combineDrain(svc.drainResult(false), business), nil
	case wire.DrainActionResume:
		business, err := gate(ctx, req)
		if err != nil {
			return wire.DrainResult{}, err
		}
		loop, err := svc.resumeBackground(ctx)
		if err != nil {
			return wire.DrainResult{}, err
		}
		return combineDrain(loop, business), nil
	default:
		return wire.DrainResult{}, errInvalidDrain
	}
}
