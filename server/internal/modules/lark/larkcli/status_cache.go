package larkcli

import (
	"context"
	"encoding/json"
	"errors"

	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

// Version always checks the host's profile gate, even for a cache hit.
func (r *Runner) Version(ctx context.Context) (string, error) {
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return "", err
	}
	version, err := cli.ReadVersion(ctx, r.cache, r.binary, func(ctx context.Context) ([]byte, error) {
		return r.executeProfile(ctx, profile, []string{"--version"}, outputVersion, "", nil)
	})
	return version, cacheError(err)
}

func (r *Runner) AuthStatus(ctx context.Context) (AuthStatus, error) { return r.authStatus(ctx, false) }

func (r *Runner) FreshAuthStatus(ctx context.Context) (AuthStatus, error) {
	return r.authStatus(ctx, true)
}

func (r *Runner) authStatus(ctx context.Context, live bool) (AuthStatus, error) {
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return AuthStatus{}, err
	}
	out, err := cli.ReadAuth(ctx, r.cache, profile, live, func(ctx context.Context) ([]byte, error) {
		return r.executeProfile(ctx, profile, []string{"auth", "status"}, outputAuth, "", nil)
	})
	if err != nil {
		return AuthStatus{}, cacheError(err)
	}
	var raw authStatusWire
	if err := json.Unmarshal(out, &raw); err != nil {
		return AuthStatus{}, cliError(KindOther, errors.New("invalid auth status JSON"))
	}
	return raw.result(r.now()), nil
}

func cacheError(err error) error {
	if err == nil {
		return nil
	}
	var failure *Error
	if errors.As(err, &failure) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return cliError(KindTimeout, err)
	}
	return cliError(KindOther, err)
}

func (r *Runner) invalidateAuth() { cli.Invalidate(r.cache) }

func signedOut(kind ErrorKind) bool { return kind == KindNotLoggedIn || kind == KindExpired }
