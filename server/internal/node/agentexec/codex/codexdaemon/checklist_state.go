package codexdaemon

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type Checklist struct {
	plan *proto.PlanInfo
	at   time.Time
}

func (c *Checklist) Update(params json.RawMessage) bool {
	at := time.Now().UTC()
	plan, valid := transcript.CodexLivePlan(params, at)
	if !valid {
		return false
	}
	if sameCodexChecklist(plan, c.plan) {
		plan.At = c.plan.At
	}
	c.plan, c.at = plan, at
	return true
}

func (c Checklist) Apply(row *proto.Session, rolloutAt time.Time) {
	if row.Plan != nil && row.Plan.At.After(rolloutAt) {
		rolloutAt = row.Plan.At
	}
	if c.at.After(rolloutAt) {
		plan := c.plan.Clone()
		if plan != nil && sameCodexChecklist(plan, row.Plan) && row.Plan.At.Before(plan.At) {
			plan.At = row.Plan.At
		}
		row.Plan = plan
	}
}

func sameCodexChecklist(left, right *proto.PlanInfo) bool {
	return SameChecklist(left, right)
}
