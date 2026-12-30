package healthtell

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/healthhost"
)

// tellClientMsgPrefix is the manager-orchestrated id every Health tell send carries.
// It is the same prefix cardpolicy treats as hub-dispatched.
const tellClientMsgPrefix = "health-tell:"

// tellExecutedTimeout bounds the private plugin HTTP call made from a node event.
const tellExecutedTimeout = 15 * time.Second

// nodeTurnKey identifies one runtime process turn: the node numbers turns per
// process and reports both the process id and the turn sequence.
type nodeTurnKey struct {
	machine string
	session string
	process string
	turn    uint64
}

// turnExecutions are the tells the turn ran, deduplicated because a runtime may
// report the same message as opening and as joining the turn.
type turnExecutions map[string]struct{}

// ObserveNodeTurn receives the node's session.turn report. The start report names
// the client message; the end report names only the process and turn. The tell is
// written back exactly once, when that turn ends. Delivery never calls this path.
func (c *Component) ObserveNodeTurn(machine, session, clientMsgID, process string, turn uint64, ended bool) {
	key := nodeTurnKey{machine: machine, session: session, process: process, turn: turn}
	if ended {
		c.turnMu.Lock()
		tells := c.turns[key]
		delete(c.turns, key)
		c.turnMu.Unlock()
		if len(tells) == 0 {
			return
		}
		// The node event loop must not wait on the plugin HTTP call (#18578):
		// run the receipt outside it. The map entry is already removed, so a
		// duplicate end report cannot send the same receipts again.
		go func(ids turnExecutions) {
			ctx, cancel := context.WithTimeout(context.Background(), tellExecutedTimeout)
			defer cancel()
			executionID := processExecutionID(process, turn)
			for tellID := range ids {
				c.reportExecuted(ctx, tellID, executionID, session)
			}
		}(tells)
		return
	}
	tellID, ok := strings.CutPrefix(clientMsgID, tellClientMsgPrefix)
	if !ok || tellID == "" || process == "" || turn == 0 {
		return
	}
	c.turnMu.Lock()
	if c.turns == nil {
		c.turns = map[nodeTurnKey]turnExecutions{}
	}
	// A newer turn opening means the process's older turns are over even if its
	// end report was lost; drop their residual entries so the map cannot leak.
	for older := range c.turns {
		if older.machine == machine && older.session == session &&
			older.process == process && older.turn < turn {
			delete(c.turns, older)
		}
	}
	if c.turns[key] == nil {
		c.turns[key] = turnExecutions{}
	}
	c.turns[key][tellID] = struct{}{}
	c.turnMu.Unlock()
}

// reportExecuted calls the plugin's authenticated execution receipt. The claim
// gate and the transport's exact-installation resolution fail closed; a missing
// claim or transport simply makes no call. The plugin rejects a tell that is still
// received, so a send acknowledgement can never advance the state.
func (c *Component) reportExecuted(ctx context.Context, tellID, executionID, session string) {
	claim := c.claimHost()
	if claim == nil || !claim.Claimed(ctx) {
		return
	}
	if err := healthhost.NewClaimedTells(claim.ClaimToolSource()).
		MarkExecuted(ctx, tellID, executionID, session); err != nil {
		c.host.Logf("health tell %s: execution receipt failed: %v", tellID, err)
	}
}

func processExecutionID(process string, turn uint64) string {
	return process + "-" + strconv.FormatUint(turn, 10)
}
