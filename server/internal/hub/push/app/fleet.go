package app

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Island slots: what one side of the compact Dynamic Island can show.
const (
	IslandSlotStatus    = "status"    // left: the most urgent count (needs you > working > finished); right: the next one
	IslandSlotTPM       = "tpm"       // output tokens per minute, every machine
	IslandSlotTokens    = "tokens"    // today's tokens
	IslandSlotRequests  = "requests"  // today's model requests
	IslandSlotAssistant = "assistant" // whether the assistant (chat tab) is answering
	IslandSlotLoad      = "load"      // a machine's load
	IslandSlotTimer     = "timer"     // how long the longest running turn has been going
	IslandSlotNone      = "none"
)

// FleetStaleIn is the Live Activity stale-date window: buttons disappear if the
// hub goes quiet this long.
const FleetStaleIn = 15 * time.Minute

// LiveActivityPrefs is the narrow projection of a device's notification
// preferences consumed by the Live Activity runtime. Exported alias over an
// unexported struct keeps app-exported-record at zero.
type LiveActivityPrefs = liveActivityPrefs

type liveActivityPrefs struct {
	LiveActivity     bool
	LockDetails      bool
	Look             *assistantwire.FleetLook
	IslandLeft       string
	IslandRight      string
	IslandMachine    string
	MuteWhileDesktop bool
	MutedManagers    []string
}

// Mutes reports whether p suppresses pushes originated by manager.
func (p liveActivityPrefs) Mutes(manager string) bool {
	return manager != "" && slices.Contains(p.MutedManagers, manager)
}

// ForDevice tailors s to one device's Live Activity preferences and stats so a
// change the device does not display costs no push.
func ForDevice(s assistantwire.FleetState, p LiveActivityPrefs, stats assistantwire.FleetStats) assistantwire.FleetState {
	d := s
	d.Details = p.LockDetails
	d.Look = p.Look
	d.Left, d.Right = p.IslandLeft, p.IslandRight
	if !p.LockDetails {
		// Without names on the Lock Screen a request reads "A permission request is waiting": nobody can tell who asks
		// or what approving does, so it gets no Allow / Deny there, only a tap into the app (#12982).
		d.Items = slices.Clone(s.Items)
		for i := range d.Items {
			if k := d.Items[i].Kind; k == "permission" || k == "plan" { // the kinds with buttons; others keep naming their card
				d.Items[i].Interaction = ""
				d.Items[i].InteractionCreatedAt = ""
				d.Items[i].AllowBlocked = false
			}
		}
	}
	shows := func(slot string) bool { return d.Left == slot || d.Right == slot }
	if !shows(IslandSlotAssistant) {
		d.Assistant = false
	}
	var ds assistantwire.FleetStats
	if shows(IslandSlotTPM) {
		ds.TPM = stats.TPM
	}
	if shows(IslandSlotTokens) {
		ds.Tokens = stats.Tokens
	}
	if shows(IslandSlotRequests) {
		ds.Requests = stats.Requests
	}
	if shows(IslandSlotLoad) {
		ds.Loads = PickLoad(stats.Loads, p.IslandMachine)
	}
	if ds.TPM != 0 || ds.Tokens != 0 || ds.Requests != 0 || ds.Loads != nil {
		d.Stats = &ds
	} else {
		d.Stats = nil
	}
	return d
}

// FleetEmpty reports whether s has no active fleet phase.
func FleetEmpty(s assistantwire.FleetState) bool { return s.Phase == "" }

// ShowsNothing reports whether a device's tailored state has nothing to draw:
// no agent, and the assistant not answering or not on its island (#4398).
func ShowsNothing(dst assistantwire.FleetState) bool { return FleetEmpty(dst) && !dst.Assistant }

// ShowsAssistant reports whether p has Live Activity enabled with a side of its
// island dedicated to the assistant answering.
func ShowsAssistant(p LiveActivityPrefs) bool {
	return p.LiveActivity && (p.IslandLeft == IslandSlotAssistant || p.IslandRight == IslandSlotAssistant)
}

// PickLoad returns the chosen machine's load, or else the busiest machine.
func PickLoad(loads []assistantwire.FleetLoad, machine string) []assistantwire.FleetLoad {
	var best *assistantwire.FleetLoad
	for i := range loads {
		if string(loads[i].ID) == machine {
			return []assistantwire.FleetLoad{loads[i]}
		}
		if best == nil || loads[i].Percent > best.Percent {
			best = &loads[i]
		}
	}
	if best == nil {
		return nil
	}
	return []assistantwire.FleetLoad{*best}
}

func needsYouIDs(s assistantwire.FleetState) map[string]bool {
	out := map[string]bool{}
	for _, it := range s.Items {
		if it.Kind != "working" && it.Kind != "unread" {
			out[string(it.ID)+"#"+it.Interaction+"#"+strconv.FormatFloat(it.Since, 'f', -1, 64)] = true
		}
	}
	return out
}

// FleetRelevance computes the APNs Live Activity relevance score for s.
func FleetRelevance(s assistantwire.FleetState) float64 {
	switch s.Phase {
	case "needsYou":
		return 1
	case "working":
		return 0.5
	}
	return 0.2
}

// FleetCoalescer decides when a new fleet state goes out: a change in what needs
// the user (a request arriving, answered, or gone) goes out immediately; anything
// else waits for the coalesce window so intermediate changes ride along.
// All fields are unexported.
type FleetCoalescer struct {
	sent     []byte
	needs    map[string]bool
	needsYou int
	pending  bool
}

// Pending reports whether an ordinary change is awaiting a coalesced flush.
func (c *FleetCoalescer) Pending() bool { return c.pending }

// Offer returns whether st should be pushed now, or whether a delayed flush
// should be scheduled.
func (c *FleetCoalescer) Offer(st assistantwire.FleetState) (now, schedule bool) {
	b, _ := json.Marshal(st)
	if bytes.Equal(b, c.sent) {
		c.pending = false
		return false, false
	}
	if needs := needsYouIDs(st); !maps.Equal(needs, c.needs) && (len(needs) > 0 || len(c.needs) > 0) {
		return true, false
	}
	if st.NeedsYou != c.needsYou {
		return true, false
	}
	if c.pending {
		return false, false
	}
	c.pending = true
	return false, true
}

// SentState records st as the last state flushed to devices.
func (c *FleetCoalescer) SentState(st assistantwire.FleetState) {
	c.sent, _ = json.Marshal(st)
	c.needs = needsYouIDs(st)
	c.needsYou = st.NeedsYou
	c.pending = false
}

// LiveActivityPayload builds the APNs body for one Live Activity event in the
// default language.
func LiveActivityPayload(event string, st assistantwire.FleetState, now time.Time) map[string]any {
	return LiveActivityPayloadIn(i18n.Default, event, st, now)
}

// LiveActivityPayloadIn builds the APNs body for one Live Activity event with
// its push-to-start alert formatted in l.
func LiveActivityPayloadIn(l i18n.Lang, event string, st assistantwire.FleetState, now time.Time) map[string]any {
	aps := map[string]any{"timestamp": now.Unix(), "event": event, "content-state": st}
	switch event {
	case "end":
		aps["dismissal-date"] = now.Unix()
	default:
		aps["stale-date"] = now.Add(FleetStaleIn).Unix()
		aps["relevance-score"] = FleetRelevance(st)
	}
	if event == "start" {
		aps["attributes-type"] = "PersonaActivityAttributes"
		aps["attributes"] = map[string]any{"kind": "fleet"}
		aps["alert"] = map[string]any{"title": "Persona", "body": FleetSentence(l, st)}
	}
	return map[string]any{"aps": aps}
}

// StartPayloadIn builds a push-to-start payload in l; quiet drops its alert.
func StartPayloadIn(l i18n.Lang, st assistantwire.FleetState, now time.Time, quiet bool) map[string]any {
	p := LiveActivityPayloadIn(l, "start", st, now)
	if quiet {
		delete(p["aps"].(map[string]any), "alert")
	}
	return p
}

// FleetSentence formats the localized push-to-start alert summary for st.
func FleetSentence(l i18n.Lang, st assistantwire.FleetState) string {
	var parts []string
	if st.NeedsYou > 0 {
		parts = append(parts, i18n.T(l, "hub-liveactivity.needs_you", i18n.Args{"count": st.NeedsYou}))
	}
	if st.Working > 0 {
		parts = append(parts, i18n.T(l, "hub-liveactivity.working", i18n.Args{"count": st.Working}))
	}
	if st.Unread > 0 {
		parts = append(parts, i18n.T(l, "hub-liveactivity.unread", i18n.Args{"count": st.Unread}))
	}
	return strings.Join(parts, " · ")
}
