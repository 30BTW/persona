package closeout

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// WorkByReport marks a work state projected directly from an accepted
// report_to_supervisor call during the current turn before stopped-turn triage
// settles it onto the turn's final timestamp.
const WorkByReport = "report"

var (
	reportURLRe = lazyre.New(`https?://[^\s<>"'` + "`" + `]+`)
	reportPRRe  = lazyre.New(`(?i)^https?://[^/\s]+/[^/\s]+/[^/\s]+(?:/pull/[1-9][0-9]*|/-/merge_requests/[1-9][0-9]*)(?:[/?#].*)?$`)
)

// SkipBriefForSupervisedTask reports whether a supervised worker started in slim
// mode with a verified report_to_supervisor channel and no live delivery gate
// can omit closeout_brief/closeout_rules injection.
func SkipBriefForSupervisedTask(supervised, slim, verifiedReportChannel, delivery bool) bool {
	return supervised && slim && verifiedReportChannel && !delivery
}

// SupervisorReportSatisfiesCloseout reports whether a report_to_supervisor kind
// and phase represent a terminal or blocking turn report rather than ordinary
// mid-turn progress.
func SupervisorReportSatisfiesCloseout(kind, phase string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "done", "blocked", "question":
		return true
	}
	return strings.EqualFold(strings.TrimSpace(phase), "waiting")
}

// ReportCoversTurn reports whether a supervisor report recorded at reportAt
// belongs to the turn that started at turnStartedAt (or when no later turn
// start has been observed).
func ReportCoversTurn(reportAt, turnStartedAt time.Time) bool {
	if reportAt.IsZero() {
		return false
	}
	if turnStartedAt.IsZero() {
		return true
	}
	return !reportAt.Before(turnStartedAt)
}

// HasCurrentTurnSupervisorReport reports whether w is an active, unsettled
// supervisor-report closeout covering the current turn.
func HasCurrentTurnSupervisorReport(w proto.WorkState, turnStartedAt time.Time) bool {
	return w.By == WorkByReport && w.Closeout != nil && w.RetiredAt.IsZero() && ReportCoversTurn(w.At, turnStartedAt)
}

// FromSupervisorReport projects an accepted report_to_supervisor payload into a
// proto.Closeout and its structured artifacts. Ordinary progress reports without
// phase "waiting" return ok=false.
func FromSupervisorReport(kind, text string, evidence []string, deliveryPR, phase, waitingOn, waitReason, waitRef string) (proto.Closeout, []proto.WorkArtifact, bool) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	phase = strings.ToLower(strings.TrimSpace(phase))
	waitingOn = strings.ToLower(strings.TrimSpace(waitingOn))
	if !SupervisorReportSatisfiesCloseout(kind, phase) {
		return proto.Closeout{}, nil, false
	}
	deliveryPR = strings.TrimSpace(deliveryPR)
	verified := joinSupervisorEvidence(evidence)
	summary := strings.TrimSpace(Strip(text))
	parsed, parsedArtifacts, hasParsed := Parse(text)
	artifacts := mergeSupervisorArtifacts(collectSupervisorArtifacts(deliveryPR, evidence, waitRef), parsedArtifacts)

	if summary == "" && hasParsed {
		c := parsed
		c.Did = slices.Clone(parsed.Did)
		if deliveryPR != "" && c.Delivery == "" {
			c.Delivery = "pr"
		}
		if c.Verified == "" {
			c.Verified = verified
		}
		firstDid := ""
		if len(c.Did) > 0 {
			firstDid = c.Did[0]
		}
		switch {
		case phase == "waiting":
			c.Status = proto.CloseoutBlocked
			c.Waiting = clip(firstNonBlank(textfmt.OneLine(waitReason), c.Waiting, c.Missing, textfmt.OneLine(firstDid)), 120)
			if u := supervisorWaitUnblock(waitingOn); u != "" {
				c.Unblock = u
			}
		case kind == "blocked":
			c.Status = proto.CloseoutBlocked
			c.Waiting = clip(firstNonBlank(textfmt.OneLine(waitReason), c.Waiting, c.Missing, textfmt.OneLine(firstDid)), 120)
			if u := supervisorWaitUnblock(waitingOn); u != "" {
				c.Unblock = u
			}
		case kind == "question":
			c.Status = proto.CloseoutBlocked
			c.Waiting = clip(firstNonBlank(c.Waiting, c.Missing, textfmt.OneLine(firstDid)), 120)
			c.Unblock = "user"
		}
		return c, artifacts, true
	}

	if summary == "" {
		summary = strings.TrimSpace(text)
	}
	did := supervisorDidLines(summary)
	var c proto.Closeout
	if deliveryPR != "" {
		c.Delivery = "pr"
	}
	c.Verified = verified
	if hasParsed {
		if c.Verified == "" {
			c.Verified = parsed.Verified
		}
		c.Missing = parsed.Missing
		if c.Merged == "" {
			c.Merged = parsed.Merged
		}
		if c.Deployed == "" {
			c.Deployed = parsed.Deployed
		}
		if c.Delivery == "" {
			c.Delivery = parsed.Delivery
		}
		if c.Unblock == "" {
			c.Unblock = parsed.Unblock
		}
	}

	switch {
	case phase == "waiting":
		c.Status = proto.CloseoutBlocked
		c.Waiting = clip(textfmt.CmpOr(textfmt.OneLine(waitReason), textfmt.OneLine(summary)), 120)
		c.Did = did
		if u := supervisorWaitUnblock(waitingOn); u != "" {
			c.Unblock = u
		}
	case kind == "done":
		c.Status = proto.CloseoutDone
		c.Did = did
		if hasParsed && c.Waiting == "" {
			c.Waiting = parsed.Waiting
		}
	case kind == "blocked":
		c.Status = proto.CloseoutBlocked
		c.Waiting = clip(textfmt.CmpOr(textfmt.OneLine(waitReason), textfmt.OneLine(summary)), 120)
		if u := supervisorWaitUnblock(waitingOn); u != "" {
			c.Unblock = u
		}
	case kind == "question":
		c.Status = proto.CloseoutBlocked
		c.Waiting = clip(textfmt.OneLine(summary), 120)
		c.Unblock = "user"
	}
	return c, artifacts, true
}

// Work projects a closeout record and its artifacts into a deterministic rule-based WorkState.
func Work(c proto.Closeout, artifacts []proto.WorkArtifact, lang i18n.Lang, okLabel, skipLabel string) *proto.WorkState {
	disproved := Disproved(c)
	if !disproved && c.Status == proto.CloseoutDone && !AsksOwner(c) {
		w := &proto.WorkState{Phase: proto.WorkDone, Closeout: &c, Artifacts: WorkArtifacts(artifacts), By: "rule"}
		if len(c.Did) > 0 {
			w.Line = textfmt.Clip(textfmt.OneLine(c.Did[0]), 60)
		}
		if w.Line == "" {
			w.Line = i18n.T(lang, "assistant-agents_triage.done")
		}
		return w
	}
	w := &proto.WorkState{Closeout: &c, Artifacts: WorkArtifacts(artifacts), By: "rule"}
	if disproved {
		w.Line = Line(c, lang)
		return w
	}
	var wait string
	switch {
	case WaitsOnPerson(c):
		wait = textfmt.CmpOr(c.Waiting, c.Missing)
	case c.Status == proto.CloseoutBlocked:
		wait = c.Waiting
	}
	if wait == "" {
		w.Line = Line(c, lang)
		return w
	}
	w.Phase, w.Line = proto.WorkBlocked, textfmt.Clip(wait, 60)
	if c.Unblock == "user" {
		w.On = proto.WaitUser
		w.Questions = []proto.Question{{Question: wait, Options: []proto.QuestionOption{
			{Label: okLabel}, {Label: skipLabel},
		}}}
	} else {
		w.On, w.Wait = proto.WaitExternal, textfmt.Clip(wait, 80)
	}
	return w
}

// WorkFromSupervisorReport derives a WorkState tagged with WorkByReport directly
// from an accepted report_to_supervisor payload.
func WorkFromSupervisorReport(kind, text string, evidence []string, deliveryPR, phase, waitingOn, waitReason, waitRef string, lang i18n.Lang, okLabel, skipLabel string) (*proto.WorkState, bool) {
	co, artifacts, ok := FromSupervisorReport(kind, text, evidence, deliveryPR, phase, waitingOn, waitReason, waitRef)
	if !ok {
		return nil, false
	}
	w := Work(co, artifacts, lang, okLabel, skipLabel)
	w.By = WorkByReport
	return w, true
}

// MergeSupervisorWork enriches a task-runtime WorkState with the closeout,
// artifacts, and summary line captured from the current turn's supervisor report.
func MergeSupervisorWork(runtime, report *proto.WorkState, genericDone string) *proto.WorkState {
	if report == nil || report.Closeout == nil {
		return runtime
	}
	rep := CloneWorkState(*report)
	if runtime == nil || runtime.Phase == "" {
		rep.By = "rule"
		return &rep
	}
	out := CloneWorkState(*runtime)
	out.Closeout = rep.Closeout
	if len(out.Artifacts) == 0 && len(rep.Artifacts) > 0 {
		out.Artifacts = rep.Artifacts
	}
	if (out.Line == "" || out.Line == genericDone) && rep.Line != "" {
		out.Line = rep.Line
	}
	return &out
}

// CloneWorkState returns a deep copy of w's mutable closeout, artifact, and question fields.
func CloneWorkState(w proto.WorkState) proto.WorkState {
	if w.Agent != nil {
		v := *w.Agent
		w.Agent = &v
	}
	if w.Link != nil {
		v := *w.Link
		w.Link = &v
	}
	if w.Artifacts != nil {
		w.Artifacts = slices.Clone(w.Artifacts)
	}
	if w.Closeout != nil {
		v := *w.Closeout
		v.Did = slices.Clone(v.Did)
		if v.Checked != nil {
			c := *v.Checked
			v.Checked = &c
		}
		w.Closeout = &v
	}
	if w.CI != nil {
		v := *w.CI
		w.CI = &v
	}
	if w.Questions != nil {
		qs := slices.Clone(w.Questions)
		for i := range qs {
			qs[i].Options = slices.Clone(qs[i].Options)
		}
		w.Questions = qs
	}
	return w
}

// Checked projects a PR deployment probe result into CloseoutChecked.
func Checked(state, merge, sha string, byHead, notMerged bool) *proto.CloseoutChecked {
	switch state {
	case "in":
		checked := &proto.CloseoutChecked{Deployed: proto.CloseoutYes, LocalDeployment: byHead && !strings.EqualFold(sha, merge)}
		if merge != "" {
			checked.Merged = proto.CloseoutYes
		} else if notMerged {
			checked.Merged = proto.CloseoutNo
		}
		return checked
	case "out":
		return &proto.CloseoutChecked{Merged: proto.CloseoutYes, Deployed: proto.CloseoutNo}
	case "unmerged":
		return &proto.CloseoutChecked{Merged: proto.CloseoutNo, Deployed: proto.CloseoutNo}
	case "not_in":
		checked := &proto.CloseoutChecked{Deployed: proto.CloseoutNo}
		if merge != "" {
			checked.Merged = proto.CloseoutYes
		}
		return checked
	}
	if merge != "" {
		return &proto.CloseoutChecked{Merged: proto.CloseoutYes}
	}
	return nil
}

// TriageWork projects a triage model's structured classification fields into a bounded WorkState.
func TriageWork(
	phase, on, line string,
	artifacts []proto.WorkArtifact,
	hasWait bool, waitWhat, waitThen string, waitMinutes int, waitAgent string, waitRisky bool,
	hasLink bool, linkURL string, linkMinutes int,
	others map[string]proto.WorkAgent,
	now time.Time,
	lang i18n.Lang,
) *proto.WorkState {
	w := &proto.WorkState{Line: textfmt.Clip(textfmt.OneLine(line), 60)}
	if len(artifacts) > 5 {
		artifacts = artifacts[:5]
	}
	for _, a := range artifacts {
		kind := proto.WorkArtifactKind(strings.ToLower(strings.TrimSpace(string(a.Kind))))
		if slices.Contains([]proto.WorkArtifactKind{proto.WorkArtifactPR, proto.WorkArtifactCommit, proto.WorkArtifactDoc,
			proto.WorkArtifactBuild, proto.WorkArtifactURL, "file"}, kind) && strings.TrimSpace(a.Ref) != "" {
			w.Artifacts = append(w.Artifacts, proto.WorkArtifact{Kind: kind, Ref: textfmt.Clip(strings.TrimSpace(a.Ref), 300)})
		}
	}
	switch proto.WorkPhase(strings.ToLower(strings.TrimSpace(phase))) {
	case proto.WorkDone:
		w.Phase = proto.WorkDone
		if w.Line == "" {
			w.Line = i18n.T(lang, "assistant-agents_triage.done")
		}
		return w
	case proto.WorkBlocked:
		w.Phase = proto.WorkBlocked
	default:
		return &proto.WorkState{}
	}
	w.On = strings.ToLower(strings.TrimSpace(on))
	if hasWait {
		w.Wait, w.Then, w.Every = textfmt.Clip(textfmt.OneLine(waitWhat), 80), textfmt.Clip(textfmt.OneLine(waitThen), 80), waitMinutes
		if a, ok := others[strings.TrimSpace(waitAgent)]; ok && w.On == proto.WaitAgent {
			w.Agent = &a
		}
		if waitRisky {
			w.On = proto.WaitUser
		}
	}
	switch w.On {
	case proto.WaitAgent:
		if w.Agent == nil {
			w.On = proto.WaitExternal
		}
	case proto.WaitExternal, proto.WaitUser:
	default:
		w.On = proto.WaitUser
	}
	if (w.On == proto.WaitExternal || w.On == proto.WaitAgent) && w.Wait == "" {
		w.Wait = w.Line
	}
	if w.On == proto.WaitUser && hasLink {
		w.Link = &proto.WorkLink{URL: strings.TrimSpace(linkURL)}
		if linkMinutes > 0 && linkMinutes <= 24*60 {
			w.Link.ExpiresAt = now.Add(time.Duration(linkMinutes) * time.Minute).UTC()
		}
	}
	if w.Line == "" {
		w.Line = i18n.T(lang, "assistant-agents_triage.waiting_for_you")
	}
	return w
}

func supervisorWaitUnblock(waitingOn string) string {
	switch waitingOn {
	case "user":
		return "user"
	case "":
		return ""
	default:
		return "other"
	}
}

func supervisorDidLines(text string) []string {
	var out []string
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*•"))
		if line == "" {
			continue
		}
		out = append(out, clip(line, 200))
		if len(out) == 3 {
			break
		}
	}
	return out
}

func joinSupervisorEvidence(evidence []string) string {
	var parts []string
	for _, item := range evidence {
		if item = strings.TrimSpace(item); item != "" {
			parts = append(parts, item)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return clip(strings.Join(parts, "; "), 300)
}

func collectSupervisorArtifacts(deliveryPR string, evidence []string, waitRef string) []proto.WorkArtifact {
	var out []proto.WorkArtifact
	seen := map[string]bool{}
	add := func(kind proto.WorkArtifactKind, ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || len(out) >= 5 {
			return
		}
		ref = clip(ref, 300)
		if seen[ref] {
			return
		}
		seen[ref] = true
		out = append(out, proto.WorkArtifact{Kind: kind, Ref: ref})
	}
	if deliveryPR != "" {
		add(proto.WorkArtifactPR, deliveryPR)
	}
	scanURLs := func(raw string) {
		for _, match := range reportURLRe.FindAllString(raw, -1) {
			u := strings.TrimRight(match, ".,;:!?)]}>")
			if u == "" {
				continue
			}
			if reportPRRe.MatchString(u) {
				add(proto.WorkArtifactPR, u)
			} else {
				add(proto.WorkArtifactURL, u)
			}
		}
	}
	for _, item := range evidence {
		scanURLs(item)
	}
	if waitRef != "" {
		scanURLs(waitRef)
	}
	return out
}

func mergeSupervisorArtifacts(primary, secondary []proto.WorkArtifact) []proto.WorkArtifact {
	if len(secondary) == 0 {
		return primary
	}
	out := make([]proto.WorkArtifact, 0, min(5, len(primary)+len(secondary)))
	seen := make(map[string]bool, len(primary)+len(secondary))
	for _, list := range [][]proto.WorkArtifact{primary, secondary} {
		for _, a := range list {
			ref := strings.TrimSpace(a.Ref)
			if ref == "" || seen[ref] {
				continue
			}
			seen[ref] = true
			out = append(out, proto.WorkArtifact{Kind: a.Kind, Ref: clip(ref, 300)})
			if len(out) >= 5 {
				return out
			}
		}
	}
	return out
}

func firstNonBlank(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
