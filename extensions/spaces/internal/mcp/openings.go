package mcp

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type openingArgs struct {
	tripPage
	travel.ActivitySearch
	Preview string `json:"preview"`
}

func openingInput(save bool) map[string]any {
	fields := map[string]any{
		"trip_id":   tripID(),
		"from":      str("First local travel date in YYYY-MM-DD, within the trip."),
		"through":   str("Last local date inclusive, up to 14 dates. Defaults to from."),
		"zone":      str("IANA time zone for all proposed activities. Defaults to the trip zone."),
		"earliest":  str("Local daily window start, default 09:00. For a repeated time include the UTC offset as HH:MM+HH:MM or HH:MM-HH:MM."),
		"latest":    str("Latest local finish on the same date, default 18:00."),
		"preferred": str("Preferred local start. Propose the closest fitting start in each gap."),
		"minutes":   map[string]any{"type": "integer", "minimum": 1, "maximum": travel.MaxActivityMinutes, "description": "Elapsed activity minutes, excluding the trip's connection allowance."},
		"title":     str("Title for the proposed local plan. Omit to search without a save proposal."),
		"place":     str("Optional place for a titled activity."),
	}
	if save {
		fields["preview"] = str("The exact preview token for the single opening chosen by the traveler.")
		return object(fields, "trip_id", "from", "minutes", "title", "preview")
	}
	fields["offset"] = offset()
	fields["revision"] = str("Use the trip_openings revision to continue the same result.")
	return object(fields, "trip_id", "from", "minutes")
}

type openingsPage struct {
	travel.OpeningReport
	Next int `json:"next_offset,omitempty"`
}

func runOpenings(b *kernel.Base, _ time.Time, raw json.RawMessage) (any, error) {
	var a openingArgs
	if !readBoundedArgs(raw, openingInput(false), &a, 16<<10) {
		return nil, travel.ErrActivity
	}
	t, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	r, err := t.Openings(a.ActivitySearch)
	if err != nil {
		return nil, err
	}
	begin, end, next, err := a.bounds(r.Matches, r.Revision)
	if err != nil {
		return nil, err
	}
	r.Options = r.Options[begin:end]
	return openingsPage{OpeningReport: r, Next: next}, nil
}

func runAddActivity(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a openingArgs
	if !readBoundedArgs(raw, openingInput(true), &a, 16<<10) {
		return nil, travel.ErrActivity
	}
	t, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	return t.AddActivity(b, now, a.ActivitySearch, a.Preview)
}
