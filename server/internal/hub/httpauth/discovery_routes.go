package httpauth

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// discovery_routes.go owns the two read-only discovery routes the hub root registers itself:
// GET /api/v1/endpoints (the hub's reachable URLs and TLS pins) and GET /api/v1/skills (the
// requested manager's assistant skills). The root supplies the hub state, machine resolution and
// node call through narrow function ports; this file owns route registration, the typed wire
// records and the response/error mapping at the same registration point as the old root registrars.

// endpointsReply is the GET /api/v1/endpoints body. Field order matches the former root struct so
// the JSON bytes are unchanged.
type endpointsReply struct {
	HubID     wireids.HubID  `json:"hub_id"`
	TLSPort   int            `json:"tls_port"`
	FP        string         `json:"fp"`
	FPNext    string         `json:"fp_next,omitempty"`
	Endpoints []EndpointWire `json:"endpoints"`
}

// EndpointsDeps binds GET /api/v1/endpoints to the hub root. Exported alias over the unexported
// record keeps the application layer at zero app-exported-record growth.
type EndpointsDeps = endpointsDeps

type endpointsDeps struct {
	// TLSPins reports the listening TLS port and the current and next certificate fingerprints.
	TLSPins func() (port int, fp, fpNext string)
	// HubID reports the hub's stable id as the wire type clients compare against.
	HubID func() wireids.HubID
	// Endpoints reports the discovered, ordered endpoint list.
	Endpoints func() []EndpointWire
}

// RegisterEndpointsRoute mounts GET /api/v1/endpoints on the protected app api mux, at the same
// point in registerAPIRoutes as the old h.publicRoutes registrar.
func RegisterEndpointsRoute(api *http.ServeMux, d EndpointsDeps) {
	api.HandleFunc("GET /api/v1/endpoints", func(w http.ResponseWriter, _ *http.Request) {
		port, fp, fpNext := d.TLSPins()
		writeJSON(w, endpointsReply{
			HubID:     d.HubID(),
			TLSPort:   port,
			FP:        fp,
			FPNext:    fpNext,
			Endpoints: d.Endpoints(),
		})
	})
}

// skillRecord is one skill as the node lists it (assistantskills.Skill).
type skillRecord struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source"` // user | builtin | plugin
}

// Skill is the exported alias over the unexported skill record.
type Skill = skillRecord

// skillsResponse is the GET /api/v1/skills body. The former body was an untyped JSON map, whose
// encoding/json key order is alphabetical; the struct declares machine before machine_id to keep
// the same byte shape. Skills is normalized to a non-nil slice so an empty list encodes [].
type skillsResponse struct {
	Machine   string  `json:"machine"`
	MachineID string  `json:"machine_id"`
	Skills    []Skill `json:"skills"`
}

// errNoAssistantMachine is the 409 answer when the manager's profile names no local assistant machine.
var errNoAssistantMachine = i18n.Err("hub-skills.no_assistant_machine")

// SkillsMachine is the narrow view of the manager's local assistant machine the skills route needs:
// its id and display name and the node call for the skills.list request.
type skillsMachine struct {
	ID     string
	Name   string
	Skills func(ctx context.Context, managerID string) ([]Skill, error)
}

// SkillsMachine is the exported alias over the unexported machine view.
type SkillsMachine = skillsMachine

// SkillsDeps binds GET /api/v1/skills to the hub root.
type SkillsDeps = skillsDeps

type skillsDeps struct {
	// Owner resolves the request's manager and writes the routing error when it cannot.
	Owner func(w http.ResponseWriter, r *http.Request) (string, bool)
	// AssistantMachine resolves the manager's assistant machine, or false when its profile names
	// no machine the hub runs locally.
	AssistantMachine func(managerID string) (SkillsMachine, bool)
	// CallErr maps a node/RPC failure through the root's shared HTTP error mapping.
	CallErr func(w http.ResponseWriter, r *http.Request, err error)
}

// RegisterSkillsRoute mounts GET /api/v1/skills on the protected app api mux, at the same point in
// registerAPIRoutes as the old h.assistantRoutes registrar.
func RegisterSkillsRoute(api *http.ServeMux, d SkillsDeps) {
	api.HandleFunc("GET /api/v1/skills", func(w http.ResponseWriter, r *http.Request) {
		ServeSkills(w, r, d)
	})
}

// ServeSkills answers GET /api/v1/skills: the skills of the requested (or default) manager's
// machine, read only. The root keeps a one-line forwarder under the old h.serveSkills name for its
// white-box tests.
func ServeSkills(w http.ResponseWriter, r *http.Request, d SkillsDeps) {
	id, ok := d.Owner(w, r)
	if !ok {
		return
	}
	m, ok := d.AssistantMachine(id)
	if !ok {
		writeErr(w, http.StatusConflict, errNoAssistantMachine)
		return
	}
	list, err := m.Skills(r.Context(), id)
	if err != nil {
		d.CallErr(w, r, err)
		return
	}
	if list == nil {
		list = []Skill{}
	}
	writeJSON(w, skillsResponse{Machine: m.Name, MachineID: m.ID, Skills: list})
}
