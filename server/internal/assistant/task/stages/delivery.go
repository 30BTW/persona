package stages

import "time"

// Deliveries: how far a task's work went out.
const (
	DeliveryLive   = "live"   // live and checked
	DeliveryPR     = "pr"     // stopped at a PR
	DeliveryMerged = "merged" // merged, not deployed (or not checked)
	DeliveryOff    = "off"    // deployed, off by default
	DeliveryNone   = "none"   // nothing to ship
)

// Who can unhold a delivery.
const (
	UnblockUser  = "user"
	UnblockAgent = "agent"
	UnblockOther = "other"
	// UnblockSupervisor: an owner hold an Agent (or the done judge) reported on a supervised task that its supervisor
	// has not reviewed yet (#13191). It is read, never stored: the assistant derives it from a recorded user hold.
	// Clients that do not know it treat it as not the owner's, as for agent and other.
	UnblockSupervisor = "supervisor"
)

// Results of a deploy check.
const (
	DeployIn         = "in"         // the running hub contains the change, by merge commit or local build receipt
	DeployOut        = "out"        // merged; the running hub does not contain it yet
	DeployUnmerged   = "unmerged"   // the PR is not merged
	DeployUnknown    = "unknown"    // could not tell (network, rate limit): not deployed
	DeployUnverified = "unverified" // nothing to check it against: the agent's word stands
	// DeployNotIn: the deployed-commits file of the running hub does not name the PR and GitHub cannot say more: not
	// in the running hub as far as the hub knows (merged and not deployed, or not merged).
	DeployNotIn = "not_in"
)

// TodoDelivery is where a finished task's work is held short of live (Todo.Delivery): State one of pr, merged, off
// (live and none are kept too, so a later judgment replaces an earlier hold), Gate what holds it in a line, Unblock
// who can unhold it (user, agent, other; the apps also get supervisor).
type TodoDelivery struct {
	State   string    `json:"state"`
	Gate    string    `json:"gate,omitempty"`
	Unblock string    `json:"unblock,omitempty"`
	At      time.Time `json:"at"`
	// SupervisorTold: when the hub handed this unreviewed owner hold to the task's supervisor,
	// kept with the hold so a restart does not tell it again. Stored only: it is left off the wire.
	SupervisorTold time.Time `json:"supervisor_told,omitzero"`
}

// Held: the work is finished as asked but not out yet.
func (d *TodoDelivery) Held() bool {
	return d != nil && (d.State == DeliveryPR || d.State == DeliveryMerged || d.State == DeliveryOff)
}

// WaitsForOwner: it is held until the owner acts.
func (d *TodoDelivery) WaitsForOwner() bool {
	return d.Held() && d.Unblock == UnblockUser
}

// DeliveryStage is the stage a delivery in state has reached, "" for one that says nothing of it.
func DeliveryStage(state string) string {
	switch state {
	case DeliveryPR:
		return "review"
	case DeliveryMerged:
		return "merge"
	case DeliveryOff, DeliveryLive:
		return "deploy"
	}
	return ""
}
