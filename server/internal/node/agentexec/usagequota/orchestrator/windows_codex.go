package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	codexUsagePollParallel = 4
	codexUsagePollTimeout  = 5 * time.Second // each home, including app-server startup
)

// CodexAppSession is the JSON-RPC session the Codex app-server port opens.
type CodexAppSession interface {
	Call(ctx context.Context, method string, params any, out any) error
	Close() error
}

// collectCodexAppUsage prefers an official snapshot over the corresponding rollout. Each home has its own deadline,
// so an unavailable app-server cannot consume the other homes' time. Keep the number of short-lived processes bounded.
func (w *Windows) collectCodexAppUsage(ctx context.Context, lookup func() (string, error), homes []string, found map[string]proto.UsageNodeAccount) {
	if lookup == nil || w.ports.startCodexApp == nil {
		return
	}
	cli, err := lookup()
	if err != nil {
		return
	}
	proxyEnv := w.codexUsageProxyEnv(ctx)
	var reads errgroup.Group
	reads.SetLimit(codexUsagePollParallel)
	accounts := make([]proto.UsageNodeAccount, len(homes))
	for i, home := range homes {
		if ctx.Err() != nil {
			break
		}
		if info, err := os.Stat(home); err != nil || !info.IsDir() {
			continue // starting Codex here would create an unused home
		}
		reads.Go(func() error {
			readCtx, cancel := context.WithTimeout(ctx, codexUsagePollTimeout)
			defer cancel()
			accounts[i] = w.readCodexAppUsageWithEnv(readCtx, cli, home, proxyEnv)
			return nil
		})
	}
	_ = reads.Wait()
	for _, account := range accounts {
		if len(account.Windows) > 0 || account.Balance != nil {
			found["codex:"+account.SourceKey] = account
		}
	}
}

func (w *Windows) codexUsageProxyEnv(ctx context.Context) []string {
	if w.ports.codexProxyEnv == nil {
		return nil
	}
	return w.ports.codexProxyEnv(ctx)
}

// readCodexAppUsageWithEnv asks only for usage metadata. The CLI manages its own login. In particular, the account
// ID comes from the very same response as the windows, so changing the signed-in account never relabels a rollout.
func (w *Windows) readCodexAppUsageWithEnv(ctx context.Context, cli, home string, env []string) proto.UsageNodeAccount {
	app, err := w.ports.startCodexApp(ctx, cli, home, os.TempDir(), env)
	if err != nil {
		return proto.UsageNodeAccount{}
	}
	defer app.Close()
	var raw json.RawMessage
	params := map[string]bool{"excludeResetCreditDetails": true}
	if err := app.Call(ctx, "account/rateLimits/read", params, &raw); err != nil {
		return proto.UsageNodeAccount{}
	}
	account, _ := usagequota.ParseCodexAppRateLimits(
		raw,
		usagequota.HashKey(w.realPath(home)),
		func(accountID string) string { return CodexUsageAccountLabel(home, accountID) },
		time.Now(),
	)
	return account
}
