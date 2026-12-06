package assistant

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
)

// What usage is told of a piece of information on its way somewhere (#13246, docs/assistant/health.md "Using
// information by scene", unified dispatch and supervision design section 3.4). Two sources, by scene:
//
//   - A text leaving Persona (handed to an agent, a push, sent to other people, written to the knowledge base: scenes
//     3, 4, 5 and 7) carries its own categories, tagged on the spot within infoTagExitTimeout, and its track's default
//     categories (exitUse). Never the conversation's accumulated ones: a long conversation such as the main chat
//     would soon carry every category and have everything confirmed. When the text cannot be tagged in time, every
//     registered space (main and non-main alike) uses only its default categories.
//   - A conversation itself (read by an extension, recalled elsewhere: scenes 6 and 2) carries its categories
//     (conversationUse); while a turn of it waits to be tagged they are not known.
//
// With no model set up for info.tag nothing is tagged: a text or a conversation then carries its track's default
// categories, as before tagging (the health space's every switch stays on, the main space's off).

// infoTagExitTimeout bounds tagging a text on its way out.
const infoTagExitTimeout = 3 * time.Second

// infoTagPending are the conversations with a turn ended and not tagged yet (or whose tagging failed), by session id.
// Kept in memory: a restart forgets them, and they read as tagged by what was kept.
type infoTagPending struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (p *infoTagPending) set(sid string, on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !on {
		delete(p.ids, sid)
		return
	}
	if p.ids == nil {
		p.ids = map[string]bool{}
	}
	p.ids[sid] = true
}

func (p *infoTagPending) has(sid string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ids[sid]
}

// infoTagConfig resolves the active ai.Config for info.tag when tagging is enabled and usable.
func (s *Service) infoTagConfig(ctx context.Context) (ai.Config, bool) {
	if s.noInfoTag {
		return ai.Config{}, false
	}
	b, err := s.models().ResolveModel(ctx, models.PurposeInfoTag)
	if err != nil {
		return ai.Config{}, false
	}
	c, err := s.models().ApiConfig(ctx, b)
	return c, err == nil && c.Configured()
}

// infoTagConfigured: the info.tag use resolves to a model it can call (and tagging is not switched off: noInfoTag).
func (s *Service) infoTagConfigured(ctx context.Context) bool {
	_, ok := s.infoTagConfig(ctx)
	return ok
}

// infoTagging: what an assistant conversation says is tagged here (a store that keeps the categories, a model for
// info.tag).
func (s *Service) infoTagging(ctx context.Context) bool {
	_, durable := s.store().(infoCategoryStore)
	return durable && s.infoTagConfigured(ctx)
}

// infoTagTurnEnded: a turn of conversation sid ended; until it is tagged, the conversation's categories are not known.
func (s *Service) infoTagTurnEnded(ctx context.Context, sid string) {
	if sid != "" && s.infoTagging(ctx) {
		s.infoTagWaiting.set(sid, true)
	}
}

// trackFloor is what everything from track space carries at least: its default categories (none for the main
// space), and whether the track is one the registry knows (one it does not is taken for sensitive).
func (s *Service) trackFloor(ctx context.Context, space string) ([]string, bool) {
	if space == "" {
		return nil, true
	}
	e, ok := s.trackEntryOf(ctx, space)
	return e.DefaultCategories, ok
}

// conversationUse is conversation sid's information as a whole, for an extension reading it or a recall elsewhere
// (scenes 6 and 2): its categories (conversationCategories), not known while a turn of it waits to be tagged or when
// they could not be read.
func (s *Service) conversationUse(ctx context.Context, sid string) infoUse {
	space, _ := s.conversationSpace(ctx, sid)
	cats, _, ok := s.conversationCategoryState(ctx, sid)
	return infoUse{Categories: cats, Known: ok && !s.infoTagWaiting.has(sid), SourceTrack: space, Rules: s.trackRules(ctx, space)}
}

// exitUse is text's information on its way out of conversation sid of track space (scenes 3, 4, 5 and 7): the
// categories tagged of the text within infoTagExitTimeout, and its track's default categories. A track already
// sensitive by default asks no model; with none set up the text carries its track's categories. When the text cannot
// be tagged in time (timeout, model failure, or CLI route in the main space), every registered space uses only its
// default categories and never falls back to the conversation's accumulated categories.
func (s *Service) exitUse(ctx context.Context, text, sid, space string) infoUse {
	info, _ := s.exitUseTagged(ctx, text, sid, space)
	return info
}

// exitUseTagged is exitUse together with whether text tagging timed out or failed (privacy.Tag).
func (s *Service) exitUseTagged(ctx context.Context, text, sid, space string) (infoUse, privacy.Tag) {
	floor, known := s.trackFloor(ctx, space)
	info := infoUse{Categories: floor, Known: known, SourceTrack: space, Rules: s.trackRules(ctx, space)}
	text = strings.TrimSpace(text)
	if !known || len(floor) > 0 || text == "" {
		return info, privacy.TagTagged()
	}
	cfg, configured := s.infoTagConfig(ctx)
	if !configured {
		return info, privacy.TagTagged()
	}
	if space == "" && cfg.RunLauncher != "" {
		return info, privacy.TagTimedOut()
	}
	cats, err := s.infoTag(ctx, infoTagClip(text), s.infoTagFocus(ctx, space), infoTagExitTimeout)
	if err == nil || modelUnconfigured(err) {
		info.Categories, _ = normalCategories(append(cats, floor...))
		return info, privacy.TagTagged()
	}
	s.logf("info tag: a text leaving %q: %v", sid, infoTagFailure(err))
	return info, privacy.TagTimedOut()
}

// privacyDecide evaluates outbound text leaving conversation sid of space across boundary through privacy.Decide,
// unifying the static trackPolicy (source default categories) and dynamic exitPolicy (text tags). When the source
// space is registered with non-confirming defaults and the destination stays inside the caller's custody boundary,
// privacy.Decide always allows without calling the text-tagging model.
func (s *Service) privacyDecide(ctx context.Context, text, sid, space string, boundary privacy.Boundary) (privacy.Verdict, infoUse) {
	floor, known := s.trackFloor(ctx, space)
	defaultConfirm := privacy.ConfirmNone()
	if s.trackPolicy(ctx, space).ConfirmOutbound {
		defaultConfirm = privacy.ConfirmRequired()
	}
	if known && defaultConfirm == privacy.ConfirmNone() && boundary == privacy.BoundaryInside() {
		info := infoUse{Categories: floor, Known: true, SourceTrack: space, Rules: s.trackRules(ctx, space)}
		verdict := privacy.Decide(
			privacy.NewText(privacy.TagTagged(), privacy.ConfirmNone()),
			privacy.NewSource(privacy.TrackRegistered(), privacy.ConfirmNone()),
			boundary,
		)
		return verdict, info
	}
	info, tagState := s.exitUseTagged(ctx, text, sid, space)
	trackKnown := privacy.TrackUnknown()
	if info.Known {
		trackKnown = privacy.TrackRegistered()
	}
	tagConfirm := privacy.ConfirmNone()
	if policyOf(info).ConfirmOutbound {
		tagConfirm = privacy.ConfirmRequired()
	}
	verdict := privacy.Decide(
		privacy.NewText(tagState, tagConfirm),
		privacy.NewSource(trackKnown, defaultConfirm),
		boundary,
	)
	return verdict, info
}

// infoTagClip is the part of a text tagged: its first infoTagTurnText runes.
func infoTagClip(text string) string {
	if r := []rune(text); len(r) > infoTagTurnText {
		return string(r[:infoTagTurnText])
	}
	return text
}

// exitPolicy is the policy of text leaving conversation sid of track space (exitUse).
func (s *Service) exitPolicy(ctx context.Context, text, sid, space string) TrackPolicy {
	return policyOf(s.exitUse(ctx, text, sid, space))
}

// conversationPolicy is the policy of conversation sid as a whole (conversationUse). The extension side and the
// main chat's reads still hide by track; they switch to this in the next step (#13246).
func (s *Service) conversationPolicy(ctx context.Context, sid string) TrackPolicy {
	return policyOf(s.conversationUse(ctx, sid))
}

// putConversationCategories attaches conversation sid's accumulated information categories to an assistant.send,
// session.send (via SendParams) or assistant.answer_again call so its process gets PERSONA_CATEGORIES when started or
// resumed (#13246). When the conversation's categories are not known (a turn waiting to be tagged, an unreadable store,
// an unknown track or unplaced conversation), categories_unknown tells the node to leave PERSONA_CATEGORIES unset
// rather than fall back to the directory's default categories.
func (s *Service) putConversationCategories(ctx context.Context, sid string, p map[string]any) {
	delete(p, "categories")
	delete(p, "categories_unknown")
	if sid == "" {
		return
	}
	space, known := s.conversationSpace(ctx, sid)
	if !known {
		p["categories_unknown"] = true
		return
	}
	cats, _, ok := s.categoryStateIn(ctx, sid, space, known)
	if !ok || s.infoTagWaiting.has(sid) {
		p["categories_unknown"] = true
		return
	}
	if cats == nil {
		cats = []string{}
	}
	p["categories"] = cats
}

// infoNoneTagged is the category kept for a conversation tagged with none: it says the conversation was tagged, and
// is no category (normalCategories leaves it out).
const infoNoneTagged = ""
