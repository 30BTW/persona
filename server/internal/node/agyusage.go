package node

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/promptnotice"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Antigravity (agy) transcript token accounting and model context window resolution (#12540).
// Native agy transcripts emit model, input_tokens (exclusive of cache_read_tokens), output_tokens,
// and cache_read_tokens on PLANNER_RESPONSE steps, and compact context on CHECKPOINT steps.

// agyMetaCacheMax bounds agyMetas. Every list rebuild (once a second) looks up the metadata of every Antigravity row:
// the Desktop companion lists up to 256 conversations and the CLI companion up to 80, from two data directories,
// plus the parents of sub-agents. The cache must hold a whole rebuild's worth: an LRU swept in order by more keys
// than it holds misses on every lookup, and each miss reads and parses a whole transcript (a few hundred
// conversations kept a node at two cores). An entry is the transcript's summary, not its steps.
const agyMetaCacheMax = 1024

var agyModelWindowCache = struct {
	sync.Mutex
	byID map[string]int
}{byID: map[string]int{}}

type agyMetaEntry struct {
	file    os.FileInfo
	notices os.FileInfo
	steered os.FileInfo
	retries os.FileInfo
	path    string
	meta    agySessionMeta
	dirs    agyMetaDirs

	needsFull bool // The turn depends on the full export even if it was missing.
	full      os.FileInfo
}

type (
	agyMetaDirs  = transcriptindex.AgyMetaDirs
	agyMetaFiles = transcriptindex.AgyMetaFiles
)

func (e *agyMetaEntry) reusable(path string, info os.FileInfo, now time.Time) bool {
	return e != nil && info != nil && e.path == path && sameAgyFile(info, e.file) && now.Sub(info.ModTime()) > time.Second &&
		(e.meta.background.NextExpiry().IsZero() || now.Before(e.meta.background.NextExpiry()))
}

func probeAgyMetaFiles(dir, conversation, preferred string) agyMetaFiles {
	return transcriptindex.ProbeAgyMetaFiles(dir, conversation, preferred, agyTranscriptPath, agyFullTranscriptPath, fileChangeTime)
}

type agySessionMeta struct {
	agyTranscriptUsage
	background   agy.BackgroundTasks
	subagents    []proto.Subagent
	completeRead bool
}

type agyMetaResult struct {
	meta     agySessionMeta
	readable bool
}

// extractAgyUsage forwards the pure token/usage summary to the execution domain.
func extractAgyUsage(steps []agyStep) agyTranscriptUsage { return agytranscript.ExtractUsage(steps) }

func recordAgyModelWindows(windows map[string]int) bool {
	if len(windows) == 0 {
		return false
	}
	agyModelWindowCache.Lock()
	changed := transcriptindex.MergeAgyModelWindows(agyModelWindowCache.byID, windows)
	agyModelWindowCache.Unlock()
	return changed
}

func lookupAgyModelWindow(model string) int {
	agyModelWindowCache.Lock()
	defer agyModelWindowCache.Unlock()
	return lookupAgyWindowMap(agyModelWindowCache.byID, model)
}

func lookupAgyWindowMap(windows map[string]int, model string) int {
	return transcriptindex.LookupAgyWindowMap(windows, model, isBracketedModel)
}

func agyModelCandidates(models ...string) []string {
	return transcriptindex.AgyModelCandidates(models...)
}

func agyContextWindow(l *proto.ManagedLauncher, model string, recorded, used int, catalogLookup func(string) int, fallbackModels ...string) int {
	return transcriptindex.AgyContextWindow(l, model, recorded, used, launcherContextWindow, catalogLookup, contextWindowOf, fallbackModels...)
}

// usageMetaDeps binds the list pass, Node state and transcript-index rules
// the usage orchestration reads.
func (n *Node) usageMetaDeps(pass *agyRound) agy.UsageMetaDeps {
	return agy.UsageMetaDeps{
		Window: agyContextWindow,
		ManagedLauncher: func(sessionID, launcher string) (proto.ManagedLauncher, bool) {
			if n == nil {
				return proto.ManagedLauncher{}, false
			}
			return n.sessionManagedLauncher(sessionID, launcher)
		},
		StateModel: func(sessionID string) string {
			if n == nil || n.state == nil || sessionID == "" {
				return ""
			}
			if st, ok := n.state.get(sessionID); ok {
				return st.Model
			}
			return ""
		},
		FallbackModels: transcriptindex.AgyFallbackModels,
		CatalogLookup:  lookupAgyModelWindow,
		MetaForList: func(conversation string) (agytranscript.AgyTranscriptUsage, bool) {
			u, ok := n.agyTranscriptMetaForList(conversation, pass)
			return u.agyTranscriptUsage, ok
		},
		SetBreakdown: setAgyContextBreakdown,
		FillDerived: func(row *proto.Session, bd *proto.ContextBreakdown) {
			fillBreakdownDerived(row, bd, 0)
		},
	}
}

func (n *Node) agyContextWindowFor(s *proto.Session, transcriptModel string, recorded, used int) int {
	return agy.UsageMetaContextWindowFor(n.usageMetaDeps(nil), s, transcriptModel, recorded, used)
}

func (n *Node) resolveAgyContextWindowIn(s *proto.Session, pass *agyRound) {
	if s == nil {
		return
	}
	var conversation string
	if s.SourceInstanceID != agyRemoteRuntimeID {
		conversation, _, _ = agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID)
	}
	n.resolveAgyContextIn(s, conversation, pass)
}

func (n *Node) resolveAgyContextIn(s *proto.Session, conversation string, pass *agyRound) {
	agy.UsageMetaResolveContextIn(n.usageMetaDeps(pass), s, conversation)
}

func setAgyContextBreakdown(s *proto.Session, stats transcript.ContextStats) {
	transcriptindex.SetAgyContextBreakdown(s, stats, func(row *proto.Session, bd *proto.ContextBreakdown) { fillBreakdownDerived(row, bd, 0) })
}

// agyTranscriptMeta reads the cached token usage, background work and latest turn of an agy conversation on disk.
func (n *Node) agyTranscriptMeta(conversation string) (agySessionMeta, bool) {
	return n.agyTranscriptMetaAt(conversation, time.Now().UTC())
}

// agyTranscriptMetaForList shares the CLI root selection and compact-first lookup among the readers of a list row.
func (n *Node) agyTranscriptMetaForList(conversation string, pass *agyRound) (agySessionMeta, bool) {
	return pass.agyMetaOf(conversation, n.agyTranscriptMeta)
}

// agyRound is what one list rebuild knows of Antigravity conversations.
type agyRound struct {
	// agyMetas holds compact-first CLI metadata by conversation, including misses.
	agyMetas map[string]agyMetaResult
	// agyTitleBooks are the parsed conversation_metadata.json books by path, read once however many panes are untitled.
	agyTitleBooks map[string]*agyTitleBook
}

func (p *agyRound) agyMetaOf(conversation string, read func(string) (agySessionMeta, bool)) (agySessionMeta, bool) {
	if p == nil || conversation == "" {
		return read(conversation)
	}
	if result, ok := p.agyMetas[conversation]; ok {
		return result.meta, result.readable
	}
	meta, readable := read(conversation)
	p.rememberAgyMeta(conversation, meta, readable)
	return meta, readable
}

func (p *agyRound) rememberAgyMeta(conversation string, meta agySessionMeta, readable bool) {
	if p == nil {
		return
	}
	if p.agyMetas == nil {
		p.agyMetas = make(map[string]agyMetaResult)
	}
	p.agyMetas[conversation] = agyMetaResult{meta: meta, readable: readable}
}

func (n *Node) agyTranscriptMetaAt(conversation string, now time.Time) (agySessionMeta, bool) {
	if n == nil || conversation == "" || !uuidRe.MatchString(conversation) {
		return agySessionMeta{}, false
	}
	return n.agyTranscriptMetaIn(n.agyRootKnownFor(conversation), conversation, now, agyTranscriptPath)
}

func (n *Node) agyDesktopTranscriptMeta(conversation string) (agySessionMeta, bool) {
	if n == nil || conversation == "" || !uuidRe.MatchString(conversation) {
		return agySessionMeta{}, false
	}
	now := time.Now().UTC()
	for _, root := range n.agyDesktopDataRoots() {
		if meta, ok := n.agyTranscriptMetaIn(root, conversation, now, agyTranscriptPath); ok {
			return meta, true
		}
	}
	return agySessionMeta{}, false
}

func (n *Node) agyTranscriptMetaIn(dir, conversation string, now time.Time, rel string) (agySessionMeta, bool) {
	if n == nil || dir == "" || conversation == "" || !uuidRe.MatchString(conversation) {
		return agySessionMeta{}, false
	}
	key := transcriptindex.AgyMetaKey(dir, conversation, rel, agyFullTranscriptPath)
	cached := n.cachedAgyMeta(key)
	files := probeAgyMetaFiles(dir, conversation, rel)
	if files.ConversationMissing() {
		n.forgetMissingAgyMeta(key, cached, os.ErrNotExist)
		return agySessionMeta{}, false
	}
	if cached.reusable(files.Path(), files.File(), now) && !cached.needsFull && files.Dirs().Matches(cached.dirs, fileChangeTime) &&
		sameAgyExport(cached.notices, files.Notices()) && sameAgyExport(cached.steered, files.Steered()) && sameAgyExport(cached.retries, files.Retries()) {
		return cached.meta, true
	}
	return n.readAgyTranscriptMeta(dir, conversation, now, rel, key, cached, files)
}

func (n *Node) cachedAgyMeta(key string) *agyMetaEntry {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyMetas == nil {
		return nil
	}
	cached, _ := n.agyMetas.get(key)
	return cached
}

func (n *Node) forgetMissingAgyMeta(key string, cached *agyMetaEntry, err error) {
	if cached == nil || !errors.Is(err, os.ErrNotExist) {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if current, _ := n.agyMetas.peek(key); current == cached {
		n.agyMetas.delete(key)
	}
}

func (n *Node) agyVerifiedSnapshot(snapKey, rel string) *agyParsed {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agySnapshots == nil {
		return nil
	}
	if snap, _ := n.agySnapshots.peek(snapKey); snap != nil && snap.files != nil {
		if p := snap.primary; snap.files.Source() == rel && p != nil && !p.UnverifiedAppend() {
			return p
		}
		if p := snap.full; rel == agyFullTranscriptPath && p != nil && !p.UnverifiedAppend() {
			return p
		}
	}
	return nil
}

func (e *agyMetaEntry) fullUnchanged(root *os.Root, now time.Time) bool {
	if !e.needsFull {
		return true
	}
	info, _ := root.Lstat(agyFullTranscriptPath)
	return sameAgyExport(info, e.full) && agyExportReusable(info, now)
}

func (n *Node) agyFullInputSteps(root *os.Root, key, conversation string, now time.Time, entry *agyMetaEntry) []agyStep {
	entry.full, _ = root.Lstat(agyFullTranscriptPath)
	if entry.full == nil || !entry.full.Mode().IsRegular() {
		return nil
	}
	last := n.agyVerifiedSnapshot(key, agyFullTranscriptPath)
	full, _, _, err := agytranscript.ReadExport(root, agyFullTranscriptPath, entry.full, conversation, last, *newAgyRevision(), now, false)
	if err != nil {
		entry.full = nil // Retry a failed read even if the file is unchanged.
		return nil
	}
	return full.Fold().Steps()
}

func (n *Node) readAgyTranscriptMeta(dir, conversation string, now time.Time, rel, key string, cached *agyMetaEntry, files agyMetaFiles) (agySessionMeta, bool) {
	root, err := agyBrain(dir, conversation)
	if err != nil {
		n.forgetMissingAgyMeta(key, cached, err)
		return agySessionMeta{}, false
	}
	defer root.Close()
	noticesFile, steeredFile, retriesFile := promptnotice.Stat(root), agyinput.StatSteered(root), agyinput.StatRetries(root)
	info, err := root.Stat(rel)
	if errors.Is(err, os.ErrNotExist) {
		rel = transcriptindex.AgyOtherTranscriptPath(rel, agyTranscriptPath, agyFullTranscriptPath)
		info, err = root.Stat(rel)
	}
	if err != nil || !info.Mode().IsRegular() {
		n.forgetMissingAgyMeta(key, cached, err)
		return agySessionMeta{}, false
	}
	var dirs agyMetaDirs
	if files.Matches(rel, info, sameAgyFile) {
		dirs = files.Dirs()
	}
	if cached.reusable(rel, info, now) && sameAgyExport(cached.notices, noticesFile) && sameAgyExport(cached.steered, steeredFile) &&
		sameAgyExport(cached.retries, retriesFile) && cached.fullUnchanged(root, now) {
		if dirs[0] != nil {
			updated := *cached
			updated.dirs = dirs
			n.storeAgyMeta(key, &updated)
		}
		return cached.meta, true
	}

	var steps []agyStep
	var completeRead bool
	if parsed := n.agyVerifiedSnapshot(filepath.Join(dir, conversation), rel); parsed != nil && agyExportReusable(info, now) && sameAgyExport(info, parsed.File()) {
		steps, completeRead = parsed.Fold().Steps(), parsed.Length() > 0 && int64(parsed.Length()) == info.Size()
	} else {
		raw, err := root.ReadFile(rel)
		if err != nil {
			return agySessionMeta{}, false
		}
		end := bytes.LastIndexByte(raw, '\n') + 1
		completeRead = end > 0 && end == len(raw) && int64(end) == info.Size()
		if parsed != nil && parsed.Length() == end && sha256.Sum256(raw[:end]) == parsed.DigestSum() {
			steps = parsed.Fold().Steps()
		} else {
			steps = parseAgyStepsMeta(raw[:end], conversation)
		}
	}
	steps = withAgyPromptNotices(root, agyPrepareInputs(steps, agyinput.ReadSteered(root), agyinput.ReadRetries(root)))
	usage := extractAgyUsage(steps)
	entry := &agyMetaEntry{file: info, notices: noticesFile, steered: steeredFile, retries: retriesFile, path: rel, dirs: dirs}
	turnSteps := steps
	if rel != agyFullTranscriptPath {
		if i := agytranscript.TruncatedTurnInput(steps); i >= 0 {
			entry.needsFull = true
			// The compact steps may belong to a shared pane snapshot.
			turnSteps = slices.Clone(steps)
			turnSteps[i].SetTruncatedFields([]string{"content"})
			full := n.agyFullInputSteps(root, filepath.Join(dir, conversation), conversation, now, entry)
			if !agytranscript.RestoreFullText(turnSteps[i:i+1], full, nil) {
				turnSteps[i].SetContent("") // Never verify a digest of the preview.
			}
		}
	}
	usage.SetTurn(agytranscript.SummarizeTurn(turnSteps))
	usage.SetModTime(info.ModTime().UTC())
	usage.SetSize(info.Size())
	subs := agysubagent.Extract(conversation, agySubagentSteps(steps), agysubagent.ExternalReader(root), now).Subagents()
	meta := agySessionMeta{agyTranscriptUsage: usage, background: agy.BackgroundAt(steps, conversation, dir, root, now), subagents: subs, completeRead: completeRead}
	meta.ownStrings()
	entry.meta = meta
	n.storeAgyMeta(key, entry)
	return meta, true
}

func (n *Node) storeAgyMeta(key string, entry *agyMetaEntry) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyMetas == nil {
		n.agyMetas = newLRU[string, *agyMetaEntry](agyMetaCacheMax)
	}
	n.agyMetas.put(key, entry)
}

func (m *agySessionMeta) ownStrings() { transcriptindex.OwnAgyUsageStrings(&m.agyTranscriptUsage) }

func (n *Node) mergeAgyTranscriptIn(s *proto.Session, conversation string, pass *agyRound) {
	if s == nil {
		return
	}
	if u, ok := n.agyTranscriptMetaForList(conversation, pass); ok {
		u.background.Apply(s)
		agytranscript.ApplyActivity(s, u.Turn(), n.live.agyOff.Load()) // the newest landed step, as a transcript row's activity (#26900)
		if s.Model == "" && u.Model() != "" {
			s.Model = u.Model()
		}
		if u.OutputTokens() > 0 {
			s.SetOutputTokens(int(u.OutputTokens()))
		}
		if s.UpdatedAt.IsZero() && !u.ModTime().IsZero() {
			s.UpdatedAt = u.ModTime()
		}
		if s.Rev == 0 && u.Size() > 0 {
			s.Rev = u.Size()
		}
		if s.Plan == nil && u.Plan() != nil {
			s.Plan = u.Plan().Clone()
		}
		n.setAgyTranscriptContext(s, u.agyTranscriptUsage)
		return
	}
	n.resolveAgyContextIn(s, "", nil)
}

func (n *Node) setAgyTranscriptContext(s *proto.Session, u agyTranscriptUsage) {
	switch {
	case u.ContextTokens() > 0:
		s.ContextTokens = proto.Tokens32(u.ContextTokens())
		recorded := transcriptindex.FirstPositiveInt(u.ContextWindow(), int(s.ContextWindow))
		model := firstNonEmpty(u.Model(), s.Model)
		s.ContextWindow = proto.Tokens32(n.agyContextWindowFor(s, model, recorded, u.ContextTokens()))
	case u.Compacted():
		s.ContextTokens, s.ContextWindow = 0, 0
	default:
		n.resolveAgyContextIn(s, "", nil)
		return
	}
	setAgyContextBreakdown(s, u.ContextStats())
}
