package recordingext

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingprompts"
)

// earlierMeetings are the minutes of earlier meetings a question in recording id's meeting may draw on, by the host's
// meeting_earlier: it ranks them and holds only meetings marked not private. False when it could not say.
func (a *runtimeApp) earlierMeetings(ctx context.Context, id, question string) ([]meetingprompts.Earlier, bool) {
	if a.roomData == nil {
		return nil, false
	}
	args, err := json.Marshal(map[string]string{"query": question})
	if err != nil {
		return nil, false
	}
	res, err := a.roomData.RoomEarlier(ctx, id, args)
	if err != nil || res.Failed {
		return nil, false
	}
	var out struct {
		Earlier []meetingprompts.Earlier `json:"earlier_meetings"`
	}
	if err := json.Unmarshal([]byte(res.Text), &out); err != nil {
		return nil, false
	}
	return out.Earlier, true
}

// earlierSources are the sources the model named that earlier holds.
func earlierSources(earlier []meetingprompts.Earlier, named []json.RawMessage) []docwriter.AskSource {
	held := make([]livealgo.EarlierMeeting, len(earlier))
	for i, em := range earlier {
		held[i] = livealgo.EarlierMeeting{ID: livealgo.MeetingID(em.ID), Name: em.Title, When: em.When}
		for _, p := range em.Projects {
			held[i].Projects = append(held[i].Projects, livealgo.EarlierProject{
				Slug: livealgo.ProjectSlug(p.Slug), Name: p.Name, Status: livealgo.ProjectStatus(p.Status),
			})
		}
	}
	out := []docwriter.AskSource{}
	for _, s := range livealgo.AnswerSources(held, named) {
		out = append(out, docwriter.AskSource{Kind: string(s.Kind), ID: string(s.ID), Name: s.Name, When: s.When})
	}
	return out
}
