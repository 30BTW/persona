package node

import (
	"context"
	"encoding/json"
)

// gitWriteParams is the shared request shape for the git.* write methods.
type gitWriteParams = struct {
	Cwd         string   `json:"cwd"`
	Paths       []string `json:"paths"`
	Patch       string   `json:"patch"`
	Unstage     bool     `json:"unstage"`
	Discard     bool     `json:"discard"`
	Message     string   `json:"message"`
	SetUpstream bool     `json:"set_upstream"`
	Branch      string   `json:"branch"`
	Create      bool     `json:"create"`
	From        string   `json:"from"`
	Op          string   `json:"op"`
	Index       *int     `json:"index"`
	OID         string   `json:"oid"`
	Untracked   bool     `json:"untracked"`
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	Base        string   `json:"base"`
	Draft       bool     `json:"draft"`
	Number      int      `json:"number"`
	Method      string   `json:"method"`
	Auto        bool     `json:"auto"`
	AutoOff     bool     `json:"auto_off"`
	Ownership   bool     `json:"ownership"`
	URLOnly     bool     `json:"url_only"`
	PRURL       string   `json:"pr_url"`
}

func decodeGitWriteParams(raw json.RawMessage) (gitWriteParams, error) {
	var p gitWriteParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	return p, nil
}

func init() {
	nodeRequest(methodGitStage, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := decodeGitWriteParams(raw)
		if err != nil {
			return nil, err
		}
		if p.Patch != "" || p.Discard {
			return gitopsService(n).GitStageHunk(ctx, p.Cwd, p.Paths, p.Patch, p.Unstage, p.Discard)
		}
		return gitopsService(n).GitStage(ctx, p.Cwd, p.Paths, p.Unstage)
	})
	nodeRequest(methodGitCommit, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := decodeGitWriteParams(raw)
		if err != nil {
			return nil, err
		}
		return gitopsService(n).GitCommit(ctx, p.Cwd, p.Message)
	})
	nodeRequest(methodGitPush, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := decodeGitWriteParams(raw)
		if err != nil {
			return nil, err
		}
		return gitopsService(n).GitPush(ctx, p.Cwd, p.SetUpstream)
	})
	nodeRequest(methodGitBranches, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := decodeGitWriteParams(raw)
		if err != nil {
			return nil, err
		}
		branches, defaultBranch, err := gitopsService(n).GitBranches(ctx, p.Cwd)
		if err != nil {
			return nil, err
		}
		res := map[string]any{"branches": branches}
		if defaultBranch != "" {
			res["default"] = defaultBranch
		}
		return res, nil
	})
	nodeRequest(methodGitSwitch, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := decodeGitWriteParams(raw)
		if err != nil {
			return nil, err
		}
		return gitopsService(n).GitSwitch(ctx, p.Cwd, p.Branch, p.Create, p.From)
	})
	nodeRequest(methodGitStash, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := decodeGitWriteParams(raw)
		if err != nil {
			return nil, err
		}
		index := -1
		if p.Index != nil {
			index = *p.Index
		}
		return gitopsService(n).GitStash(ctx, p.Cwd, p.Op, index, p.Message, p.Untracked, p.OID)
	})
	nodeRequest(methodGitPR, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := decodeGitWriteParams(raw)
		if err != nil {
			return nil, err
		}
		if p.Ownership {
			if p.URLOnly {
				o, err := gitopsService(n).GitPRURLIdentity(ctx, p.PRURL)
				if err != nil {
					return nil, err
				}
				return map[string]any{
					"url_verified": o.URLVerified,
					"viewer":       o.Viewer,
					"pr": map[string]string{
						"url": o.PR.URL, "author": o.PR.Author, "head": o.PR.Head, "head_oid": o.PR.OID,
					},
				}, nil
			}
			o, err := gitopsService(n).GitPROwnership(ctx, p.Cwd, p.PRURL)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"branch":   o.Branch,
				"head_oid": o.HeadOID,
				"viewer":   o.Viewer,
				"pr": map[string]string{
					"url": o.PR.URL, "author": o.PR.Author, "head": o.PR.Head, "head_oid": o.PR.OID,
				},
			}, nil
		}
		pr, branch, err := gitopsService(n).GitPR(ctx, p.Cwd)
		if err != nil {
			return nil, err
		}
		return prWireMap(pr, branch), nil
	})
	nodeRequest(methodGitPRCreate, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := decodeGitWriteParams(raw)
		if err != nil {
			return nil, err
		}
		pr, branch, err := gitopsService(n).GitPRCreate(ctx, p.Cwd, p.Title, p.Body, p.Base, p.Draft)
		if err != nil {
			return nil, err
		}
		return prWireMap(pr, branch), nil
	})
	nodeRequest(methodGitPRMerge, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := decodeGitWriteParams(raw)
		if err != nil {
			return nil, err
		}
		pr, branch, err := gitopsService(n).GitPRMerge(ctx, p.Cwd, p.Number, p.Method, p.Auto, p.AutoOff)
		if err != nil {
			return nil, err
		}
		return prWireMap(pr, branch), nil
	})
}
