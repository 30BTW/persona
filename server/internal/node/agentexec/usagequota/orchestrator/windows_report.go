package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// AcceptRuntimeReport stores a local runtime's subscription snapshot by
// runtime id and, when known, account key. A companion restart updates the
// same account's reading.
func (w *Windows) AcceptRuntimeReport(info RuntimeReport, params []byte, now time.Time) {
	if info.daemon {
		return
	}
	var a proto.UsageAccount
	if json.Unmarshal(params, &a) != nil {
		return
	}
	var required struct {
		AccountKey string `json:"account_key"`
		Windows    []struct {
			UsedPercent *float64 `json:"used_percent"`
		} `json:"windows"`
	}
	// A missing or null number becomes a float64 zero, so check its presence at the raw event boundary too.
	if json.Unmarshal(params, &required) != nil || len(required.Windows) != len(a.Windows) {
		return
	}
	accountKey := strings.TrimSpace(required.AccountKey)
	a.Provider = strings.TrimSpace(a.Provider)
	a.Name = strings.TrimSpace(a.Name)
	a.Plan = strings.TrimSpace(a.Plan)
	a.AccountLabel = usagequota.CleanText(a.AccountLabel, 128)
	if a.Provider == "" || len(a.Provider) > 64 || a.Name == "" || len(a.Name) > 128 || len(a.Plan) > 128 || len(accountKey) > 128 ||
		!SampleValid(a.SampledAt, now) ||
		a.Windows == nil || len(a.Windows) > 32 {
		return
	}
	windows := make([]proto.UsageWindow, 0, len(a.Windows))
	for i, ww := range a.Windows {
		if required.Windows[i].UsedPercent == nil || ww.WindowMinutes <= 0 || len(ww.Model) > 256 {
			return
		}
		ww.Label = proto.WindowLabel(ww.WindowMinutes)
		ww.UsedPercent = usagequota.ClampPercent(ww.UsedPercent)
		if ww.ResetsAt != nil {
			t := ww.ResetsAt.UTC()
			ww.ResetsAt = &t
		}
		windows = append(windows, ww)
	}
	a.ReadingSource = "" // A runtime event is independent of this node's rollout reader.
	a.Windows = usagequota.LiveWindows(windows, now)
	a.SampledAt = a.SampledAt.UTC()

	var origin AgyOrigin
	if info.builtinAgy || info.localAgy {
		for _, pid := range info.workerPIDs {
			if pid <= 1 || origin.Worker() != 0 && origin.Worker() != pid {
				origin = AgyOrigin{}
				break
			}
			origin = AgyOrigin{companion: info.companion, worker: pid}
		}
	}
	isAgy := usagequota.IsAgyUsageProvider(a.Provider)
	isBuiltinAgy := info.runtime == "agy" && isAgy
	if isAgy && accountKey == "" {
		if email := usagequota.AgyUsageEmail(usagequota.AgyUsageLabel(a)); email != "" {
			accountKey = usagequota.AgyAccountKey(email)
		}
	}
	anonymous := isAgy && accountKey == "" && usagequota.AgyUsageLabel(a) == ""
	w.Restore(now)
	w.mu.Lock()
	if w.off {
		w.mu.Unlock()
		return
	}
	accounts := w.copyAccounts()
	var probe *agyIdentity
	inferred := false
	if isBuiltinAgy && anonymous {
		if !w.builtinAgyInferred && usagequota.HasBuiltinAgyNamedOrKeyedEntry(accounts) {
			w.mu.Unlock()
			return
		}
		if len(a.Windows) > 0 && origin.Companion() > 1 {
			cached := w.agyIdentity
			switch {
			case cached == nil || cached.origin != origin || !usagequota.Fresh(cached.at, now, agyStatusCacheTTL):
				probe = &agyIdentity{origin: origin, at: now}
			case cached.value.Name != "" || cached.value.AccountKey != "":
				usagequota.ApplyAgyIdentity(&a, cached.value)
				accountKey, inferred = cached.value.AccountKey, true
			}
		}
	}
	source := "runtime:" + info.runtime
	if accountKey != "" {
		source += ":" + accountKey
	}
	if previous, ok := accounts[source]; ok && a.SampledAt.Before(previous.SampledAt) {
		w.mu.Unlock()
		return
	}
	if isBuiltinAgy {
		if !usagequota.ReplaceBuiltinAgyRuntimeUsage(accounts, source, a.SampledAt) {
			w.mu.Unlock()
			return
		}
	} else if anonymous {
		for key, other := range accounts {
			if strings.HasPrefix(key, "runtime:"+info.runtime+":") && usagequota.IsAgyUsageProvider(other.Provider) {
				w.mu.Unlock()
				return
			}
		}
	}
	if accountKey != "" {
		if legacy, ok := accounts["runtime:"+info.runtime]; ok && (strings.EqualFold(legacy.Provider, a.Provider) ||
			usagequota.IsAgyUsageProvider(legacy.Provider) && usagequota.IsAgyUsageProvider(a.Provider)) {
			delete(accounts, "runtime:"+info.runtime)
		}
	}
	if len(a.Windows) == 0 {
		delete(accounts, source)
	} else {
		accounts[source] = proto.UsageNodeAccount{UsageAccount: a, AccountKey: accountKey, SourceKey: source}
	}
	w.setAccounts(accounts, now)
	if isBuiltinAgy {
		inferred = inferred && len(a.Windows) > 0
		w.dirty = w.dirty || w.builtinAgyInferred != inferred
		w.builtinAgyInferred = inferred
		if !anonymous || len(a.Windows) == 0 || origin.Companion() <= 1 || probe != nil {
			w.agyIdentity = probe
		}
	}
	w.mu.Unlock()
	if probe != nil {
		go w.backfillAgyUsage(probe, a.SampledAt)
	}
	w.persist()
}

// backfillAgyUsage binds the lookup to the exact anonymous report. A newer
// report, account switch or disabled collector must not be overwritten.
func (w *Windows) backfillAgyUsage(probe *agyIdentity, sampledAt time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), agyStatusTimeout)
	defer cancel()
	var status func(context.Context, AgyOrigin) (usagequota.AgyIdentity, bool)
	if w.agyLocalStatus != nil {
		status = w.agyLocalStatus
	} else if w.sources.localAgyStatus != nil {
		status = w.sources.localAgyStatus
	} else {
		return
	}
	id, ok := status(ctx, probe.origin)
	if !ok || ctx.Err() != nil || id.Name == "" && id.AccountKey == "" {
		return
	}
	w.mu.Lock()
	const base = "runtime:agy"
	a, exists := w.accounts[base]
	if w.off || w.agyIdentity != probe || !exists || !a.SampledAt.Equal(sampledAt) || usagequota.HasBuiltinAgyNamedOrKeyedEntry(w.accounts) {
		w.mu.Unlock()
		return
	}
	probe.value = id
	usagequota.ApplyAgyIdentity(&a.UsageAccount, id)
	if id.AccountKey != "" {
		a.AccountKey, a.SourceKey = id.AccountKey, base+":"+id.AccountKey
	}
	accounts := w.copyAccounts()
	delete(accounts, base)
	accounts[a.SourceKey] = a
	w.setAccounts(accounts, w.at)
	w.builtinAgyInferred = true
	w.mu.Unlock()
	w.persist()
}
