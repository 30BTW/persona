package health

import (
	_ "embed"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Generated from MuscleMap by scripts/assets/convert_musclemap.py. The asset
// carries the pinned source and full upstream MIT notice in the release binary.
//
//go:embed strength_muscle_paths.json
var strengthMusclePathsJSON string

type strengthMusclePath struct {
	Muscle string `json:"muscle"`
	D      string `json:"d"`
}

var strengthMusclePaths = readStrengthMusclePaths()

func readStrengthMusclePaths() []strengthMusclePath {
	var asset struct {
		Nodes []strengthMusclePath `json:"nodes"`
	}
	// Muscle text and the rest of the page still work if the asset cannot load.
	if json.Unmarshal([]byte(strengthMusclePathsJSON), &asset) != nil {
		return nil
	}
	return asset.Nodes
}

func strengthMuscleComponents(l i18n.Lang, primary, secondary []string, compact bool) []wire.Component {
	var items []wire.Component
	for _, group := range []struct {
		label string
		keys  []string
	}{{"muscle_primary", primary}, {"muscle_secondary", secondary}} {
		// Personal labels can be long. Keep each line within the wire text limit.
		for start := 0; start < len(group.keys); start += 8 {
			names := strengthMuscleList(l, group.keys[start:min(start+8, len(group.keys))])
			items = append(items, wire.Component{Type: wire.ComponentText,
				Text: strengthText(l, group.label, i18n.Args{"muscles": names})})
		}
	}
	if len(items) == 0 {
		return nil
	}

	neutral := json.RawMessage(`"gray"`)
	highlight := json.RawMessage(`"blue"`)
	inactiveOpacity := json.RawMessage(`0.28`)
	secondaryOpacity := json.RawMessage(`0.72`)
	outline := json.RawMessage(`2`)
	nodes := make([]wire.DiagramNode, 0, len(strengthMusclePaths))
	hasHighlight := false
	for _, p := range strengthMusclePaths {
		node := wire.DiagramNode{Kind: wire.DiagramNodeKindPath, D: p.D, FillColor: &neutral, Opacity: &inactiveOpacity}
		switch {
		case p.Muscle != "" && slices.Contains(primary, p.Muscle):
			node.FillColor, node.Opacity = &highlight, nil
			hasHighlight = true
		case p.Muscle != "" && slices.Contains(secondary, p.Muscle):
			node.StrokeColor, node.StrokeWidth, node.Opacity = &highlight, &outline, &secondaryOpacity
			hasHighlight = true
		}
		nodes = append(nodes, node)
	}

	if !hasHighlight {
		return items
	}
	viewBox := []float64{0, 0, 458, 428}
	if compact {
		viewBox = []float64{-199, 0, 856, 428}
	}
	diagram := wire.Component{Type: wire.ComponentDiagram, ViewBox: viewBox, DiagramNodes: nodes,
		Alt: strengthText(l, "muscle_diagram")}
	return append([]wire.Component{diagram}, items...)
}

func strengthMappedMuscles(keys []string) []string {
	var mapped []string
	for _, key := range keys {
		if slices.ContainsFunc(strengthMusclePaths, func(p strengthMusclePath) bool { return p.Muscle == key }) {
			mapped = append(mapped, key)
		}
	}
	return mapped
}
