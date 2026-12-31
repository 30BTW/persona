package hub

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// AdminConfig is hub.json's "admin" section. The record and its rules live in hub/httpauth/admin_config.go; the root
// keeps this alias so every existing construction (AdminConfig{Access: accessLAN, …}) and JSON tag stays identical.
type AdminConfig = httpauth.AdminConfig

const firstSetupCode = httpauth.FirstSetupCode

const (
	accessLoopback = httpauth.AccessLoopback
	accessLAN      = httpauth.AccessLAN
	accessCIDRs    = httpauth.AccessCIDRs
	accessAny      = httpauth.AccessAny
)

func validAccess(s string) bool { return httpauth.ValidAccess(s) }

func parseCIDRs(list []string) ([]netip.Prefix, error) { return httpauth.ParseCIDRs(list) }

func splitList(s string) []string { return httpauth.SplitList(s) }

func adminEnv() *AdminConfig { return httpauth.AdminEnv() }

// jsonObject is hub.json as an edit sees it; the manager's editor is the same one the package uses.
type jsonObject = httpauth.JSONObject

var (
	parseJSONObject = managerconf.ParseObject
	marshalNoEscape = managerconf.MarshalNoEscape
)

func editHubJSON(dir string, edit func(o *jsonObject) error) error {
	return httpauth.EditHubJSON(dir, edit)
}

func readHubJSON(dir string) (*jsonObject, error) { return httpauth.ReadHubJSON(dir) }

// The overview page's restart comparison lives in hub/httpauth; the root supplies the disk and running facts and
// the live machine-presence checks. The five admin overview/hub/doctor/restart routes are registered there too.

// diskConfig is hub.json as it is on disk now, with the environment's overrides like the running hub's.
func (h *Hub) diskConfig() (*Config, error) {
	b, err := os.ReadFile(filepath.Join(h.cfg.dir, "hub.json"))
	if err != nil {
		return nil, err
	}
	// The same defaults LoadConfig starts from (no public_url or machines in the file means the default ones).
	cfg := defaultConfig()
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, err
	}
	cfg.applyEnv()
	return cfg, nil
}

// restartFacts converts a configuration to the comparison's shape. A name is taken at once (machine_rename.go), so it
// does not participate in the restart decision on either side.
func restartFacts(cfg *Config) httpauth.RestartConfig[MachineConfig] {
	facts := httpauth.RestartConfig[MachineConfig]{
		Listen: cfg.Listen, PublicURL: cfg.PublicURL,
		TLSListen: cfg.Public.TLSListen, CertFile: cfg.Public.CertFile, KeyFile: cfg.Public.KeyFile,
		Advertise: cfg.Public.Advertise, AdvertiseIPv6: cfg.Public.AdvertiseIPv6, AdvertiseLAN: cfg.Public.AdvertiseLAN,
	}
	for _, m := range cfg.Machines {
		m.Name = ""
		facts.Machines = append(facts.Machines, httpauth.RestartMachine[MachineConfig]{ID: m.ID, Config: m})
	}
	return facts
}

// pendingRestart lists what hub.json says that the running hub does not do yet: it read the file when it started.
func (h *Hub) pendingRestart(l i18n.Lang) httpauth.RestartView {
	disk, err := h.diskConfig()
	if err != nil {
		return httpauth.RestartView{Reasons: []string{}}
	}
	// A switch to Persona Link, or back, is taken at once (link_switch.go kindLive): the running entry's kind.
	liveKind := map[string]string{}
	for _, mc := range h.cfgEntries() {
		if _, dup := liveKind[mc.ID]; !dup {
			liveKind[mc.ID] = mc.Kind
		}
	}
	running := *h.cfg
	running.Machines = append([]MachineConfig(nil), h.cfg.Machines...)
	for i := range running.Machines {
		if kind, ok := liveKind[running.Machines[i].ID]; ok {
			running.Machines[i].Kind = kind
		}
	}
	running.Machines = append(running.Machines, h.addedLive()...) // added while running: already connecting
	return httpauth.PendingRestart(l, restartFacts(disk), restartFacts(&running), func(id string) httpauth.MachinePresence {
		return httpauth.MachinePresence{
			KeptByManager: h.keptBy(id) != "",
			Known: func() bool {
				return h.knownEntry(id) != nil || h.machineByID(id) != nil
			},
		}
	})
}

// configuredHubName is hub.json's "name" as the admin UI last set it ("" when unset): hubName reads it through here so
// a change shows without a restart (h.cfg never changes while the hub runs).
func (h *Hub) configuredHubName() string {
	h.admin.mu.Lock()
	defer h.admin.mu.Unlock()
	if h.admin.name != nil {
		return *h.admin.name
	}
	return strings.TrimSpace(h.cfg.Name)
}

// adminReload reads hub.json's "admin" and "name" again: what `personad hub admin access` changed on this machine.
func (h *Hub) adminReload() error {
	o, err := readHubJSON(h.cfg.dir)
	if err != nil {
		return err
	}
	var file AdminConfig
	if raw, ok := o.Get("admin"); ok {
		if err := json.Unmarshal(raw, &file); err != nil {
			return err
		}
	}
	var name string
	if raw, ok := o.Get("name"); ok {
		_ = json.Unmarshal(raw, &name)
	}
	h.adminInit()
	h.admin.mu.Lock()
	name = strings.TrimSpace(name)
	h.admin.file, h.admin.name, h.admin.env = file, &name, adminEnv()
	h.admin.mu.Unlock()
	h.logf("admin: access is now %s", h.adminScope().access)
	return nil
}

// adminHubRoutes is the white-box registration seam the admin mux calls; the HTTP mechanics live in hub/httpauth
// behind Deps.
func (h *Hub) adminHubRoutes(mux *http.ServeMux) {
	h.adminCore().RegisterHubRoutes(mux)
}
