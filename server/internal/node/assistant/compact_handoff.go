package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Wave 12-2 compact handoff cores: transcript/runtime summary projection and
// session-reference resolution. The node root keeps the Node methods and the
// Handoff/HandoffTurn aliases; these functions hold the node-free file, item
// and checkpoint logic behind the narrow ports below.

// W122CompactHandoffPageLimit is how many messages the handoff reads from a
// transcript page or runtime item page.
const W122CompactHandoffPageLimit = 400

// w122CompactHandoffGoneMessage is the refusal shown when a handoff target has
// no transcript path. The literal stays byte-identical to the root message.
const w122CompactHandoffGoneMessage = "\u8fd9\u4e2a\u5bf9\u8bdd\u7684\u8bb0\u5f55\u5df2\u7ecf\u4e0d\u5728\u4e86"

// W122CompactFileHandoffDeps is the node surface the transcript-backed
// handoff reads.
type W122CompactFileHandoffDeps interface {
	TranscriptPath(id string) string
	File(id string) (*transcript.File, error)
	Refresh(id string, f *transcript.File)
	Refusal(code, message string) error
}

// W122CompactFileHandoff reads what a new main conversation should know of
// conversation id (docs/assistant/assistant.md "New main chat"): the latest
// compaction summary and the messages after it, the newest last. Without the
// recent messages of its background rounds when skipBackground
// (assistant.main_handoff_skips_background).
func W122CompactFileHandoff(d W122CompactFileHandoffDeps, id string, skipBackground bool) (sessionassistant.Handoff, error) {
	if !nodeclient.ValidSessionID(id) {
		return sessionassistant.Handoff{}, errors.New("invalid session id")
	}
	path := d.TranscriptPath(id)
	if path == "" {
		return sessionassistant.Handoff{}, d.Refusal("gone", w122CompactHandoffGoneMessage)
	}
	r, err := os.Open(path)
	if err != nil {
		return sessionassistant.Handoff{}, err
	}
	summary, at := compaction.LastSummary(r)
	_ = r.Close()
	f, err := d.File(id)
	if err != nil {
		return sessionassistant.Handoff{}, err
	}
	d.Refresh(id, f)
	page, _, _ := f.Page(0, W122CompactHandoffPageLimit)
	return sessionassistant.Handoff{
		Summary: textfmt.ClipHandoffSummaryBytes(summary, textfmt.HandoffSummaryMaxBytes),
		Recent:  sessionassistant.RecentTurns(page, at, skipBackground),
	}, nil
}

// W122CompactRuntimeConn is the runtime connection surface the item-page
// handoff uses.
type W122CompactRuntimeConn interface {
	CallSessionItems(ctx context.Context, id string) ([]proto.Item, error)
	LocalAgy() bool
}

// W122CompactRuntimeHandoffDeps is the node surface the runtime handoff reads.
type W122CompactRuntimeHandoffDeps interface {
	W122CompactAgyDeps
	RuntimeForItems(ctx context.Context, id string) (W122CompactRuntimeConn, error)
	Refusal(code, message string) error
}

// W122CompactRuntimeHandoff reads the recent items from the runtime and
// attaches the local Antigravity checkpoint summary when present.
func W122CompactRuntimeHandoff(d W122CompactRuntimeHandoffDeps, ctx context.Context, timeout time.Duration, id string, skipBackground bool) (sessionassistant.Handoff, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	host, err := d.RuntimeForItems(ctx, id)
	if err != nil {
		return sessionassistant.Handoff{}, err
	}
	if host == nil {
		return sessionassistant.Handoff{}, d.Refusal("gone", "The runtime conversation history is unavailable.")
	}
	items, err := host.CallSessionItems(ctx, id)
	if err != nil {
		return sessionassistant.Handoff{}, err
	}
	summary, after := W122CompactAgySummary(d, host.LocalAgy(), id, items)
	return sessionassistant.Handoff{
		Summary: textfmt.ClipHandoffSummaryBytes(summary, textfmt.HandoffSummaryMaxBytes),
		Recent:  sessionassistant.RecentTurns(items, after, skipBackground),
	}, nil
}

// W122CompactAgyHistory is the checkpoint accessor surface agyRead returns.
type W122CompactAgyHistory interface {
	CheckpointSummary() string
	CheckpointSeq() int
	CheckpointSeqLatest() bool
}

// W122CompactAgyDeps is the node surface the Antigravity checkpoint summary
// reads.
type W122CompactAgyDeps interface {
	AgyAgentPrefix() string
	AgyRootFor(conversation string) string
	AgyBrain(dir, conversation string) (*os.Root, error)
	AgyRead(root *os.Root, key, conversation string) (W122CompactAgyHistory, error)
}

// W122CompactAgySummary reads the latest Antigravity checkpoint summary and
// the sequence to start turns after.
func W122CompactAgySummary(d W122CompactAgyDeps, localAgy bool, id string, items []proto.Item) (string, int) {
	conversation, ok := strings.CutPrefix(id, d.AgyAgentPrefix()+"-")
	if !localAgy || !ok || !nodeclient.ValidSessionID(conversation) {
		return "", 0
	}
	dir := d.AgyRootFor(conversation)
	root, err := d.AgyBrain(dir, conversation)
	if err != nil {
		return "", 0
	}
	defer root.Close()
	h, err := d.AgyRead(root, filepath.Join(dir, conversation), conversation)
	summary := textfmt.ClipHandoffSummaryBytes(h.CheckpointSummary(), textfmt.HandoffSummaryMaxBytes)
	if err != nil || summary == "" {
		return "", 0
	}
	after := h.CheckpointSeq()
	if h.CheckpointSeqLatest() {
		for _, it := range items {
			if it.Compact != nil || (it.Kind == proto.KindNotice && it.Text == transcript.CompactedNotice) {
				after = max(after, it.Seq)
			}
		}
	}
	return summary, after
}

// W122CompactReferenceDeps resolves the native session id and on-disk
// transcript path a handoff reference reports without reading contents.
type W122CompactReferenceDeps interface {
	ResolveSessionAlias(method, id string) string
	AgyHandoffConversation(id string) string
	OwnerLocalAgy(id string) bool
	AgyTranscriptFilePath(conv string) string
	ScopedTranscriptAllows(path string) bool
	CodexThread(id string) (thread string, ok bool)
	RuntimeTranscriptPath(id string) string
	RuntimeSessionID(id string) bool
	RuntimeCodexThreadOf(id string) string
	TranscriptPath(id string) string
}

// W122CompactReference resolves a local file without reading its contents,
// even when the manager already has a summary. It returns the native session
// id and an existing regular transcript file path, or an empty path.
func W122CompactReference(d W122CompactReferenceDeps, id string) (string, string) {
	id = d.ResolveSessionAlias("assistant.handoff", id)
	native := id
	var path string
	if conv := d.AgyHandoffConversation(id); conv != "" {
		native = conv
		if d.OwnerLocalAgy(id) {
			path = d.AgyTranscriptFilePath(conv)
			if !d.ScopedTranscriptAllows(path) {
				path = ""
			}
		}
	} else {
		if thread, ok := d.CodexThread(id); ok && thread != "" {
			native = thread
		} else if alias := d.RuntimeTranscriptPath(id); alias != "" {
			native = alias
		} else if d.RuntimeSessionID(id) {
			if thread := d.RuntimeCodexThreadOf(id); thread != "" {
				native, id = thread, thread
			}
		}
		if nodeclient.ValidSessionID(native) || d.RuntimeSessionID(id) {
			path = d.TranscriptPath(id)
		}
	}
	if path == "" {
		return native, ""
	}
	f, err := os.Open(path)
	if err != nil {
		return native, ""
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return native, ""
	}
	return native, path
}
