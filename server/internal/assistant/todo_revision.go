package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/revision"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The pushed web read first asks for this cheap validator (#13804). It hashes the write revision, stable view classes
// and list settings and labels. Formatting every row, its brief, lineage and runs just to answer 304 was the costly
// part of #9590's full-list ETag. The old GET /todos response is unchanged.
//
// A full read emits a token for its projection inputs when its write revision and stable classes still agree.
// A concurrent change can cost a later full read. The per-process instance prevents a restarted manager from
// reusing a token. The state and its publication lock live in task/revision; this file reads settings and hashes the
// root projection.

// todoRevisionChanged invalidates a list and schedules its refresh, including changes outside the to-do rows.
func (s *Service) todoRevisionChanged() {
	s.revision.Changed()
	s.revision.LogWriters(time.Now(), s.logf)
	s.todoListResponses.sessions.Invalidate("")
	s.todosPushSoon()
}

func (s *Service) todoCategoriesChanged() {
	s.revision.CategoriesChanged()
	s.todosPushSoon()
}

// todoRevisionPrefs are the effective settings that affect the list projection.
type todoRevisionPrefs struct {
	V2                      bool // retained in the settings fingerprint
	FoldChildren            bool
	PendingReview           int
	CanWait                 int
	Timezone                string
	AutoSeen                string
	QuietHours              string
	DigestMinutes           int
	RestartResume           bool
	PrioritizeOwnerRequests bool
	RuleSuggestions         bool
	DirectionDecisionsWait  bool `json:",omitempty"`
}

func todoRevisionPrefsOf(v Settings) todoRevisionPrefs {
	return todoRevisionPrefs{
		V2: true, FoldChildren: v.todosV2FoldChildrenOn(),
		PendingReview: v.todosV2PendingReviewSLAHours(), CanWait: v.todosV2CanWaitSLAHours(),
		Timezone: v.Zone.Name(), AutoSeen: v.todosV2AutoSeenMode(), QuietHours: v.todosV2QuietHours(),
		DigestMinutes: v.todosV2DigestWindowMinutes(), RestartResume: v.restartAutoResumeOn(),
		PrioritizeOwnerRequests: prioritizeOwnerRequestsOf(v), RuleSuggestions: quietOn(v.RuleSuggestionsEnabled), DirectionDecisionsWait: set(v.DirectionDecisionsWait),
	}
}

func todoReadMetadataOf(v Settings) assistantwire.TodoReadMetadata {
	raw, _ := json.Marshal(todoRevisionPrefsOf(v))
	sum := sha256.Sum256(raw)
	return assistantwire.TodoReadMetadata{
		SettingsRevision: hex.EncodeToString(sum[:16]),
		TodoContract: &assistantwire.TodoReadCapabilities{
			Version: 1, CanonicalStates: true, ProjectGroups: true, PrimaryWait: true, PendingDecisions: true, WriteCounts: true,
		},
	}
}

func (s *Service) todoCountRevision(writes uint64, cfg Settings, counts assistantwire.TodoBoardCounts) string {
	return todolist.CountRevision(s.revision.Instance(), writes, todoReadMetadataOf(cfg).SettingsRevision, counts)
}

// todoBoardCountsAt projects the complete board at now and returns its canonical totals, the same counts the
// GET /todos board stamps into count_revision. Write receipts fingerprint these full-board totals so a base
// revision names the snapshot the bounded write delta is applied to; the delta itself stays window-scoped.
func (s *Service) todoBoardCountsAt(ctx context.Context, now time.Time, cfg Settings) (assistantwire.TodoBoardCounts, error) {
	rows, err := s.collectTodoRows(ctx, false, nil, cfg.Zone.Location())
	if err != nil {
		return assistantwire.TodoBoardCounts{}, err
	}
	p := s.projectTodoRows(ctx, rows, now, nil, cfg, false)
	if p.err != nil {
		return assistantwire.TodoBoardCounts{}, p.err
	}
	if p.taskListErr != nil {
		return assistantwire.TodoBoardCounts{}, p.taskListErr
	}
	applyTodoProjection(rows, p)
	board := buildTodoBoardProjectionWithOptions(rows, nil, cfg.todosV2FoldChildrenOn(), p.counts())
	return board.Counts, nil
}

func (s *Service) todoRevisionFor(rev revision.Revision, views projection.RevisionViews, known bool, prefs todoRevisionPrefs, labels map[string]string) string {
	views.Sort()
	// JSON sorts map keys, so the fingerprint is stable across reads of the same direction labels.
	raw, _ := json.Marshal(struct {
		Instance   string                   `json:"instance"`
		Writes     uint64                   `json:"writes"`
		Categories uint64                   `json:"categories,omitempty"`
		Known      bool                     `json:"known"`
		Views      projection.RevisionViews `json:"views"`
		Prefs      todoRevisionPrefs        `json:"prefs"`
		Labels     map[string]string        `json:"labels"`
	}{Instance: s.revision.Instance(), Writes: rev.Rows(), Categories: rev.Categories(), Known: known, Views: views, Prefs: prefs, Labels: labels})
	sum := sha256.Sum256(raw)
	return `W/"tr1-` + hex.EncodeToString(sum[:16]) + `"`
}

// todoRevisionCurrent reads stable classes and the small set of settings and labels that can change a list
// independently of its rows. It never loads, formats or projects the to-do list.
func (s *Service) todoRevisionCurrent(ctx context.Context) string {
	views, known := s.viewBook.Views()
	cfg, _ := s.settingsLastGood(ctx)
	labels := s.todoDirectionLabels(ctx, cfg)
	return s.todoRevisionFor(s.revision.ListRevision(), views, known, todoRevisionPrefsOf(cfg), labels)
}

// tagTodoRevision attaches a token only when the writes and stable view classes agree with the full answer.
// Both hashes use the settings and labels that produced the answer.
func (s *Service) tagTodoRevision(w http.ResponseWriter, rev revision.Revision, p todoProjection, prefs todoRevisionPrefs, labels map[string]string) {
	if rev != s.revision.ListRevision() {
		return
	}
	views := taskview.SnapshotClasses(p.facts, p.views, p.historical)
	tag := s.todoRevisionFor(rev, views, true, prefs, labels)
	current, known := s.viewBook.Views()
	if tag == s.todoRevisionFor(rev, current, known, prefs, labels) && rev == s.revision.ListRevision() {
		w.Header().Set(assistantwire.TodoRevisionHeader, tag)
	}
}

func todoRevisionMatches(lines []string, tag string) bool {
	for _, line := range lines {
		for _, candidate := range strings.Split(line, ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" || candidate == tag {
				return true
			}
		}
	}
	return false
}

func (s *Service) todoRevisionRead(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(RoleHeader) == roleExtension {
		// extensionRows has its own scoped projection, which this internal validator does not describe.
		apierr.WriteCode(w, http.StatusConflict, "todo_revision_unavailable", errors.New("revision unavailable for extension rows"))
		return
	}
	tag := s.todoRevisionCurrent(r.Context())
	writes := s.revision.Writes()
	w.Header().Set("ETag", tag)
	w.Header().Set(assistantwire.TodoRevisionHeader, tag)
	w.Header().Set(assistantwire.TodoWriteSeqHeader, strconv.FormatUint(writes, 10))
	if todoRevisionMatches(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	apierr.WriteJSON(w, struct {
		Revision     string `json:"revision"`
		TodoWriteSeq uint64 `json:"todo_write_seq,omitempty"`
	}{Revision: tag, TodoWriteSeq: writes})
}
