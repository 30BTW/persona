package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Tagging information with categories (#13246, docs/assistant/health.md "Information categories"). Collecting is not
// limited: every assistant conversation is tagged, whatever track it runs in, so its information can follow its
// categories wherever it is used. A conversation's categories are its track's default categories (a floor nobody
// takes away) and what was tagged since: by the info.tag use after each turn, by an agent, or by the user, who alone
// takes one away. The categories only grow otherwise.

const (
	// infoTagTurnText bounds how much of a turn (what the user said, then the reply) is tagged.
	infoTagTurnText = 1000
	infoTagCacheMax = 4000
	// infoCategoryStoreTimeout bounds reading or writing one object's categories.
	infoCategoryStoreTimeout = 5 * time.Second
)

// Completed-turn tagging is asynchronous, so a slow model stream has time to finish without delaying the user.
var infoTagTurnTimeout = time.Minute // a var so tests can compress the budget without sleeping

// infoCategoryStore keeps the categories (assistant_info_categories).
type infoCategoryStore interface {
	AddInfoCategories(ctx context.Context, kind, ref string, cats []string, by, model string) error
	RemoveInfoCategories(ctx context.Context, kind, ref string, cats []string) error
	InfoCategories(ctx context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error)
}

var _ infoCategoryStore = (*db.DB)(nil)

// Who tags a category (assistant_info_categories.by): the user is the only one who takes one away.
const (
	infoTaggedByModel = "model"
	infoTaggedByAgent = "agent"
	infoTaggedByUser  = db.InfoCategoryByUser
)

// normalCategories are cats as the manager keeps them: known ones only, each once, in order. ok is false when one was
// not a known category (it is left out).
func normalCategories(cats []string) (out []string, ok bool) {
	return infotagcap.Normalize(cats, infoCategories)
}

// conversationCategories are the information categories of conversation sid (a session id, on whichever computer it
// runs): its track's default categories and the ones tagged and not taken away by the user. ok is false when they
// could not all be told (its track or the store could not be read): a use outside its track takes it then for
// sensitive.
func (s *Service) conversationCategories(ctx context.Context, sid string) (cats []string, ok bool) {
	cats, _, ok = s.conversationCategoryState(ctx, sid)
	return cats, ok
}

// conversationCategoryState is conversationCategories, and whether the conversation was ever tagged (the store keeps
// a row for it, infoNoneTagged for none found).
func (s *Service) conversationCategoryState(ctx context.Context, sid string) (cats []string, tagged, ok bool) {
	space, known := s.conversationSpace(ctx, sid)
	return s.categoryStateIn(ctx, sid, space, known)
}

// categoryStateIn is conversationCategoryState of conversation sid of track space, known telling whether its track
// is.
func (s *Service) categoryStateIn(ctx context.Context, sid, space string, known bool) (cats []string, tagged, ok bool) {
	floor, registered := s.trackFloor(ctx, space)
	cats = append(cats, floor...)
	ok = known && registered
	if st, durable := s.store().(infoCategoryStore); durable && sid != "" {
		rctx, cancel := context.WithTimeout(ctx, infoCategoryStoreTimeout)
		rows, err := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{sid})
		cancel()
		if err != nil {
			s.logf("info categories: read %s: %v", sid, err)
			ok = false
		}
		for _, r := range rows[sid] {
			tagged = true
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
	}
	cats, _ = normalCategories(cats)
	return cats, tagged, ok
}

// tagConversation adds cats to conversation sid's categories, by a tagger (model names the model, when one did): a
// category the user took away is not added back unless by is the user. Unknown categories are left out.
func (s *Service) tagConversation(ctx context.Context, sid string, cats []string, by, model string) error {
	cats, _ = normalCategories(cats)
	st, durable := s.store().(infoCategoryStore)
	if !durable || sid == "" || len(cats) == 0 {
		return nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), infoCategoryStoreTimeout)
	defer cancel()
	return st.AddInfoCategories(wctx, db.InfoCategoryConversation, sid, cats, by, model)
}

// infoTagTurnSettled tags the turn of assistant conversation machine/sid that just ended, unless a send or the run its
// end started (infoTagTurnStart) already tagged it (infoTagLatest, shared through infotagwait); a meeting's batch is no
// turn here (turnEnded).
func (s *Service) infoTagTurnSettled(ctx context.Context, machine, sid string) {
	s.infoTagWaiting.Resolve(ctx, sid, infoTagTurnTimeout+infoCategoryStoreTimeout, s.infoTagLatest(machine, sid, infoTagTurnTimeout))
}

// infoTagLatest tags the latest turn of assistant conversation machine/sid within timeout: what the user said and the
// reply, its first infoTagTurnText characters. It reports whether nothing is left to tag; a turn that cannot be read
// or tagged, or a newer one at work, leaves the conversation's categories as they were and the conversation waiting.
func (s *Service) infoTagLatest(machine, sid string, timeout time.Duration) func(context.Context) bool {
	return func(ctx context.Context) bool {
		if _, durable := s.store().(infoCategoryStore); !durable {
			return true
		}
		sess, ok := s.decoratedSession(machine, sid)
		if !ok {
			sess, ok = s.session(ctx, machine, sid)
		}
		if !ok || !sess.Assistant || sess.Starting {
			return !(ok && sess.Assistant) // a conversation still starting is tagged at its turn's end
		}
		if sess.Status == proto.StatusWorking {
			return false // a newer turn: tagged when it ends
		}
		ask, answer, turnItems, err := turnread.Last(ctx, s, machine, sid)
		if err != nil {
			return false
		}
		text := infotagcap.TurnText(ask, answer, infoTagTurnText)
		if text == "" {
			return true
		}
		// Native transcript close only: a pre-read session status must not invent a turn identity.
		turnID, _ := transcript.LastTurnEnd(turnItems)
		focus := s.infoTagFocus(ctx, spaceOf(sess))
		fp, fpErr := s.models().ModelFingerprint(ctx, models.PurposeInfoTag)
		capKey := ""
		if fpErr == nil {
			capKey = infotagcap.Key(infoCategoriesVersion, fp, strings.Join(focus, ","), text)
			if cached, ok := s.infoTags.Get(capKey); ok {
				s.infoTags.RecordSuccess(sid)
				if err := s.keepTurnTags(ctx, sid, cached); err != nil {
					s.logf("info categories: tag %s: %v", sid, err)
					return false
				}
				return true // consume a successful local answer even if this sid was capped
			}
			now := time.Now()
			allowed := false
			if timeout < infoTagTurnTimeout {
				allowed = s.infoTags.BeforeShort(sid, fp, capKey, now)
			} else {
				allowed = s.infoTags.Before(sid, fp, capKey, now)
			}
			if !allowed {
				if turnID == "" {
					return false // no native closing identity: never turn a suppressed probe into a known floor
				}
				fails := s.infoTags.Failures(sid)
				s.logf("info tag %s: failure cap after %d attempts; using the deterministic track floor", sid, fails)
				return true // settle the waiter; categoryStateIn merges the floor without a fake model-none row
			}
		}
		var cats []string
		if fpErr != nil {
			err = fpErr // one fingerprint snapshot; never do a second, differently-attributed model call
		} else {
			cats, err = s.infoTagResolved(ctx, text, focus, timeout, fp, capKey)
		}
		if err != nil && !modelUnconfigured(err) {
			shortDeadline := errors.Is(err, context.DeadlineExceeded) && timeout < infoTagTurnTimeout
			if fpErr == nil && !shortDeadline {
				record := s.infoTags.RecordFailure
				if timeout < infoTagTurnTimeout {
					record = s.infoTags.RecordShortFailure
				}
				if record(sid, fp, capKey, turnID, time.Now()) {
					s.logf("info tag %s: consecutive failure cap reached across turns", sid)
					return true // the cap-reaching failure itself settles the waiter with the track floor
				}
			}
			s.logf("info tag %s: %v", sid, infoTagFailure(err))
			return false
		}
		if err == nil {
			if fpErr == nil {
				s.infoTags.RecordSuccess(sid)
			}
			if err := s.keepTurnTags(ctx, sid, cats); err != nil {
				s.logf("info categories: tag %s: %v", sid, err)
				return false
			}
		}
		return true
	}
}

// keepTurnTags keeps what the model tagged of a turn of conversation sid: its categories, or that it was tagged with
// none (infoNoneTagged).
func (s *Service) keepTurnTags(ctx context.Context, sid string, cats []string) error {
	cats, _ = normalCategories(cats)
	if len(cats) > 0 {
		return s.tagConversation(ctx, sid, cats, infoTaggedByModel, "")
	}
	st, durable := s.store().(infoCategoryStore)
	if !durable {
		return nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), infoCategoryStoreTimeout)
	defer cancel()
	return st.AddInfoCategories(wctx, db.InfoCategoryConversation, sid, []string{infoNoneTagged}, infoTaggedByModel, "")
}

// infoTagFocus are the categories a track's tagging looks for especially (InfoTag.Focus): its effective tag_focus
// (#13472) and its default categories, which everything from it carries anyway (the health space's focus stays health).
// None for the main space or a track the registry does not know.
func (s *Service) infoTagFocus(ctx context.Context, space string) []string {
	e, ok := s.trackEntryOf(ctx, space)
	if !ok {
		return nil
	}
	focus, _ := normalCategories(append(slices.Clone(e.DefaultCategories), e.Config.TagFocus...))
	return focus
}

// infoTagFailure says why tagging failed, never the text: unconfigured, paused, timeout or the error.
func infoTagFailure(err error) string {
	switch {
	case modelUnconfigured(err):
		return "no model set up"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	if paused, _ := modelPaused(err); paused {
		return "model paused"
	}
	return err.Error()
}

// infoTag tags text with the information categories it carries, by the info.tag use; timeout bounds the model's
// call alone, not reading which model it is. Answers are kept by the text, the focus and the model, so the same text
// is tagged once.
func (s *Service) infoTag(ctx context.Context, text string, focus []string, timeout time.Duration) ([]string, error) {
	return s.infoTagResolved(ctx, text, focus, timeout, "", "")
}

func (s *Service) infoTagResolved(ctx context.Context, text string, focus []string, timeout time.Duration, fp, key string) ([]string, error) {
	focus, _ = normalCategories(focus)
	var err error
	if fp == "" {
		fp, err = s.models().ModelFingerprint(ctx, models.PurposeInfoTag)
		if err != nil {
			return nil, err
		}
	}
	if key == "" {
		key = infotagcap.Key(infoCategoriesVersion, fp, strings.Join(focus, ","), text)
	}
	if cats, ok := s.infoTags.Get(key); ok {
		return cats, nil
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	cats, err := tagInfoWith(cctx, s.models().PurposeModel(models.PurposeInfoTag), text, focus)
	cancel()
	if err != nil {
		return nil, err
	}
	s.infoTags.Put(key, cats, infoTagCacheMax)
	return cats, nil
}

// tagInfoWith asks m for text's categories. An answer naming a category the manager does not know keeps the known
// ones.
func tagInfoWith(ctx context.Context, m jsonModel, text string, focus []string) ([]string, error) {
	return infotagcap.TagInfoWith(ctx, m, text, focus, infoCategories)
}
