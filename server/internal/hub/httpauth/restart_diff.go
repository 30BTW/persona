package httpauth

import (
	"reflect"
	"sort"

	"github.com/nwverse/persona/server/internal/i18n"
)

// RestartMachine is one configured computer as the restart comparison sees it. Config keeps the complete typed
// record, so a newly added hub.json field participates in the comparison without another edit here.
// RestartMachine is one configured computer as the restart comparison sees it. Config keeps the complete typed
// record, so a newly added hub.json field participates in the comparison without another edit here. The exported name
// aliases the unexported record, as the other admin config views do.
type RestartMachine[M any] = restartMachine[M]

type restartMachine[M any] struct {
	ID     string
	Config M
}

// RestartConfig is the part of hub.json whose changes need a restart. Disk and running values use the same shape.
type RestartConfig[M any] = restartConfig[M]

type restartConfig[M any] struct {
	Listen        string
	PublicURL     string
	TLSListen     string
	CertFile      string
	KeyFile       string
	Advertise     []string
	AdvertiseIPv6 *bool
	AdvertiseLAN  *bool
	Machines      []restartMachine[M]
}

// MachinePresence reports the live facts that decide whether a computer removed from hub.json still needs a restart.
// Known is called only when KeptByManager is false, preserving the original short-circuit before the other lookups.
type MachinePresence = machinePresence

type machinePresence struct {
	KeptByManager bool
	Known         func() bool
}

// PendingRestart compares the hub.json on disk with the running configuration and lists what the running hub has not
// taken up yet. The caller supplies the disk and running facts; a missing/unreadable disk file is its empty view, as
// before, so the overview stays available.
func PendingRestart[M any](l i18n.Lang, disk, running RestartConfig[M], presence func(id string) MachinePresence) RestartView {
	v := RestartView{Reasons: []string{}}
	runningMachines := make(map[string]restartMachine[M], len(running.Machines))
	for _, m := range running.Machines {
		runningMachines[m.ID] = m
	}
	seen := map[string]bool{}
	for _, m := range disk.Machines {
		seen[m.ID] = true
		was, ok := runningMachines[m.ID]
		switch {
		case !ok:
			v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_add_computer", i18n.Args{"id": m.ID}))
		case !reflect.DeepEqual(was.Config, m.Config):
			v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_computer_settings", i18n.Args{"id": m.ID}))
		}
	}
	var gone []string
	for id := range runningMachines {
		if seen[id] {
			continue
		}
		// One its manager keeps now left hub.json without a restart, and one removed from its own list is gone already
		// (machines_kept.go).
		p := presence(id)
		if !p.KeptByManager && p.Known() {
			gone = append(gone, id)
		}
	}
	sort.Strings(gone)
	for _, id := range gone {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_remove_computer", i18n.Args{"id": id}))
	}
	if disk.Listen != running.Listen {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_listen"))
	}
	if disk.PublicURL != running.PublicURL {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_public_url"))
	}
	if disk.TLSListen != running.TLSListen || disk.CertFile != running.CertFile || disk.KeyFile != running.KeyFile {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_tls"))
	}
	if !reflect.DeepEqual(disk.Advertise, running.Advertise) ||
		!reflect.DeepEqual(disk.AdvertiseIPv6, running.AdvertiseIPv6) ||
		!reflect.DeepEqual(disk.AdvertiseLAN, running.AdvertiseLAN) {
		v.Reasons = append(v.Reasons, i18n.T(l, "hub-admin_hub.restart_advertise"))
	}
	v.Required = len(v.Reasons) > 0
	return v
}
