package taskapp

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// CleanCriterionArtifacts preserves checked revisions and never accepts caller-supplied live facts.
// bindPR validates the PR URL and fills a missing head from existing observations.
// linkedMachine confirms whether a file or image belongs to a current task agent.
func CleanCriterionArtifacts(input []assistantwire.CriterionArtifact, bindPR func(*assistantwire.CriterionArtifact) error, linkedMachine func(wireids.MachineID) bool) ([]assistantwire.CriterionArtifact, error) {
	if len(input) > 8 {
		return nil, fmt.Errorf("artifacts: at most 8 per criterion")
	}
	out := slices.Clone(input)
	for i := range out {
		a := &out[i]
		if !a.Kind.Valid() {
			return nil, fmt.Errorf("artifacts: unknown kind")
		}
		a.Label = strings.TrimSpace(a.Label)
		if len(a.Label) > 200 || len(a.URL) > 2048 || len(a.Path) > 4096 || len(a.HeadOid) > 128 || len(a.Build) > 256 {
			return nil, fmt.Errorf("artifacts: field too long")
		}
		a.CurrentBuild, a.Stale = "", false
		a.CurrentHeadOid, a.ObservedState, a.ObservedAt, a.VersionChangedAt = "", "", "", ""
		if a.URL != "" {
			u, err := url.Parse(a.URL)
			if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
				return nil, fmt.Errorf("artifacts: safe HTTP(S) URL required")
			}
		}
		switch a.Kind {
		case assistantwire.CriterionArtifactKindPr:
			if err := bindPR(a); err != nil {
				return nil, err
			}
		case assistantwire.CriterionArtifactKindFile, assistantwire.CriterionArtifactKindImage:
			if !proto.NodeAbs(a.Path) || !linkedMachine(a.MachineID) {
				return nil, fmt.Errorf("artifacts: absolute file path on a linked computer required")
			}
		case assistantwire.CriterionArtifactKindURL:
			if a.URL == "" {
				return nil, fmt.Errorf("artifacts: URL required")
			}
		case assistantwire.CriterionArtifactKindDeploy:
			if a.HeadOid != "" {
				if _, err := hex.DecodeString(a.HeadOid); len(a.HeadOid) != 40 || err != nil {
					return nil, fmt.Errorf("artifacts: checked deployment commit must be a full SHA")
				}
			}
			a.HeadOid = strings.ToLower(a.HeadOid)
			if strings.TrimSpace(a.Build) == "" {
				return nil, fmt.Errorf("artifacts: checked deployment build required")
			}
		}
	}
	return out, nil
}
