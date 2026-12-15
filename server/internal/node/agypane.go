package node

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

type agyRawReports struct {
	herdr string
	hook  string
}

func (r agyRawReports) single() (string, bool) {
	if r.herdr == r.hook {
		return r.herdr, r.herdr != ""
	}
	if r.herdr == "" {
		return r.hook, true
	}
	if r.hook == "" {
		return r.herdr, true
	}
	return "", false
}

type agyPaneBinding struct {
	conversation string
	verified     bool
	// verifiedFor caches the exact (herdr, hook) reporter pair that already resolved
	// definitively to this verified binding (e.g. herdr=subagent, hook=parent), avoiding
	// repeated disk probes while concurrent subagents run (#32816).
	verifiedFor agyRawReports
}

type agyTranscriptKind uint8

const (
	agyTranscriptMissing agyTranscriptKind = iota
	agyTranscriptUnreadable
	agyTranscriptEmpty
	agyTranscriptNormal
	agyTranscriptSubagent
)

type agyCandidateDecision uint8

const (
	agyCandidateSubagent agyCandidateDecision = iota
	agyCandidatePending
	agyCandidateNormal
	agyCandidateUnverified
)

type agyParentSubagentInfo struct {
	file      os.FileInfo
	path      string
	hasInvoke bool
	children  map[string]bool
}

var (
	agyEmbeddedUUIDRe   = lazyre.New(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	agySubagentSenderRe = lazyre.New(`(?i)\bsender=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)
)

// reportedAgyConversation is the conversation herdr's antigravity-cli integration reports for a pane's row. Persona's own
// hooks report too (agyhooks.go): agyReportedLocked is the two together.
func reportedAgyConversation(a host.Agent) string {
	s := a.AgentSession
	if a.Agent == agyAgent && s != nil && (s.Source == "herdr:antigravity_cli" || s.Source == agyPresenceSource) &&
		s.Agent == agyAgent && s.Kind == "id" && uuidRe.MatchString(s.Value) {
		return s.Value
	}
	return ""
}

// agyIsClearedLocked reports whether conversation has been excluded on pane by session.clear.
func (n *Node) agyIsClearedLocked(pane, conversation string) bool {
	return conversation != "" && n.agyCleared[pane][conversation]
}

// addAgyClearedLocked records conversation as excluded on pane after session.clear.
func (n *Node) addAgyClearedLocked(pane, conversation string) {
	if pane == "" || conversation == "" {
		return
	}
	if n.agyCleared == nil {
		n.agyCleared = map[string]map[string]bool{}
	}
	set := n.agyCleared[pane]
	if set == nil {
		set = map[string]bool{}
		n.agyCleared[pane] = set
	}
	set[conversation] = true
}

// removeAgyClearedLocked removes conversation from pane's excluded set.
func (n *Node) removeAgyClearedLocked(pane, conversation string) {
	set := n.agyCleared[pane]
	if len(set) == 0 || conversation == "" {
		return
	}
	delete(set, conversation)
	if len(set) == 0 {
		delete(n.agyCleared, pane)
	}
}

// agyClearedCopyLocked returns a snapshot of pane's excluded conversations for lock-free disk probes.
func (n *Node) agyClearedCopyLocked(pane string) map[string]bool {
	set := n.agyCleared[pane]
	if len(set) == 0 {
		return nil
	}
	cp := make(map[string]bool, len(set))
	for k := range set {
		cp[k] = true
	}
	return cp
}

// agyIsSubagentOfCleared reports whether candidate is a subagent of any cleared parent conversation,
// walking sender=<uuid> chains directly (even if the cleared parent's own transcript is missing or empty).
// Callers must NOT hold n.mu (may probe transcripts on disk).
func (n *Node) agyIsSubagentOfCleared(candidate string, cleared map[string]bool) bool {
	if candidate == "" || len(cleared) == 0 {
		return false
	}
	if cleared[candidate] {
		return true
	}
	dir := n.agyRootFor(candidate)
	kind, sender := probeAgyConversationWithSender(dir, candidate)
	if kind == agyTranscriptSubagent {
		seen := map[string]bool{strings.ToLower(candidate): true}
		cur := candidate
		curKind, curSender := kind, sender
		for hop := range 4 {
			if curKind != agyTranscriptSubagent || curSender == "" || seen[curSender] {
				break
			}
			if cleared[curSender] {
				return true
			}
			if hop == 3 {
				break
			}
			seen[curSender] = true
			cur = curSender
			curKind, curSender = probeAgyConversationWithSender(n.agyRootFor(cur), cur)
		}
	}
	if kind != agyTranscriptNormal {
		lc := strings.ToLower(candidate)
		for parent := range cleared {
			if n.agyParentSubagents(n.agyRootFor(parent), parent).children[lc] {
				return true
			}
		}
	}
	return false
}

// agyHerdrReportedLocked returns the host-reported Antigravity conversation for a, suppressing any
// previous conversation excluded by session.clear (n.agyCleared).
func (n *Node) agyHerdrReportedLocked(a host.Agent) string {
	conv := reportedAgyConversation(a)
	if n.agyIsClearedLocked(a.PaneID, conv) {
		return ""
	}
	return conv
}

// agyHookReportedLocked returns the hook-reported Antigravity conversation for pane, suppressing any
// previous conversation excluded by session.clear (n.agyCleared).
func (n *Node) agyHookReportedLocked(pane string) string {
	conv := n.agyReports[pane].conversation
	if n.agyIsClearedLocked(pane, conv) {
		return ""
	}
	return conv
}

// agyPaneHasRawLocked reports whether any unfiltered host snapshot (including pre-enrichment host reports)
// or hook report for pane still carries conversation.
func (n *Node) agyPaneHasRawLocked(pane, conversation string) bool {
	if conversation == "" {
		return false
	}
	if n.agyReports[pane].conversation == conversation {
		return true
	}
	for _, byPane := range n.hostAgyRaw {
		if byPane[pane] == conversation {
			return true
		}
	}
	for _, agents := range n.hostAgents {
		for _, raw := range agents {
			if raw.PaneID == pane && reportedAgyConversation(raw) == conversation {
				return true
			}
		}
	}
	return false
}

// agyReportedLocked is the conversation the pane's agy row has been reported in, by herdr's integration or by
// Persona's own hook (agyhooks.go). The two must agree: when both speak and differ, nothing is known.
func (n *Node) agyReportedLocked(a host.Agent) string {
	if a.Agent != agyAgent {
		return ""
	}
	herdr := n.agyHerdrReportedLocked(a)
	hook := n.agyHookReportedLocked(a.PaneID)
	if herdr != "" && hook != "" && herdr != hook {
		return ""
	}
	return cmp.Or(herdr, hook)
}

// agyReported is agyReportedLocked for a caller that does not hold n.mu.
func (n *Node) agyReported(a host.Agent) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.agyReportedLocked(a)
}

// rawAgyConversationLocked checks the latest raw snapshots of every engine as well as the pane row.
// The row ID is pane-derived. Cwd and previously bound session IDs cannot identify
// a native conversation, and ambiguous reports do not authorize a read or resume.
func (n *Node) rawAgyConversationLocked(id, pane string) string {
	a := n.agents[id]
	conversation := n.agyReportedLocked(a)
	if conversation == "" || a.PaneID != pane || id != otherSession(a) {
		return ""
	}
	matches := 0
	for _, agents := range n.hostAgents {
		for _, raw := range agents {
			reported := n.agyReportedLocked(raw)
			if raw.PaneID == pane {
				if reported != conversation {
					return ""
				}
				matches++
			} else if n.agyPaneClaimsLocked(raw, conversation) {
				return ""
			}
		}
	}
	if matches != 1 {
		return ""
	}
	return conversation
}

// rawAgyReportsLocked returns the uncontested per-pane (herdr, hook) report pair for id/pane.
// Unlike rawAgyConversationLocked, it preserves a pair where herdr and hook report different
// UUIDs so agyConversation can reconcile parent and built-in subagent reports off-lock (#32816),
// while still rejecting missing rows, duplicate pane entries, and cross-pane contention.
func (n *Node) rawAgyReportsLocked(id, pane string) (agyRawReports, bool) {
	a := n.agents[id]
	if a.Agent != agyAgent || a.PaneID != pane || id != otherSession(a) {
		return agyRawReports{}, false
	}
	rep := agyRawReports{
		herdr: n.agyHerdrReportedLocked(a),
		hook:  n.agyHookReportedLocked(a.PaneID),
	}
	if rep.herdr == "" && rep.hook == "" {
		return agyRawReports{}, false
	}
	matches := 0
	for _, agents := range n.hostAgents {
		for _, raw := range agents {
			if raw.PaneID == pane {
				if raw.Agent != agyAgent ||
					n.agyHerdrReportedLocked(raw) != rep.herdr ||
					n.agyHookReportedLocked(raw.PaneID) != rep.hook {
					return agyRawReports{}, false
				}
				matches++
			} else {
				if rep.herdr != "" && n.agyPaneClaimsLocked(raw, rep.herdr) {
					return agyRawReports{}, false
				}
				if rep.hook != "" && rep.hook != rep.herdr && n.agyPaneClaimsLocked(raw, rep.hook) {
					return agyRawReports{}, false
				}
			}
		}
	}
	if matches != 1 {
		return agyRawReports{}, false
	}
	return rep, true
}

func (n *Node) agyConversationClaimedElsewhereLocked(pane, conversation string) bool {
	for _, agents := range n.hostAgents {
		for _, raw := range agents {
			if raw.PaneID != pane && n.agyPaneClaimsLocked(raw, conversation) {
				return true
			}
		}
	}
	return false
}

// A disagreement invalidates the reporting pane's own identity. Both reports still count against other panes so
// neither conversation is exposed while ownership is contested. Cleared conversations for this pane are ignored.
func (n *Node) agyPaneClaimsLocked(a host.Agent, conversation string) bool {
	return a.Agent == agyAgent && (n.agyHerdrReportedLocked(a) == conversation ||
		n.agyHookReportedLocked(a.PaneID) == conversation)
}

// isAgySubagentHead reports whether a conversation's opening step indicates a built-in
// subagent conversation rather than a user-initiated or system-wake session.
func isAgySubagentHead(stepType, stepSource string) bool {
	typ := strings.ToUpper(strings.TrimSpace(stepType))
	src := strings.ToUpper(strings.TrimSpace(stepSource))
	if typ == "SYSTEM_MESSAGE" || typ == "CORTEX_STEP_TYPE_SYSTEM_MESSAGE" {
		return true
	}
	// Do not classify source=="SYSTEM" alone (e.g. SYSTEM-sourced USER_INPUT wake/background
	// steps or ERROR_MESSAGE steps) as a subagent: only explicit non-user, non-system
	// USER_INPUT sources (such as SUBAGENT) qualify without a SYSTEM_MESSAGE header.
	if typ == "USER_INPUT" && src != "" && src != "USER_EXPLICIT" && src != "SYSTEM" {
		return true
	}
	return false
}

func probeAgyTranscriptFile(root *os.Root, rel string) (agyTranscriptKind, string) {
	info, err := root.Stat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return agyTranscriptMissing, ""
		}
		return agyTranscriptUnreadable, ""
	}
	if !info.Mode().IsRegular() {
		return agyTranscriptMissing, ""
	}
	f, err := root.Open(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return agyTranscriptMissing, ""
		}
		return agyTranscriptUnreadable, ""
	}
	defer f.Close()

	r := bufio.NewReader(f)
	for range 64 {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				// Ignore any trailing line without a newline so in-progress writes wait for completion.
				return agyTranscriptEmpty, ""
			}
			return agyTranscriptUnreadable, ""
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var head struct {
			Type    string `json:"type"`
			Source  string `json:"source"`
			Content string `json:"content"`
		}
		if json.Unmarshal(line, &head) != nil {
			continue
		}
		if head.Type == "" && head.Source == "" {
			continue
		}
		if isAgySubagentHead(head.Type, head.Source) {
			var sender string
			if m := agySubagentSenderRe.FindStringSubmatch(head.Content); len(m) == 2 {
				sender = strings.ToLower(m[1])
			}
			return agyTranscriptSubagent, sender
		}
		return agyTranscriptNormal, ""
	}
	return agyTranscriptEmpty, ""
}

func probeAgyConversationWithSender(dir, conversation string) (agyTranscriptKind, string) {
	if dir == "" || conversation == "" || !uuidRe.MatchString(conversation) {
		return agyTranscriptMissing, ""
	}
	root, err := agyBrain(dir, conversation)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return agyTranscriptMissing, ""
		}
		return agyTranscriptUnreadable, ""
	}
	defer root.Close()

	kind, sender := probeAgyTranscriptFile(root, agyTranscriptPath)
	if kind == agyTranscriptMissing || kind == agyTranscriptEmpty {
		if full, fullSender := probeAgyTranscriptFile(root, agyFullTranscriptPath); full == agyTranscriptSubagent || full == agyTranscriptNormal {
			return full, fullSender
		}
	}
	return kind, sender
}

func probeAgyConversation(dir, conversation string) agyTranscriptKind {
	kind, _ := probeAgyConversationWithSender(dir, conversation)
	return kind
}

// resolveAgySubagentParent walks sender=<uuid> references in opening SYSTEM_MESSAGE
// steps up to 4 hops to recover the owning normal parent conversation when cold-binding
// a pane whose herdr report was overwritten by a subagent PreInvocation hook.
func resolveAgySubagentParent(dir, subagent string) string {
	seen := map[string]bool{strings.ToLower(subagent): true}
	cur := subagent
	for range 4 {
		kind, sender := probeAgyConversationWithSender(dir, cur)
		if kind != agyTranscriptSubagent || sender == "" || seen[sender] {
			return ""
		}
		seen[sender] = true
		parentKind, _ := probeAgyConversationWithSender(dir, sender)
		if parentKind == agyTranscriptNormal {
			return sender
		}
		cur = sender
	}
	return ""
}

func extractAgyParentSubagents(root *os.Root, raw []byte, parent string) (bool, map[string]bool) {
	if !bytes.Contains(raw, []byte("invoke_subagent")) &&
		!bytes.Contains(raw, []byte("send_message")) &&
		!bytes.Contains(raw, []byte("manage_subagents")) {
		return false, nil
	}
	steps, _ := parseAgySteps(raw, parent)
	var hasInvoke bool
	var children map[string]bool
	addChild := func(id string) {
		id = strings.ToLower(strings.TrimSpace(id))
		if !uuidRe.MatchString(id) || strings.EqualFold(id, parent) {
			return
		}
		if children == nil {
			children = make(map[string]bool)
		}
		children[id] = true
	}

	var plannerCalls []string
	var plannerSeq int
	var plannerHasIndex bool
	var sawOtherBetween bool
	for _, step := range steps {
		switch step.Type {
		case "PLANNER_RESPONSE":
			plannerCalls = plannerCalls[:0]
			plannerSeq = 0
			plannerHasIndex = false
			sawOtherBetween = false
			if len(step.ToolCalls) > 0 {
				plannerCalls = make([]string, len(step.ToolCalls))
				plannerSeq = step.seq
				plannerHasIndex = step.Index != nil && *step.Index >= 0
			}
			for k, tc := range step.ToolCalls {
				if tc == nil {
					continue
				}
				plannerCalls[k] = tc.Name
				switch tc.Name {
				case "invoke_subagent":
					hasInvoke = true
				case "send_message":
					var args map[string]json.RawMessage
					if json.Unmarshal(tc.Args, &args) == nil {
						if recipient := agyToolString(args["Recipient"]); recipient != "" {
							hasInvoke = true
							addChild(recipient)
						}
					}
				case "manage_subagents":
					var args map[string]json.RawMessage
					if json.Unmarshal(tc.Args, &args) == nil {
						if cids := agyToolStringSlice(args["ConversationIds"]); len(cids) > 0 {
							hasInvoke = true
							for _, cid := range cids {
								addChild(cid)
							}
						}
					}
				}
			}
		case "USER_INPUT", "ERROR_MESSAGE":
			plannerCalls = plannerCalls[:0]
			plannerSeq = 0
			plannerHasIndex = false
			sawOtherBetween = false
		case "GENERIC":
			callName := ""
			if len(plannerCalls) > 0 {
				idx := step.seq - plannerSeq - 1
				if !sawOtherBetween && plannerHasIndex && step.Index != nil && *step.Index >= 0 && idx >= 0 && idx < len(plannerCalls) {
					callName = plannerCalls[idx]
					plannerCalls[idx] = ""
				} else {
					for i, name := range plannerCalls {
						if name != "" {
							callName = name
							plannerCalls[i] = ""
							break
						}
					}
				}
			}
			if callName != "invoke_subagent" {
				continue
			}
			for _, match := range agyEmbeddedUUIDRe.FindAllString(step.Content, -1) {
				addChild(match)
			}
			if root != nil && step.Error == "" && (slices.Contains(step.TruncatedFields, "content") || transcript.IsAntigravityExternalOutputNotice(agyToolOutput(step.Content))) {
				path := filepath.Join(".system_generated", "steps", fmt.Sprint(step.seq-1), "output.txt")
				if output, err := agyReadFile(root, path); err == nil {
					for _, match := range agyEmbeddedUUIDRe.FindAllString(string(output), -1) {
						addChild(match)
					}
				}
			}
		default:
			sawOtherBetween = true
		}
	}
	return hasInvoke, children
}

func (n *Node) agyParentSubagents(dir, parent string) agyParentSubagentInfo {
	if dir == "" || parent == "" || !uuidRe.MatchString(parent) {
		return agyParentSubagentInfo{}
	}
	root, err := agyBrain(dir, parent)
	if err != nil {
		return agyParentSubagentInfo{}
	}
	defer root.Close()

	rel := agyTranscriptPath
	info, err := root.Stat(rel)
	if err != nil || !info.Mode().IsRegular() {
		rel = agyFullTranscriptPath
		info, err = root.Stat(rel)
		if err != nil || !info.Mode().IsRegular() {
			return agyParentSubagentInfo{}
		}
	}

	key := filepath.Join(dir, parent)
	n.mu.Lock()
	if n.agyParentSubs != nil {
		if cached, ok := n.agyParentSubs.get(key); ok && cached.path == rel && sameAgyFile(info, cached.file) && time.Since(info.ModTime()) > time.Second {
			n.mu.Unlock()
			return cached
		}
	}
	n.mu.Unlock()

	raw, err := root.ReadFile(rel)
	if err != nil {
		return agyParentSubagentInfo{}
	}
	raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	hasInvoke, children := extractAgyParentSubagents(root, raw, parent)
	entry := agyParentSubagentInfo{file: info, path: rel, hasInvoke: hasInvoke, children: children}

	n.mu.Lock()
	if n.agyParentSubs == nil {
		n.agyParentSubs = newLRU[string, agyParentSubagentInfo](256)
	}
	n.agyParentSubs.put(key, entry)
	n.mu.Unlock()
	return entry
}

func (n *Node) classifyAgyCandidate(dir, parent, candidate string) agyCandidateDecision {
	kind := probeAgyConversation(dir, candidate)
	if kind == agyTranscriptSubagent {
		return agyCandidateSubagent
	}
	parentInfo := n.agyParentSubagents(dir, parent)
	if parentInfo.children[strings.ToLower(candidate)] {
		return agyCandidateSubagent
	}
	switch kind {
	case agyTranscriptNormal:
		return agyCandidateNormal
	case agyTranscriptEmpty, agyTranscriptUnreadable:
		return agyCandidatePending
	default: // agyTranscriptMissing
		if parentInfo.hasInvoke {
			return agyCandidatePending
		}
		return agyCandidateUnverified
	}
}

type agyResolvedReport struct {
	binding    agyPaneBinding
	keepBound  bool
	clearedSub bool
	confirmed  bool
}

// agyIsChildOfParent reports whether candidate is a built-in subagent owned by parent
// (either via its SYSTEM_MESSAGE sender chain, listed in parent's subagent invocations,
// or a sender-less subagent transcript while parent has invoked subagents).
func (n *Node) agyIsChildOfParent(parent, candidate string) bool {
	if parent == "" || candidate == "" || strings.EqualFold(parent, candidate) {
		return false
	}
	dir := n.agyRootFor(candidate)
	kind, sender := probeAgyConversationWithSender(dir, candidate)
	if kind == agyTranscriptSubagent {
		if resolved := resolveAgySubagentParent(dir, candidate); resolved != "" {
			return strings.EqualFold(resolved, parent)
		}
		if sender != "" && !strings.EqualFold(sender, parent) {
			return false
		}
		return n.agyParentSubagents(n.agyRootFor(parent), parent).hasInvoke
	}
	if kind != agyTranscriptNormal {
		return n.agyParentSubagents(n.agyRootFor(parent), parent).children[strings.ToLower(candidate)]
	}
	return false
}

func (n *Node) resolveAgyReport(raw string, bound agyPaneBinding, cleared map[string]bool) agyResolvedReport {
	if len(cleared) > 0 && n.agyIsSubagentOfCleared(raw, cleared) {
		return agyResolvedReport{
			binding:    agyPaneBinding{conversation: bound.conversation, verified: bound.verified},
			keepBound:  bound.conversation != "",
			clearedSub: true,
		}
	}
	dir := n.agyRootFor(raw)
	if bound.conversation == "" || bound.conversation == raw {
		switch probeAgyConversation(dir, raw) {
		case agyTranscriptSubagent:
			if parent := resolveAgySubagentParent(dir, raw); parent != "" {
				return agyResolvedReport{
					binding:   agyPaneBinding{conversation: parent, verified: true},
					confirmed: true,
				}
			}
			return agyResolvedReport{}
		case agyTranscriptNormal:
			return agyResolvedReport{
				binding:   agyPaneBinding{conversation: raw, verified: true},
				confirmed: true,
			}
		default:
			return agyResolvedReport{
				binding: agyPaneBinding{conversation: raw, verified: false},
			}
		}
	}
	switch n.classifyAgyCandidate(dir, bound.conversation, raw) {
	case agyCandidateSubagent:
		return agyResolvedReport{
			binding:   agyPaneBinding{conversation: bound.conversation, verified: bound.verified},
			keepBound: true,
			confirmed: bound.verified,
		}
	case agyCandidatePending:
		return agyResolvedReport{
			binding:   agyPaneBinding{conversation: bound.conversation, verified: bound.verified},
			keepBound: true,
		}
	case agyCandidateNormal:
		return agyResolvedReport{
			binding:   agyPaneBinding{conversation: raw, verified: true},
			confirmed: true,
		}
	default: // agyCandidateUnverified
		return agyResolvedReport{
			binding: agyPaneBinding{conversation: raw, verified: false},
		}
	}
}

// agyConversation resolves the pane's active parent agy conversation while ignoring
// built-in subagent conversation IDs reported via inherited HERDR_PANE_ID hooks (#13336, #32816).
func (n *Node) agyConversation(id, pane string) string {
	for range 3 {
		n.mu.Lock()
		rep, ok := n.rawAgyReportsLocked(id, pane)
		if !ok {
			delete(n.agyBound, pane)
			n.mu.Unlock()
			return ""
		}
		bound := n.agyBound[pane]
		if bound.conversation != "" && n.agyConversationClaimedElsewhereLocked(pane, bound.conversation) {
			bound = agyPaneBinding{}
			delete(n.agyBound, pane)
		}
		if bound.verified && bound.conversation != "" && !n.agyIsClearedLocked(pane, bound.conversation) {
			if single, isSingle := rep.single(); isSingle && bound.conversation == single {
				n.mu.Unlock()
				return single
			}
			if bound.verifiedFor == rep && rep != (agyRawReports{}) {
				n.mu.Unlock()
				return bound.conversation
			}
		}
		cleared := n.agyClearedCopyLocked(pane)
		n.mu.Unlock()

		var next agyPaneBinding
		var result string
		var keepBound bool
		var confirmed bool

		if single, isSingle := rep.single(); isSingle {
			res := n.resolveAgyReport(single, bound, cleared)
			next = res.binding
			keepBound = res.keepBound
			confirmed = res.confirmed
			result = next.conversation
		} else {
			herdrRes := n.resolveAgyReport(rep.herdr, bound, cleared)
			hookRes := n.resolveAgyReport(rep.hook, bound, cleared)
			switch {
			case herdrRes.clearedSub && hookRes.clearedSub:
				if bound.conversation != "" {
					next = agyPaneBinding{conversation: bound.conversation, verified: bound.verified}
					keepBound = true
					result = bound.conversation
				}
			case herdrRes.clearedSub:
				next = hookRes.binding
				keepBound = hookRes.keepBound
				result = next.conversation
			case hookRes.clearedSub:
				next = herdrRes.binding
				keepBound = herdrRes.keepBound
				result = next.conversation
			default:
				if herdrRes.binding.conversation != "" && herdrRes.binding.verified &&
					hookRes.binding.conversation != herdrRes.binding.conversation &&
					n.agyIsChildOfParent(herdrRes.binding.conversation, rep.hook) {
					hookRes = agyResolvedReport{
						binding:   herdrRes.binding,
						confirmed: herdrRes.confirmed,
					}
				} else if hookRes.binding.conversation != "" && hookRes.binding.verified &&
					herdrRes.binding.conversation != hookRes.binding.conversation &&
					n.agyIsChildOfParent(hookRes.binding.conversation, rep.herdr) {
					herdrRes = agyResolvedReport{
						binding:   hookRes.binding,
						confirmed: hookRes.confirmed,
					}
				}
				if herdrRes.binding.conversation != "" && herdrRes.binding.conversation == hookRes.binding.conversation {
					next = agyPaneBinding{
						conversation: herdrRes.binding.conversation,
						verified:     herdrRes.binding.verified || hookRes.binding.verified,
					}
					keepBound = herdrRes.keepBound || hookRes.keepBound
					confirmed = herdrRes.confirmed && hookRes.confirmed
					result = next.conversation
				}
			}
		}
		if next.verified && confirmed {
			next.verifiedFor = rep
		}

		n.mu.Lock()
		cur, curOK := n.rawAgyReportsLocked(id, pane)
		if !curOK || cur != rep {
			n.mu.Unlock()
			continue
		}
		if n.agyIsClearedLocked(pane, next.conversation) {
			delete(n.agyBound, pane)
			n.mu.Unlock()
			return ""
		}
		if next.conversation != "" {
			newCleared := false
			for c := range n.agyCleared[pane] {
				if !cleared[c] {
					newCleared = true
					break
				}
			}
			if newCleared {
				n.mu.Unlock()
				continue
			}
		}
		if next.conversation != "" && n.agyConversationClaimedElsewhereLocked(pane, next.conversation) {
			delete(n.agyBound, pane)
			n.mu.Unlock()
			if keepBound {
				continue
			}
			return ""
		}
		if next.conversation == "" {
			delete(n.agyBound, pane)
		} else {
			if n.agyBound == nil {
				n.agyBound = make(map[string]agyPaneBinding)
			}
			n.agyBound[pane] = next
			if n.agyShown == nil {
				n.agyShown = make(map[string]agyShown)
			}
			n.agyShown[id] = agyShown{conversation: next.conversation, at: time.Now()}
		}
		n.mu.Unlock()
		return result
	}
	return ""
}

// agyNotice is a pane's history while its conversation is not known: one notice, in the node's own language like its
// other lines (one watch serves every client of the session); the hub says it in each client's (transcript_text.go).
func agyNotice(id string) agyHistory {
	return agyHistory{token: "agy-pane:" + id, seq: 1, items: []proto.Item{{
		ID: "agy#0", Seq: 1, Role: "system", Kind: "notice", Text: i18n.T(i18n.Default, "node-engine.agy_pane_integration"), TS: time.Now().UTC(),
	}}}
}

type agyWatch struct {
	pane, history, conversation string
	since                       int
	file                        *agyPaneFiles
	stepHashes                  map[int][32]byte
}

type agyWatchBaseline struct {
	history    string
	stepHashes map[int][32]byte
	fromWatch  bool
}

func agyCopyStepHashes(src map[int][32]byte, maxSeq int) map[int][32]byte {
	if len(src) == 0 {
		return nil
	}
	hashes := make(map[int][32]byte, len(src))
	for seq, sum := range src {
		if seq <= maxSeq {
			hashes[seq] = sum
		}
	}
	if len(hashes) == 0 {
		return nil
	}
	return hashes
}

func (n *Node) agyWatchBaselineFor(id string) (agyWatchBaseline, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyWatchHashes == nil {
		return agyWatchBaseline{}, false
	}
	return n.agyWatchHashes.get(id)
}

func (n *Node) agyRecordWatchBaseline(id, history string, hashes map[int][32]byte, fromWatch bool) {
	if history == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyWatchHashes == nil {
		n.agyWatchHashes = newLRU[string, agyWatchBaseline](256)
	}
	if !fromWatch {
		if cur, ok := n.agyWatchHashes.get(id); ok && cur.fromWatch && cur.history == history {
			return
		}
	}
	n.agyWatchHashes.put(id, agyWatchBaseline{
		history:    history,
		stepHashes: hashes,
		fromWatch:  fromWatch,
	})
}

type agyPaneFiles struct {
	source                  string
	primary, full, receipts os.FileInfo
	unverifiedAppend        bool
	screen                  int // the version of the screen errors read in (agyScreenErrors)
}

func sameAgyFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

func agyStepsHistory(conversation string) agyHistory {
	return agyHistory{token: "agy-pane:" + conversation + ":steps:context-resources-v2:lazy-media:checkpoints:wakes:file-links:full-text:tool-headers"}
}

func (n *Node) agyReadLock(conversation string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(conversation))
	return &n.agyReadLocks[h.Sum32()%uint32(len(n.agyReadLocks))]
}

// agyOwnSteps copies a fold's steps for the caller to keep and change: the fold stays the transcript's parse, for the
// next read to go on from, which can replace steps in place (a late arrival, a rewind, a running step that finished).
// agyRead restores a truncated reply's full text into its copy (restoreAgyFullText), dropping restored fields from
// TruncatedFields in place, so each step's list is copied too.
func agyOwnSteps(steps []agyStep) []agyStep {
	own := slices.Clone(steps)
	for i := range own {
		own[i].TruncatedFields = slices.Clone(own[i].TruncatedFields)
	}
	return own
}

type agyPageParams struct {
	ItemID            string   `json:"item_id"`
	SinceSeq          int      `json:"since_seq"`
	BeforeSeq         int      `json:"before_seq"`
	AfterSeq          *int     `json:"after_seq"`
	Limit             int      `json:"limit"`
	Turns             int      `json:"turns"`
	FromSeq           int      `json:"from_seq"`
	ThroughSeq        int      `json:"through_seq"`
	UserInputs        bool     `json:"user_inputs"`
	MetaOnly          bool     `json:"meta_only"`
	Highlights        bool     `json:"highlights"`
	PendingToolUseIDs []string `json:"pending_tool_use_ids,omitempty"`
	StarredItemIDs    []string `json:"starred_item_ids,omitempty"`
	FoldWork          bool     `json:"fold_work"`
}

func agyLightItems(items []proto.Item) []proto.Item {
	out := make([]proto.Item, 0, len(items))
	for _, it := range items {
		out = append(out, transcript.LightItem(it))
	}
	return out
}

func (h agyHistory) withOutputFullSizes(root *os.Root, items []proto.Item) {
	if root == nil || len(h.outputs) == 0 {
		return
	}
	for i := range items {
		it := &items[i]
		if it.Kind != proto.KindToolResult {
			continue
		}
		step, ok := h.outputs[it.ID]
		if !ok {
			continue
		}
		path := filepath.Join(".system_generated", "steps", fmt.Sprint(step), "output.txt")
		if info, err := root.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			if size := int(info.Size()); size > it.FullSize {
				it.FullSize = size
			}
		}
	}
}

func agyIndex(items []proto.Item, seq int) int {
	return sort.Search(len(items), func(i int) bool { return items[i].Seq >= seq })
}

func agyAfter(items []proto.Item, seq int) int {
	return sort.Search(len(items), func(i int) bool { return items[i].Seq > seq })
}

func (h agyHistory) after(since int) (items []proto.Item, span transcript.Span, more bool) {
	items = h.items[agyAfter(h.items, since):]
	span = transcript.Span{History: h.token, From: since, To: max(since, h.seq)}
	if len(items) > 500 {
		// Keep every item from the same native step on the same page.
		end := agyAfter(items, items[499].Seq)
		more = end < len(items)
		items = items[:end]
		if more {
			span.To = items[end-1].Seq
		}
	}
	return agyLightItems(items), span, more
}

func agyUserInput(it proto.Item) bool {
	return it.Role == "user" && (it.Kind == proto.KindText || (it.Kind == proto.KindImage && it.ToolUseID == ""))
}

func (h agyHistory) toolUses() map[string]proto.Item {
	var uses map[string]proto.Item
	for _, it := range h.items {
		if it.Kind == proto.KindToolUse && it.ToolUseID != "" {
			if uses == nil {
				uses = map[string]proto.Item{}
			}
			uses[it.ToolUseID] = it
		}
	}
	return uses
}

func (h agyHistory) page(p agyPageParams) any {
	return h.pageWith(p, "", nil)
}

func (h agyHistory) pageWith(p agyPageParams, id string, tv *toolViewTracker) any {
	return h.pageWithRoot(nil, p, id, tv)
}

func (h agyHistory) pageWithRoot(root *os.Root, p agyPageParams, id string, tv *toolViewTracker) any {
	if p.UserInputs {
		items := h.items
		if p.BeforeSeq > 0 {
			items = items[:agyIndex(items, p.BeforeSeq)]
		}
		if p.Highlights {
			inputs := transcript.UserInputPositionsWithHighlights(items, p.MetaOnly, p.PendingToolUseIDs, p.StarredItemIDs)
			return proto.UserInputIndex{History: h.token, Inputs: inputs, Total: len(inputs)}
		}
		if p.MetaOnly {
			var compact transcript.CompactInputIndex
			compact.Add(items)
			return compact.Index(h.token)
		}
		inputs := transcript.UserInputPositions(items)
		return proto.UserInputIndex{History: h.token, Inputs: inputs, Total: len(inputs)}
	}
	uses := h.toolUses()
	items := h.items
	if p.ThroughSeq > 0 {
		from, to := agyIndex(items, p.FromSeq), agyAfter(items, p.ThroughSeq)
		items = items[min(from, to):to]
		more := false
		if len(items) > 1000 {
			end := agyAfter(items, items[999].Seq)
			more = end < len(items)
			items = items[:end]
		}
		light := agyLightItems(items)
		h.withOutputFullSizes(root, light)
		tv.attachWithUses(id, light, false, uses)
		spanFrom := max(0, p.FromSeq-1)
		spanTo := min(h.seq, p.ThroughSeq)
		if more && len(items) > 0 {
			spanTo = items[len(items)-1].Seq
		} else if len(items) > 0 {
			spanTo = max(spanTo, items[len(items)-1].Seq)
		}
		if spanTo < spanFrom {
			spanFrom = spanTo
		}
		span := transcript.Span{History: h.token, From: spanFrom, To: spanTo}
		return withSpan(map[string]any{"items": light, "more": more}, span, true)
	}
	if p.AfterSeq != nil {
		page, span, more := h.after(*p.AfterSeq)
		h.withOutputFullSizes(root, page)
		tv.attachWithUses(id, page, true, uses)
		return withSpan(map[string]any{"items": page, "has_more": false, "more_after": more}, span, true)
	}
	span := transcript.Span{History: h.token, To: h.seq}
	if p.BeforeSeq > 0 {
		items = items[:agyIndex(items, p.BeforeSeq)]
		span.To = 0
		if len(items) > 0 {
			span.To = items[len(items)-1].Seq
		}
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 80
	}
	start := max(0, len(items)-min(limit, 500))
	if p.Turns > 0 {
		turns := min(p.Turns, 10)
		start = max(0, len(items)-2000)
		lastSeq := -1
		for i := len(items) - 1; i >= start; i-- {
			if agyUserInput(items[i]) && items[i].Seq != lastSeq {
				lastSeq = items[i].Seq
				turns--
				if turns == 0 {
					start = i
					break
				}
			}
		}
	}
	if start > 0 {
		start = agyIndex(items, items[start].Seq)
	}
	items = agyLightItems(items[start:])
	h.withOutputFullSizes(root, items)
	tv.attachWithUses(id, items, p.BeforeSeq == 0, uses)
	if p.FoldWork && p.BeforeSeq == 0 {
		items = transcript.FoldWorkLatest(items)
	} else if p.FoldWork {
		items = transcript.FoldWork(items)
	}
	return withSpan(map[string]any{"items": nonNil(items), "has_more": start > 0}, span, false)
}

// agyEchoBase returns the current agy pane transcript sequence before a send is typed so echo matching only claims
// USER_INPUT records written after this send.
func (n *Node) agyEchoBase(id, pane string) echoAfter {
	conversation := n.agyConversation(id, pane)
	if conversation == "" {
		return echoAfter{in: echoInTranscript}
	}
	if n.agyConversation(id, pane) != conversation {
		return echoAfter{in: echoInTranscript}
	}
	dir := n.agyRootFor(conversation)
	root, err := agyBrain(dir, conversation)
	if err != nil {
		return echoAfter{in: echoInTranscript}
	}
	defer root.Close()
	h, _, err := n.agyRead(root, filepath.Join(dir, conversation), conversation, nil)
	if err != nil {
		return echoAfter{in: echoInTranscript}
	}
	return echoAfter{seq: h.seq, in: echoInTranscript, history: h.token}
}

// agyEchoItems matches expected sends against a real agy pane transcript (never placeholder agyNotice items) and
// tags matched lines with their client_msg_id and message source.
func (n *Node) agyEchoItems(id string, items []proto.Item) []proto.Item {
	if !n.echoes.known(id) || len(items) == 0 {
		return items
	}
	if from, ok := n.echoes.waitingFrom(id, echoInTranscript); ok {
		start := agyAfter(items, from)
		if start < len(items) {
			for _, r := range n.echoes.match(id, echoInTranscript, items[start:]) {
				n.notifyEcho(r)
			}
		}
	}
	return n.echoes.tag(id, echoInTranscript, items)
}

func (n *Node) agyPaneCall(ctx context.Context, method, id, pane string, raw json.RawMessage) (any, error, bool) {
	switch method {
	case "session.unwatch":
		n.unwatch(id)
		return okResult(nil), nil, true
	case "session.info":
		return n.agyPaneSessionInfo(id, pane), nil, true
	case "session.items", "session.item", "session.image", "session.watch", proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, nil, false
	}
	var p agyPageParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err, true
	}
	if method == "session.watch" {
		n.watchAgyPane(rpc.ConnContext(ctx), id, pane, p.SinceSeq)
		return okResult(nil), nil, true
	}

	var brainRoot *os.Root
	h := agyNotice(id)
	conversation := n.agyConversation(id, pane)
	if conversation != "" {
		h = agyStepsHistory(conversation)
		dir := n.agyRootFor(conversation)
		root, err := agyBrain(dir, conversation)
		if err == nil {
			brainRoot = root
			defer root.Close()
			h, _, err = n.agyRead(root, filepath.Join(dir, conversation), conversation, nil)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read Antigravity transcript: %w", err), true
		}
		if err == nil && n.agyConversation(id, pane) == conversation {
			h.items = n.agyEchoItems(id, h.items)
			markTextLang(h.items)
		}
		if method == "session.image" {
			media, found := h.media[p.ItemID]
			if found && n.agyConversation(id, pane) == conversation {
				image, err := media.image(root)
				if n.agyConversation(id, pane) == conversation {
					return image, err, true
				}
			}
		}
		if method == "session.item" {
			for _, it := range h.items {
				if it.ID != p.ItemID {
					continue
				}
				if step, ok := h.outputs[it.ID]; ok {
					path := filepath.Join(".system_generated", "steps", fmt.Sprint(step), "output.txt")
					if output, err := agyReadFile(root, path); err == nil {
						it.Text = agyToolOutput(string(output))
					}
				}
				if n.agyConversation(id, pane) == conversation {
					one := []proto.Item{it}
					n.toolViews.attachWithUses(id, one, false, h.toolUses())
					return one[0], nil, true
				}
				break
			}
		}
		if n.agyConversation(id, pane) != conversation {
			h = agyNotice(id)
		}
	}
	if method == "session.item" {
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true // 404, not a gateway failure (#13470)
	}
	if method == "session.image" {
		return nil, &rpc.Error{Code: codeNotFound, Message: "no image"}, true
	}
	if method == proto.MethodSessionInputPreviews || method == proto.MethodSessionItemsWindow {
		res, err := serveSessionNavigation(ctx, h, method, raw)
		return res, err, true
	}
	if method == "session.items" && conversation != "" && p.BeforeSeq == 0 && p.AfterSeq == nil && p.ThroughSeq == 0 && !p.UserInputs && len(h.stepHashes) > 0 {
		n.agyRecordWatchBaseline(id, h.token, agyCopyStepHashes(h.stepHashes, h.seq), false)
	}
	return h.pageWithRoot(brainRoot, p, id, &n.toolViews), nil, true
}

func (n *Node) agyPaneSessionInfo(id, pane string) map[string]any {
	info := map[string]any{
		"session_id": id, "agent": agyAgent,
		"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0,
		"usage_unknown": true,
	}
	if a, ok := n.agent(id); ok {
		info["cwd"] = a.Cwd
		if a.Title != "" {
			info["title"] = a.Title
		}
	}
	if st, ok := n.state.get(id); ok {
		if st.Launcher != "" {
			info["launcher"] = st.Launcher
		}
		if st.Model != "" {
			info["model"] = st.Model
		}
		if st.AppMode != "" {
			info["permission_mode"] = st.AppMode
		}
	}
	if conversation := n.agyConversation(id, pane); conversation != "" {
		if workers := n.agySwarmWorkers(conversation); len(workers) > 0 {
			info["swarm_workers"] = workers
		}
		var breakdown *proto.ContextBreakdown
		if runtimeRow, _, ok := n.runtimes.rowOf(agyAgent + "-" + conversation); ok {
			if runtimeRow.Model != "" {
				info["model"] = runtimeRow.Model
			}
			if _, hasTitle := info["title"]; !hasTitle && runtimeRow.Title != "" {
				info["title"] = runtimeRow.Title
			}
			if runtimeRow.Status != "" {
				info["status"] = runtimeRow.Status
			}
			if runtimeRow.State != "" {
				info["state"] = runtimeRow.State
			}
			if _, hasMode := info["permission_mode"]; !hasMode && runtimeRow.PermissionMode != "" {
				info["permission_mode"] = runtimeRow.PermissionMode
			}
			if runtimeRow.Effort != "" {
				info["effort"] = runtimeRow.Effort
			}
			if runtimeRow.ContextTokens > 0 || runtimeRow.OutputTokensValue() > 0 {
				info["context_tokens"] = int(runtimeRow.ContextTokens)
				info["output_tokens"] = int(runtimeRow.OutputTokensValue())
				delete(info, "usage_unknown")
			}
			n.resolveAgyContext(&runtimeRow, conversation)
			breakdown = runtimeRow.ContextBreakdown()
		} else if u, ok := n.agyTranscriptMeta(conversation); ok {
			if u.model != "" {
				info["model"] = u.model
			}
			info["compactions"] = u.compactions
			info["turns"] = u.turns
			if u.hasUsage {
				info["context_tokens"] = u.contextTokens
				info["output_tokens"] = u.outputTokens
				delete(info, "usage_unknown")
			}
			row := proto.Session{SessionID: id, Model: u.model}
			n.setAgyTranscriptContext(&row, u.agyTranscriptUsage)
			breakdown = row.ContextBreakdown()
		}
		if breakdown != nil {
			info["context_breakdown"] = breakdown
		}
	}
	fromTranscript, _ := info["model"].(string)
	if fromTranscript != "" {
		if shown := n.shownModel(id, fromTranscript); shown != "" {
			info["model"] = shown
		}
	} else if shown := n.shownModel(id, ""); shown != "" {
		info["model"] = shown
	}
	shown, _ := info["model"].(string)
	if shown != "" && !agySameModel(shown, fromTranscript) {
		delete(info, "effort")
	}
	n.mu.Lock()
	m, ok := n.modes[id]
	n.mu.Unlock()
	if ok {
		if m.Mode != "" {
			info["permission_mode"] = m.Mode
		}
		if e := agyShownEffort(m, shown, fromTranscript); e != "" {
			info["effort"] = e
		}
	}
	if info["effort"] == nil && shown != "" {
		if e := agyModelEffort(shown); e != "" {
			info["effort"] = e
		}
	}
	return info
}

func (n *Node) watchAgyPane(parent context.Context, id, pane string, since int) {
	n.mu.Lock()
	if cur := n.watches[id]; cur != nil {
		n.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	w := &watch{cancel: cancel, ctx: ctx, parent: parent, id: id, agy: &agyWatch{pane: pane, since: since}}
	n.watches[id] = w
	if !n.pumping {
		n.pumping = true
		go n.watchPump()
	}
	n.mu.Unlock()
	context.AfterFunc(ctx, func() { n.watchEnded(w) })
	n.pollAgyPane(w)
	w.armed.Store(true)
}

func (n *Node) pollAgyPane(w *watch) {
	mu := n.pushLock(w.id)
	mu.Lock()
	defer mu.Unlock()
	if w.ctx.Err() != nil {
		return
	}
	a := w.agy
	h := agyNotice(w.id)
	conversation := n.agyConversation(w.id, a.pane)
	var info *agyPaneFiles
	var brainRoot *os.Root
	if conversation != "" {
		h = agyStepsHistory(conversation)
		dir := n.agyRootFor(conversation)
		root, err := agyBrain(dir, conversation)
		if err == nil {
			brainRoot = root
			defer root.Close()
			var previous *agyPaneFiles
			if a.conversation == conversation {
				previous = a.file
			}
			h, info, err = n.agyRead(root, filepath.Join(dir, conversation), conversation, previous)
		}
		if err != nil && (!errors.Is(err, os.ErrNotExist) || a.file != nil && a.conversation == conversation) {
			return
		}
		if h.token == "" || n.agyConversation(w.id, a.pane) != conversation {
			return
		}
		h.items = n.agyEchoItems(w.id, h.items)
		markTextLang(h.items)
	}
	since := a.since
	initial := a.history == ""
	clientSince := initial && since > 0
	if initial && since == 0 {
		a.since = h.seq // the first page is the subscriber's backlog
		since = h.seq
	}
	var baseline agyWatchBaseline
	var hasBaseline bool
	if clientSince {
		baseline, hasBaseline = n.agyWatchBaselineFor(w.id)
	}
	reset := a.history != "" && a.history != h.token || since > h.seq ||
		(clientSince && hasBaseline && baseline.history != "" && baseline.history != h.token)
	if reset {
		a.stepHashes = nil
		if n.agyConversation(w.id, a.pane) != conversation {
			return
		}
		if a.conversation == "" && conversation != "" && !hasBaseline && agyCanInlineInitialBind(h.items) {
			// First bind from the placeholder notice to a tiny brand-new conversation:
			// push its initial items once so echo-tagged first prompts land immediately.
			if n.peer != nil {
				items := agyLightItems(h.items)
				h.withOutputFullSizes(brainRoot, items)
				span := transcript.Span{History: h.token, From: 0, To: h.seq}
				n.toolViews.attachWithUses(w.id, items, true, h.toolUses())
				err := n.peer.NotifyContext(w.ctx, "session.items", withSpan(map[string]any{"session_id": w.id, "items": nonNil(items)}, span, true))
				if err != nil {
					return
				}
			}
		} else if n.peer != nil {
			// Never replay the entire unfolded history from seq 0 over the watch stream:
			// emit a single lightweight history-reset span at the new tip so subscribed
			// clients reload only the folded latest window on demand.
			span := transcript.Span{History: h.token, From: h.seq, To: h.seq}
			err := n.peer.NotifyContext(w.ctx, "session.items", withSpan(map[string]any{"session_id": w.id, "items": []proto.Item{}}, span, true))
			if err != nil {
				return
			}
		}
		a.since, since = h.seq, h.seq
		a.history = h.token
	} else if len(h.stepHashes) > 0 {
		var updated []proto.Item
		var compare map[int][32]byte
		if !initial && len(a.stepHashes) > 0 {
			compare = a.stepHashes
		} else if clientSince && hasBaseline && len(baseline.stepHashes) > 0 {
			compare = baseline.stepHashes
		}
		if len(compare) > 0 {
			// Push in-place updates for steps at or before `since` (such as a RUNNING step
			// finishing with new content) without bumping the history token or resetting the watcher.
			for _, it := range h.items {
				if it.Seq > since {
					break
				}
				curHash, ok := h.stepHashes[it.Seq]
				if !ok {
					continue
				}
				if prevHash, seen := compare[it.Seq]; !seen || prevHash != curHash {
					updated = append(updated, it)
				}
			}
		} else if clientSince && !hasBaseline {
			// Cold watch rebuild with client since > 0 and no prior step-hash baseline
			// (for example after a node restart): push a bounded trailing turn at seq <= since
			// so any in-place completion written while unwatched is reconciled.
			updated = agyLastTurnItems(h.items[:agyAfter(h.items, since)])
		}
		if len(updated) > 0 {
			if n.agyConversation(w.id, a.pane) != conversation {
				return
			}
			if n.peer != nil {
				span := transcript.Span{History: h.token, From: since, To: since}
				light := agyLightItems(updated)
				h.withOutputFullSizes(brainRoot, light)
				n.toolViews.attachWithUses(w.id, light, true, h.toolUses())
				err := n.peer.NotifyContext(w.ctx, "session.items", withSpan(map[string]any{"session_id": w.id, "items": light}, span, true))
				if err != nil {
					return
				}
			}
		}
	}
	for since < h.seq {
		items, span, more := h.after(since)
		h.withOutputFullSizes(brainRoot, items)
		if n.agyConversation(w.id, a.pane) != conversation {
			return
		}
		if n.peer != nil {
			n.toolViews.attachWithUses(w.id, items, true, h.toolUses())
			err := n.peer.NotifyContext(w.ctx, "session.items", withSpan(map[string]any{"session_id": w.id, "items": items}, span, true))
			if err != nil {
				return
			}
		}
		a.since, since = span.To, span.To
		a.history = h.token
		if !more {
			break
		}
	}
	a.stepHashes = agyCopyStepHashes(h.stepHashes, a.since)
	a.history, a.file, a.conversation = h.token, info, conversation
	if len(a.stepHashes) > 0 {
		n.agyRecordWatchBaseline(w.id, h.token, a.stepHashes, true)
	}
}

const (
	agyInlineBindMaxItems  = 8
	agyInlineBindMaxBytes  = 32 << 10
	agyInitialTailMaxItems = 64
	agyInitialTailMaxBytes = 64 << 10
)

func agyTailWithinBudget(items []proto.Item) bool {
	if len(items) == 0 || len(items) > agyInitialTailMaxItems {
		return false
	}
	total := 0
	for _, it := range items {
		total += itemSize(transcript.LightItem(it))
		if total > agyInitialTailMaxBytes {
			return false
		}
	}
	return true
}

func agyLastTurnItems(items []proto.Item) []proto.Item {
	if len(items) == 0 {
		return nil
	}
	start := -1
	for i := len(items) - 1; i >= 0; i-- {
		if agyUserInput(items[i]) {
			start = agyIndex(items, items[i].Seq)
			break
		}
	}
	if start < 0 {
		start = agyIndex(items, items[len(items)-1].Seq)
	}
	tail := items[start:]
	if agyTailWithinBudget(tail) {
		return tail
	}
	tipStart := agyIndex(items, items[len(items)-1].Seq)
	return items[tipStart:]
}

func agyCanInlineInitialBind(items []proto.Item) bool {
	if len(items) == 0 || len(items) > agyInlineBindMaxItems {
		return false
	}
	total := 0
	for _, it := range items {
		total += itemSize(transcript.LightItem(it))
		if total > agyInlineBindMaxBytes {
			return false
		}
	}
	return true
}
