package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type app struct {
	store
	locale string
}

const (
	handoffTool    = "directionworkspace_handoff_brief"
	projectionTool = "directionworkspace_project_projection"
	candidateTool  = "directionworkspace_submit_candidate"
)

var refused = &ext.Error{Code: "invalid", Message: "Check the workspace grant, scope and input fields."}

func (a *app) call(_ context.Context, raw json.RawMessage) (any, error) {
	var p wire.MCPToolCallParams
	if json.Unmarshal(raw, &p) != nil {
		return nil, refused
	}
	if p.Contribution != handoffTool && p.Contribution != projectionTool {
		return nil, ext.NoContribution(string(p.Contribution))
	}
	var k access
	if decode(bytes.NewReader(p.Args), &k) != nil {
		return nil, refused
	}
	w, err := a.load(k.Workspace)
	if err != nil {
		return nil, refused
	}
	view, err := w.read(k, p.Contribution == projectionTool)
	if err != nil {
		return nil, refused
	}
	b, err := json.Marshal(view)
	if err != nil {
		return nil, refused
	}
	return wire.MCPToolCallResult{Text: string(b)}, nil
}

func parseCandidate(name wire.MCPToolName, raw wire.MCPToolArguments) (proposal, error) {
	var p proposal
	if name != candidateTool {
		return p, ext.NoContribution(string(name))
	}
	if decode(bytes.NewReader(raw), &p) != nil {
		return p, refused
	}
	return p, nil
}

func (a *app) describe(_ context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolCallParams
	if json.Unmarshal(raw, &params) != nil {
		return nil, refused
	}
	p, err := parseCandidate(params.Contribution, params.Args)
	if err != nil {
		return nil, err
	}
	// Validate on a detached copy. Only do can commit a candidate.
	w, err := a.load(p.Workspace)
	if err != nil || w.submit(p.access, p.candidate) != nil {
		return nil, refused
	}
	summary := fmt.Sprintf(wordsFor(a.locale).submit, w.Title, p.Scope, p.Text)
	if utf8.RuneCountInString(summary) > 2000 {
		return nil, refused
	}
	return wire.MCPToolDescribeResult{Summary: summary}, nil
}

func (a *app) do(_ context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolDoParams
	if json.Unmarshal(raw, &params) != nil || strings.TrimSpace(string(params.RequestID)) == "" {
		return nil, refused
	}
	p, err := parseCandidate(params.Contribution, params.Args)
	if err != nil {
		return nil, err
	}
	err = a.update(p.Workspace, false, func(w *workspace) error { return w.submit(p.access, p.candidate) })
	if err != nil {
		return nil, refused
	}
	return wire.MCPToolCallResult{Text: "Candidate submitted for review."}, nil
}

type words struct{ title, empty, current, decision, file, pending, submit, failed string }

func wordsFor(locale string) words {
	switch {
	case locale == "", strings.HasPrefix(locale, "zh"):
		return words{"方向工作台", "尚无方向。创建或导入方向后，可在这里查看进展。", "当前简报", "已确认", "最新产物", "待审建议 %d 条", "向「%s」提交建议（%s），供审阅。正式简报保持不变。\n%s", "无法读取工作台，请检查存储后重试。"}
	case strings.HasPrefix(locale, "ja"):
		return words{"方針ワークスペース", "方針を作成または読み込むと、ここで進捗を確認できます。", "現在の概要", "確定済み", "最新の成果物", "確認待ちの提案 %d 件", "「%s」に提案（%s）を提出します。正式な概要は変わりません。\n%s", "データを読み込めません。保存先を確認して再試行してください。"}
	default:
		return words{"Direction workspace", "Create or import a direction to see its progress here.", "Current brief", "Confirmed", "Latest artifact", "Pending suggestions · %d", "Submit a suggestion to %s (%s) for review. The current brief will stay unchanged.\n%s", "Cannot read the workspace. Check storage and try again."}
	}
}

func (a *app) render(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	l := wordsFor(r.Locale)
	v := &wire.View{Title: l.title, NoCache: true}
	entries, err := os.ReadDir(filepath.Join(string(a.store), "directions"))
	if a.store == "" || err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, &ext.Error{Code: "unavailable", Message: l.failed}
	}
	for _, e := range entries {
		if !e.IsDir() || !validID.MatchString(e.Name()) {
			continue
		}
		w, err := a.load(e.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, &ext.Error{Code: "unavailable", Message: l.failed}
		}
		section := wire.Section{Title: w.Title}
		add := func(text string) {
			if runes := []rune(text); len(runes) > 600 {
				text = string(runes[:599]) + "…"
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: text})
		}
		if w.Current != "" {
			add(l.current + " · " + w.Current)
		}
		for i := len(w.Decisions) - 1; i >= 0; i-- {
			if d := w.Decisions[i]; d.Status == "confirmed" {
				add(l.decision + " · " + d.Text + " — " + d.Reason)
				break
			}
		}
		var latest artifact
		for _, item := range w.Index {
			if item.Date >= latest.Date {
				latest = item
			}
		}
		if latest.ID != "" {
			add(l.file + " · " + latest.Summary + " · " + latest.Date)
		}
		add(fmt.Sprintf(l.pending, len(w.Candidates)))
		v.Sections = append(v.Sections, section)
	}
	if len(v.Sections) == 0 {
		v.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: l.empty}}}}
	}
	return v, nil
}
