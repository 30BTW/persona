package record

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxage"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/connector"
)

const (
	FolderByModel = "model"
	// TitleByUser marks a title the user wrote; a background title pass never replaces it.
	TitleByUser = "user"
	// TitleByMerged marks the title the background pass wrote for a merged row.
	TitleByMerged = "merged"
	NowFolded     = "folded" // folded
	MergeCtxMax   = 6000
	ParentTodo    = "todo"
)

func VersionOf(it *InboxItem) string { return inboxreconcile.ItemVersion(it.ID, it.Last) }

func (it *InboxItem) NoiseCanAgeOut(cutoff time.Time) bool {
	if !inboxage.PastCutoff(it.UpdatedAt, cutoff) {
		return false
	}
	noise := it.Section() == StatusNoise
	folded := noise && it.NowKey() == NowFolded
	// Reopening clears the done fields but keeps the filing event in the chain.
	agedOutBefore := folded && slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == ChainDone && e.By == inboxage.Reason
	})
	return inboxage.NewCandidate(it.UpdatedAt, noise, folded,
		it.Folder != "" && it.FolderBy != FolderByModel, len(it.Handoffs) > 0, it.Follow != nil, it.Handled(),
		it.TodoForward != nil, it.Parent != nil && it.Parent.Kind == ParentTodo,
		it.Agent != nil && it.Agent.TodoID != "", it.Agent != nil && it.Agent.DeferredAt != nil, agedOutBefore,
	).Eligible(cutoff)
}

// Unfiled says the model may be asked where the item goes: no folder, not the user's, not asked about what it holds now.
func (it *InboxItem) Unfiled() bool {
	return it.Folder == "" && it.FolderBy == "" && it.FolderOf != it.Last
}

// NowKey is the item's state key, from the item alone (no clock, no settings: the list memo holds,
// inbox_list_memo.go). An unknown done_by has no mapped key: leave Now empty so the apps keep their own done words.
func (it *InboxItem) NowKey() string {
	var st inboxfollowadapt.NowState
	if !it.Open() {
		latestDoneBy := ""
		if it.DoneBy == "read" {
			for i := len(it.Chain) - 1; i >= 0; i-- {
				if it.Chain[i].Kind == ChainDone {
					latestDoneBy = it.Chain[i].By
					break
				}
			}
		}
		st.Done(it.DoneBy, latestDoneBy, inboxage.Reason)
		return st.Record().NowKey
	}
	st.Open(it.Tier)
	if g := CurrentSuggestion(it); g != nil {
		st.Suggestion(g.Kind, g.Handback)
	}
	if h := it.Handling; h != nil {
		agentState, sid := "", ""
		if it.Agent != nil {
			agentState, sid = it.Agent.State, it.Agent.SessionID
		}
		st.Handling(h.State, agentState, sid)
	}
	if f := it.Follow; f != nil {
		st.Follow(f.Checks, f.Due)
	}
	return st.Record().NowKey
}

// InboxTodoForward is persisted on an InboxItem after deterministic PR/Issue auto-forwarding (#12492).
type InboxTodoForward struct {
	TodoID       string    `json:"todo_id"`
	TodoTitle    string    `json:"todo_title,omitempty"`
	CanonicalURL string    `json:"canonical_url,omitempty"`
	MatchKind    string    `json:"match_kind,omitempty"` // pull_request | issue | link
	Status       string    `json:"status"`               // forwarded | queued | resumed | fallback | failed
	MachineID    string    `json:"machine_id,omitempty"`
	SessionID    string    `json:"session_id,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	ForwardedAt  time.Time `json:"forwarded_at"`
	Last         string    `json:"last,omitempty"` // internal bookkeeping, omitted from Listed
}

// KeepWithoutFoldedNoise keeps handoffs so conversations can show their wrap-up chips.
func (it *InboxItem) KeepWithoutFoldedNoise() bool {
	return inboxview.KeepWithoutFoldedNoise(len(it.Handoffs) > 0, it.Section(), it.NowKey())
}

// MuteOption is one thing an item can be muted by: a tag (connector.TagRepo, TagChat, TagSender) and its value,
// with a name for people.
type MuteOption struct {
	Tag   string `json:"tag"`
	Value string `json:"value"`
	Name  string `json:"name"`
}

var MutableTags = []string{connector.TagRepo, connector.TagChat, connector.TagSender}

// MutesOf is what it can be muted by.
func MutesOf(it *InboxItem) []MuteOption {
	var connTags []connector.Tag
	if it.Connector != nil {
		connTags = it.Connector.Tags
	}
	var feed, senderID string
	var isGroup bool
	hasLark := it.Lark != nil && it.Doc == nil && it.Moment == nil
	if hasLark {
		feed, isGroup, senderID = it.Lark.FeedID, it.Lark.IsGroup, it.Lark.SenderID
	}
	var email, fromName string
	if it.Mail != nil {
		email, fromName = it.Mail.From.Email, it.Mail.From.Name
	}
	return inboxcontext.ExtractMuteOptions(MutableTags,
		it.Connector != nil, connTags,
		hasLark, feed, cmp.Or(it.Where, it.Title), isGroup, senderID, it.Sender,
		it.Mail != nil, email, fromName,
		func(tag, value, name string) MuteOption { return MuteOption{Tag: tag, Value: value, Name: name} },
		func(o MuteOption) string { return o.Tag })
}

type InboxParent struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	By   string `json:"by,omitempty"`
}

// StateOf is an item's stored form, leaving out the arrival stamp the save itself sets (arrived). Under b.mu.
func StateOf(it *InboxItem) []byte {
	c := *it
	c.ArrivedOf, c.ArrivedAt = "", time.Time{}
	raw, _ := json.Marshal(&c)
	return raw
}
