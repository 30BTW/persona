package assistant

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Merging rows by hand (#6480, docs/assistant/inbox.md "Merge rows"). The grouping model sometimes splits one matter into
// several rows; the user picks them in Select and merges them. The newest row survives and stands for all of them:
//
//   - the others become its members: hidden from every list (`merged_into`), not open as far as triage, the AI twin and
//     the counts go (InboxItem.open is false for them), but still collected into by their own source, so the survivor
//     reads them: a new message in a member's thread reopens the survivor with it (followMerged, after each round);
//   - the survivor lists its members (`merged_from`: id, source, title; a reply picks one of them), takes the highest tier,
//     the members' counts, and their chain entries by time, headed by "Merged from N rows";
//   - Undo gives the members their rows back (a message that came meanwhile stays in the row it came into).
//
// The survivor keeps its own processing conversation; a member's conversation stays with the member, its entries in the
// chain. A link or push naming a member opens the survivor (GET /api/v1/inbox/{id}).

// InboxMergeRef is the wire shape kept in assistantwire.
type InboxMergeRef = assistantwire.InboxMergeRef

// tierRank compares tiers for the grouping domain (inbox_group.go), which moves in the source/grouping PR.
func tierRank(t string) int { return inboxview.TierRank(t) }

const (
	mergeMax = 20 // rows one merge takes

)

type inboxMergeReply struct {
	// Item is the merged row as listed now; Members are the ids that went into it (gone from the list).
	Item    InboxItem       `json:"item"`
	Members []string        `json:"members"`
	Skipped []inboxBulkSkip `json:"skipped"`
	// Undo is the request body of POST /api/v1/inbox/merge/undo.
	Undo struct {
		ID string `json:"id"`
	} `json:"undo"`
}

// mergeInbox merges the targets: the ones gone, a member already, done, or changed since the list are skipped; fewer
// than two left merges nothing (errMergeNone).
func (s *Service) mergeInbox(ctx context.Context, targets []inboxBulkTarget, now time.Time) (inboxMergeReply, error) {
	out := inboxMergeReply{Members: []string{}, Skipped: []inboxBulkSkip{}}
	visCfg, allowed, extVis := inboxcontext.BulkVisibility(ctx)
	if !extVis {
		fullCfg, configErr := s.inboxConfigFresh(ctx)
		if configErr != nil {
			return out, configErr
		}
		visCfg = fullCfg.Visibility
	}
	lt := make([]ledger.MergeTarget, len(targets))
	for i, t := range targets {
		lt[i] = ledger.NewMergeTarget(t.ID, t.Version)
	}
	res, err := s.inbox.MergeBatch(ctx, lt, visCfg, allowed, extVis, now)
	for _, sk := range res.Skipped() {
		out.Skipped = append(out.Skipped, inboxBulkSkip{ID: sk.ID(), Reason: sk.Reason()})
	}
	if err != nil {
		switch {
		case errors.Is(err, ledger.ErrMergeNone):
			return out, errMergeNone
		case errors.Is(err, ledger.ErrMergeFailed):
			return out, errMergeFailed
		default:
			return out, err
		}
	}
	out.Item = res.Item()
	out.Members = res.Members()
	out.Undo.ID = res.UndoID()
	s.titleMerged(ctx, res.UndoID()) // the model's title for the whole row, when it answers (inbox_merge_title.go)
	return out, nil
}

var (
	errMergeNone   = i18n.ErrEnglish("inbox-errors.merge_none")
	errMergeFailed = i18n.ErrEnglish("inbox-errors.merge_failed")
)

func (s *Service) unmergeInbox(ctx context.Context, id string, now time.Time) ([]InboxItem, error) {
	changed, err := s.inbox.UnmergeBatch(ctx, id, now)
	if err != nil {
		return nil, err
	}
	return changed, nil
}

func (s *Service) inboxMergeRoutes() {
	s.handle("POST /api/v1/inbox/merge", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxMerge(inboxVisGate(s), w, r,
			func(w http.ResponseWriter, r *http.Request) ([]inboxview.MergeItemTarget, bool) {
				return inboxview.DecodeMergeRequest(w, r, mergeMax, errBulkTooMany)
			},
			func(ctx context.Context, raw []inboxview.MergeItemTarget) (inboxMergeReply, error) {
				items := make([]inboxBulkTarget, len(raw))
				for i, t := range raw {
					items[i] = inboxBulkTarget{ID: t.ID(), Version: t.Version()}
				}
				return s.mergeInbox(ctx, items, time.Now())
			},
			func(err error) bool { return err == errMergeNone })
	})
	s.handle("POST /api/v1/inbox/merge/undo", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxUnmerge(inboxVisGate(s), w, r,
			func(w http.ResponseWriter, r *http.Request) (string, bool) {
				return inboxview.DecodeUnmergeRequest(w, r, ledger.ErrNoItem)
			},
			func(_ context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) bool {
				return s.inbox.ItemMembersAllowed(id, visCfg, allowed)
			},
			func(ctx context.Context, id string) ([]InboxItem, error) {
				return s.unmergeInbox(ctx, id, time.Now())
			})
	})
	s.handle("GET /api/v1/inbox/groups", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxGroups(inboxVisGate(s), w, r, inboxview.ParseGroupQuery,
			func(
				q inboxview.GroupQuery, now time.Time,
				visCfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool,
			) assistantwire.InboxExternalGroupsReply {
				return assistantwire.InboxExternalGroupsReply{
					AsOf: now, Groups: s.inbox.ExternalGroups(q, now, visCfg, providerAllowed),
				}
			})
	})
}

// A merged row's title (#7229, docs/assistant/inbox.md "Merge rows"): once the user merges rows, the small-task model
// writes one title for the row from every row's title and summary, in the background. Until it answers, and when it
// cannot, the row keeps the newest row's title. A title the user wrote is never replaced; one the handling conversation
// wrote is, by a merge. The title is the model's (TitleByMerged), so grouping leaves it alone; Undo puts the old one back.

const mergeTitleWait = 60 * time.Second

// titleMerged starts the title for survivor id in the background (inboxBook.titling waits for it in tests).
func (s *Service) titleMerged(ctx context.Context, id string) {
	b := &s.inbox
	b.titling.Add(1)
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer b.titling.Done()
		s.rewriteMergedTitle(ctx, id)
	}()
}

// rewriteMergedTitle asks the model for the merged row's title and writes it when the row is still the same merge.
func (s *Service) rewriteMergedTitle(ctx context.Context, id string) {
	b := &s.inbox
	b.Hold()
	sv := b.Held().Items()[id]
	if sv == nil || len(sv.MergedFrom) == 0 || sv.TitleBy == TitleByUser {
		b.Release()
		return
	}
	merged := len(sv.MergedFrom)
	b.Release()
	allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, sv)
	if visibilityErr != nil || !allowed {
		return
	}
	b.Hold()
	if b.Held().Items()[id] != sv || len(sv.MergedFrom) != merged || sv.TitleBy == TitleByUser {
		b.Release()
		return
	}
	in := prompts.InboxMergeTitleInput{}
	rows := []*InboxItem{sv}
	for _, ref := range sv.MergedFrom {
		if m := b.Held().Items()[ref.ID]; m != nil && m.MergedInto == sv.ID {
			rows = append(rows, m)
		}
	}
	for _, it := range rows {
		in.Items = append(in.Items, prompts.InboxFolderItem{ID: it.ID, Kind: it.Kind, Source: b.sourceName(it.Source), Title: oneLine(it.Title),
			Sender: oneLine(it.Sender), Summary: oneLine(it.Summary), Preview: clip(oneLine(it.Preview), 200)})
	}
	b.Release()
	hello := s.hello(ctx)
	in.Language = answerLanguage(hello.Locale)
	system := prompts.RenderInboxMergeTitle(prompts.InboxMergeTitle{Owner: hello.Owner, Language: answerLanguage(hello.Locale)})
	var out struct {
		Title string `json:"title"`
	}
	cctx, cancel := context.WithTimeout(ctx, mergeTitleWait)
	err := s.inboxModelJSON(cctx, purposeTriageTitle, system, prompts.RenderInboxMergeTitleInput(in), 0, &out)
	cancel()
	title := clip(oneLine(strings.TrimSpace(out.Title)), 40)
	if err != nil || title == "" {
		if err != nil && !s.models().PurposeDisabled(ctx, purposeTriageTitle) { // switched off: nothing went wrong
			s.logf("inbox: merge title %s: %v", id, err)
		}
		return
	}
	b.Hold()
	// Gone, undone, merged with others since, or retitled by the user meanwhile: the answer is about another row.
	if b.Held().Items()[id] != sv || len(sv.MergedFrom) != merged || sv.TitleBy == TitleByUser || title == sv.Title {
		b.Release()
		return
	}
	w := ledger.BeginWrite(sv)
	ledger.NoteMergeTitle(sv)
	sv.Title, sv.TitleBy, sv.MergeTitle = title, TitleByMerged, title
	b.Settle(w)
	b.ForgetListed([]*InboxItem{sv})
	b.Release()
	s.saveWrites(ctx, []*ledger.Write{w}, "its merged title")
}
