// Package healthclaim holds the steps and rules of an owner's Health claim that need no extension manager.
//
//persona:layer application
package healthclaim

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// Commit commits the claim and then turns the claimed module's switch on: the owner claims Health to use it. After that
// it calls tell, which reports the module's flags and tools again. The durable ownership decides, not claim's error,
// which also reports a committed claim whose runtime did not start; a claim that is not durable changes nothing.
func Commit(ctx context.Context, module string, claim func(context.Context) (db.HealthAuthority, error),
	ownership func(context.Context) (modapi.ModuleOwnership, error), enable func(context.Context, string) error,
	tell ...func()) (db.HealthAuthority, error) {
	authority, claimErr := claim(ctx)
	ctx = context.WithoutCancel(ctx) // a committed claim is finished even when the caller has gone
	owned, err := ownership(ctx)
	if err != nil || owned.State != modapi.ModuleOwnershipClaimed {
		return authority, errors.Join(claimErr, err)
	}
	if enable != nil {
		if err := enable(ctx, module); err != nil {
			claimErr = errors.Join(claimErr, fmt.Errorf("health claimed but its switch could not be turned on: %w", err))
		}
	}
	for _, f := range tell { // also when the switch was on already: the flags follow the ownership too
		if f != nil {
			f()
		}
	}
	return authority, claimErr
}
