package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const peersTool = "directionworkspace_project_peers"

type peerArgs struct {
	ProjectID        string `json:"project_id"`
	ExcludeWorkspace string `json:"exclude_workspace_id,omitempty"`
}

// peer is the allowlist returned by project_peers. It intentionally has no
// source paths, candidates, drafts, grant or revision fields.
type peer struct {
	WorkspaceID string   `json:"workspace_id"`
	Title       string   `json:"title"`
	Brief       string   `json:"brief"`
	Decisions   []string `json:"decisions"`
	Artifacts   []string `json:"artifacts"`
}

func (a *app) projectPeers(ctx context.Context, projectID, exclude string) ([]peer, error) {
	if !validProjectID(projectID) {
		return nil, errors.New("invalid project_id")
	}
	if exclude != "" && !validID.MatchString(exclude) {
		return nil, errors.New("invalid exclude_workspace_id")
	}
	s, _ := a.snapshot()
	dir := filepath.Join(string(s), "directions")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []peer{}, nil
	}
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && validID.MatchString(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	rows := []peer{}
	for _, id := range ids {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if id == exclude {
			continue
		}
		w, err := s.load(id)
		if err != nil {
			continue
		}
		if w.Project != projectID || !validProjectID(w.Project) || w.Revision <= 0 {
			continue
		}
		g := w.Projection
		if g == nil || g.Digest == "" || g.KB == nil || *g.KB != w.publicationBinding() {
			continue
		}
		if strings.TrimSpace(g.selection.Brief) == "" {
			continue
		}
		view := w.selectedBrief(access{Project: w.Project, Revision: w.Revision}, g.selection, true)
		row := peer{
			WorkspaceID: w.ID,
			Title:       w.Title,
			Brief:       view.Brief,
			Decisions:   []string{},
			Artifacts:   []string{},
		}
		for _, d := range view.Decisions {
			row.Decisions = append(row.Decisions, d.Text)
		}
		row.Artifacts = append(row.Artifacts, view.Artifacts...)
		rows = append(rows, row)
	}
	return rows, nil
}
