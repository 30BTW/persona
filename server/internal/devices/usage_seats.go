package devices

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/headroom"
	"github.com/nwverse/persona/server/internal/proto"
)

// The seat view of the usage answer (docs/server/usage-windows.md "Seats of an account pool"): which usage source an
// account belongs to and whether that gateway can give it work. It projects the account list of the last read
// (usage.gateway_accounts), with the rules dispatch reads it by, and asks no gateway.

// seats is what the source's last account list says of each account, by the gateway's own account ID; nil for a source
// without a list (only a relay has one).
func (st *gatewayState) seats(source string, now time.Time) map[string]proto.UsageSeat {
	if len(st.inventory) == 0 {
		return nil
	}
	old := st.errCode != "" || now.Sub(st.okAt) > usageGatewayStaleAfter
	out := make(map[string]proto.UsageSeat, len(st.inventory))
	for _, a := range st.inventory {
		seat := usageSeat(a, old, now)
		seat.Source, seat.Ref = proto.PublicUsageSource(source), source+":"+a.AccountID
		out[a.AccountID] = seat
	}
	return out
}

// usageSeat is a's scheduling state. old: the list itself is out of date, so it says nothing of now.
func usageSeat(a proto.GatewayAccount, old bool, now time.Time) proto.UsageSeat {
	seat := proto.UsageSeat{State: proto.UsageSeatAvailable}
	cooling := a.CooldownUntil != nil && a.CooldownUntil.After(now)
	switch {
	case a.Status == "disabled":
		seat.State = proto.UsageSeatDisabled
	case old:
		seat.State = proto.UsageSeatUnknown
	case cooling:
		seat.State, seat.RecoversAt = proto.UsageSeatCooling, *a.CooldownUntil
	case a.Schedulable && a.Stale:
		seat.State = proto.UsageSeatUnknown // dispatch does not count on it either (inventoryHeadroom)
	case a.Schedulable:
	case a.Status == "cooldown" || a.Status == "exhausted":
		seat.State = proto.UsageSeatCooling
	default:
		seat.State = proto.UsageSeatPaused
	}
	for _, m := range a.ModelAvailability {
		seat.Models = append(seat.Models, usageSeatModel(m, old, now))
	}
	return seat
}

func usageSeatModel(m proto.GatewayModelAvailability, old bool, now time.Time) proto.UsageSeatModel {
	// A model whose names are all unfit for a client stays in the roster without one: it still says the rest is all.
	out := proto.UsageSeatModel{Names: []string{}, State: proto.UsageSeatPaused}
	for _, name := range append([]string{m.Model}, m.PublicModels...) {
		if public := proto.PublicModelName(name); public != "" && !slices.Contains(out.Names, public) {
			out.Names = append(out.Names, public)
		}
	}
	switch {
	case old || m.Stale:
		out.State = proto.UsageSeatUnknown
	case headroom.GatewayModelSelectableNow(m, now):
		out.State = proto.UsageSeatAvailable
	case headroom.ModelRecoveryPlausible(m):
		// The model works again once both of its holds are over.
		until := m.CooldownUntil
		if m.AvailableAt.After(until) {
			until = m.AvailableAt
		}
		if until.After(now) {
			out.RecoversAt = until
		}
		if !out.RecoversAt.IsZero() || headroom.ModelQuotaHold(m) {
			out.State = proto.UsageSeatCooling
		}
	}
	return out
}

// usageSeatsBySource is a merged account's seats in a fixed order, each once.
func usageSeatsBySource(seats []proto.UsageSeat) []proto.UsageSeat {
	slices.SortStableFunc(seats, func(a, b proto.UsageSeat) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Ref, b.Ref))
	})
	return slices.CompactFunc(seats, func(a, b proto.UsageSeat) bool { return a.Source == b.Source && a.Ref == b.Ref })
}

// poolSeats are the subscription seats the relays list, but the ones taken out of their pool.
func (g *usageGateways) poolSeats(now time.Time) []proto.UnreadUsageSeat {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.cfg.on() {
		return nil
	}
	var out []proto.UnreadUsageSeat
	for _, s := range g.cfg.Sources {
		st := g.state[s.ID]
		if !s.on() || st == nil {
			continue
		}
		seats := st.seats(s.ID, now)
		for _, a := range st.inventory {
			provider := canonicalUsageProvider(a.Provider)
			if seat := seats[a.AccountID]; seat.State != proto.UsageSeatDisabled && headroom.IsQuotaProvider(provider) {
				out = append(out, proto.UnreadUsageSeat{Provider: provider, UsageSeat: seat})
			}
		}
	}
	return out
}

// unreadUsageSeats keeps the seats that no shown account stands for, without those of a provider the owner hid.
func unreadUsageSeats(seats []proto.UnreadUsageSeat, shown []proto.UsageAccount, hidden []string) []proto.UnreadUsageSeat {
	read := map[string]bool{}
	for _, a := range shown {
		for _, seat := range a.Seats {
			read[seat.Ref] = true
		}
	}
	return slices.DeleteFunc(seats, func(s proto.UnreadUsageSeat) bool {
		return read[s.Ref] || slices.ContainsFunc(hidden, func(p string) bool { return canonicalUsageProvider(p) == s.Provider })
	})
}

// scopedUsageWindows is a's windows with the Antigravity model group each one measures.
func scopedUsageWindows(a proto.UsageAccount) []proto.UsageWindow {
	if canonicalUsageProvider(a.Provider) != antigravityUsageProvider {
		return a.Windows
	}
	out := slices.Clone(a.Windows)
	for i, w := range out {
		if scope := a.AntigravityQuotaScope(w); scope == "gemini" || scope == "claude/gpt" {
			out[i].ModelScope = scope
		}
	}
	return out
}
