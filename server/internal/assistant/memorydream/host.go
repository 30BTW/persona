// Package memorydream is the assistant's memory dreaming (docs/assistant/assistant.md "Memory dreaming"): a background
// loop that every five minutes settles the runs a restart or a lost reply left open and runs two passes, the
// preferences pass, which turns the owner's new words in the idle main conversation into a memory change applied on
// their computer, and the style pass, which turns the owner's edits of approved sends into style proposals and
// regression cases; the runs' journal, the proposals' and the style's stores; and the review routes (the runs' status
// and undo, the proposals' list, approval and rejection), with the visibility of every source they show. It moved out
// of the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest
// of the assistant only through its Host, and the root reaches it only through its exported names.
//
//persona:layer application
package memorydream

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// dreamLeaderTarget is one active direction-leader conversation that may feed the leader dream pass. It stays
// unexported with unexported fields: the whole leader-selection flow is internal to this component and the root only
// supplies the shared supervision directory, so no exported application record is introduced.
type dreamLeaderTarget struct {
	machine string
	session string
	online  bool
}

// Host is what the memory dreaming takes from the rest of the assistant: the platform's base and its routes, and what
// it asks of the other parts in its own words (docs/server/architecture.md "The assistant root package"). The root's
// kernel/assembly/workflows.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// Binding is the owner's settings as a pass reads them, once (Binding's doc).
	Binding(ctx context.Context) Binding
	// ConversationAvailable is nil when conversation id may be shown. The global deletion check runs first; with a
	// non-empty machine the computer's own deletion record is checked next and, when available is still nil,
	// shadowed says another assistant row shadows it. A read failure is an error.
	ConversationAvailable(ctx context.Context, machine, id string) (available error, shadowed bool)
	// ConversationRowSpace is row's own space and whether it is known; an offline logical conversation's placeholder
	// is known only when its space is.
	ConversationRowSpace(ctx context.Context, row proto.Session) (string, bool)
	// OriginMachineRow is one per-machine step of the origin gate, in the old order: row is the session as that
	// computer lists it and ok says it exists; offline says it is an offline logical placeholder; then the deletion
	// record for the same id, with its noted space and read error. The root skips the deletion read when the row
	// already names a space, matching the gate's short-circuit.
	OriginMachineRow(ctx context.Context, machine, session string) (row proto.Session, ok, offline bool, deletedSpace string, deleted bool, delErr error)
	// HasBotInboxItem says whether an Inbox item of the target conversation or contact (targetIDs, chats) is a bot's;
	// true when the Inbox cannot be read.
	HasBotInboxItem(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) bool
	// HistorySession is session sid on machine as its history reads it: the physical row the fleet lists, else the
	// session as its machine lists it; assistant says the row is one of this manager's assistant conversations.
	HistorySession(ctx context.Context, machine string, sid string) (row proto.Session, assistant, ok bool)
	// HoldDeletes holds conversation deletions off until the func it returns runs, so a deletion cannot commit
	// between the last check of a source and the answer that shows it.
	HoldDeletes() func()
	// InboxConfig reads the hub's Inbox settings now. cache selects the fresh read that also stores the result in
	// the assistant's cached configuration; false asks the hub directly without touching that cache. An error when
	// the hub cannot say.
	InboxConfig(ctx context.Context, cache bool) (assistantwire.InboxConfig, error)
	// JustMeNow says whether the owner asked for "just me" in session on machine now.
	JustMeNow(machine string, session string) bool
	// KBWriteFacts is what the assistant's information policy says of text for the knowledge-base write gate. For a
	// named session it first reports waiting (its tag is pending) or the session's non-empty space without tagging
	// the text; otherwise it tags the text and reports whether tagging timed out and whether the text's track
	// policy denies a knowledge-base write or redacts. The component applies the gate's order and decision.
	KBWriteFacts(ctx context.Context, text string, session string) (deniesWrite, redacts, timedOut, waiting bool, space string)
	// Knowledge is the assistant's knowledge base.
	Knowledge() *knowledge.Component
	// LogicalIndex is the logical conversations by machine and session, as last read.
	LogicalIndex() (map[[2]string]*db.LogicalConversation, error)
	// Models is the assistant's models, for the preferences pass's model.
	Models() *models.Component
	// OriginRecord is the raw origin state the gate reads. guestBlocked says a meeting guest owns session or that
	// cannot be told; untrusted says the origin is unknown, an extension or a Lark agent; waiting says an
	// information tag of session is pending; inboxExcluded is the Inbox visibility result for an Inbox origin's
	// item (read only for that kind of origin, failing closed). The root short-circuits the reads after a blocking
	// earlier fact.
	OriginRecord(ctx context.Context, session string, vis *assistantwire.InboxVisibilityConfig) (guestBlocked bool, kind, ref string, untrusted, waiting, inboxExcluded bool)
	// OriginSpace is the space facts the origin gate reads for session: its own space from the supervisor seat,
	// caller context or listed row; cwd from the request's caller context on dirMachine; dirMachine is the
	// computer the direction lookup gives. When selfSpace is non-empty the later reads are skipped.
	OriginSpace(ctx context.Context, session string, direction func(session string) string) (selfSpace, cwd, dirMachine string)
	// OriginPolicy is the other owners' visibility facts for session, asked after its machine and personal-space
	// facts. categoriesBlocked is the durable information-category policy result; todoSpace is the first non-empty
	// space named on a to-do tied to session (origin, supervisor or bound agent); todosBlocked is the shared
	// to-do/session visibility result; err says the category or to-do state could not be read. The origin gate
	// combines them and fails closed on err. The root stops at the first blocking category or to-do, as the old
	// ordered check did.
	OriginPolicy(ctx context.Context, session string) (categoriesBlocked bool, todoSpace string, todosBlocked bool, err error)
	// OwnerStyle is the owner's style samples and visibility rules.
	OwnerStyle() *ownerstyle.Component
	// PhysicalLogicalIndex is the logical conversation index holds for session on machine or one of its aliases; nil
	// for none, and an error when two aliases name different ones.
	PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error)
	// ReadNotedSpaces is the space noted for each of the conversations ids, by id, with the store's error.
	ReadNotedSpaces(ctx context.Context, ids []string) (map[string]string, error)
}

// Component is the memory dreaming. Persistent state lives in the store, while activeRuns and activeUndos track
// in-process operations so periodic recovery does not abort a live approval or double-execute an in-flight undo.
type Component struct {
	host        Host
	background  *Background
	inFlightMu  sync.Mutex
	activeRuns  map[assistantwire.MemoryDreamOperationID]int
	activeUndos map[assistantwire.MemoryDreamOperationID]int
}

// New is the memory dreaming on h. It starts no goroutine: review routes, history and provenance stay available
// without Background, which the composition root starts only for idle generation.
func New(h Host) *Component {
	c := &Component{host: h}
	c.background = newBackground(c)
	return c
}

func (c *Component) trackInFlightRun(id assistantwire.MemoryDreamOperationID) func() {
	if id == "" {
		return func() {}
	}
	c.inFlightMu.Lock()
	if c.activeRuns == nil {
		c.activeRuns = map[assistantwire.MemoryDreamOperationID]int{}
	}
	c.activeRuns[id]++
	c.inFlightMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.inFlightMu.Lock()
			if n := c.activeRuns[id]; n <= 1 {
				delete(c.activeRuns, id)
			} else {
				c.activeRuns[id] = n - 1
			}
			c.inFlightMu.Unlock()
		})
	}
}

func (c *Component) isInFlightRun(id assistantwire.MemoryDreamOperationID) bool {
	if id == "" {
		return false
	}
	c.inFlightMu.Lock()
	defer c.inFlightMu.Unlock()
	return c.activeRuns[id] > 0
}

func (c *Component) trackInFlightUndo(id assistantwire.MemoryDreamOperationID) func() {
	if id == "" {
		return func() {}
	}
	c.inFlightMu.Lock()
	if c.activeUndos == nil {
		c.activeUndos = map[assistantwire.MemoryDreamOperationID]int{}
	}
	c.activeUndos[id]++
	c.inFlightMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.inFlightMu.Lock()
			if n := c.activeUndos[id]; n <= 1 {
				delete(c.activeUndos, id)
			} else {
				c.activeUndos[id] = n - 1
			}
			c.inFlightMu.Unlock()
		})
	}
}

func (c *Component) isInFlightUndo(id assistantwire.MemoryDreamOperationID) bool {
	if id == "" {
		return false
	}
	c.inFlightMu.Lock()
	defer c.inFlightMu.Unlock()
	return c.activeUndos[id] > 0
}
