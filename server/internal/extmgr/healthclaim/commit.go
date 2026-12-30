// Package healthclaim holds the steps and rules of an owner's Health claim that need no extension manager.
//
//persona:layer application
package healthclaim

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
)

// Commit commits the claim. The request whose claim moved the ownership, and only that one, turns the claimed module's
// switch on, because the owner claims Health to use it, calls tell, which reports the module's flags and tools again, and
// then starts the program: it can work only with the claim and the switch in place. The guidance is start's. Another
// request with the same claim succeeds and changes nothing, and one that failed changes nothing whatever the others did.
// Only the claim itself can fail: a switch that was not saved is logged, and start finds it off.
func Commit(ctx context.Context, module string, claim func(context.Context) (_ db.HealthAuthority, first bool, _ error),
	enable func(context.Context, string) error, logf func(string, ...any), start func(context.Context) []string,
	tell ...func()) (_ db.HealthAuthority, guidance []string, _ error) {
	authority, first, err := claim(ctx)
	if err != nil || !first {
		return authority, nil, err
	}
	ctx = context.WithoutCancel(ctx) // a committed claim is finished even when the caller has gone
	if enable != nil {
		if err := enable(ctx, module); err != nil {
			logf("health claim: the switch of module %s could not be turned on: %v", module, err)
		}
	}
	for _, f := range tell { // also when the switch was on already: the flags follow the ownership too
		if f != nil {
			f()
		}
	}
	return authority, start(ctx), nil
}
