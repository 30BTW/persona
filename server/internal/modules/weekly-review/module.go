// Package weeklyreview is the weekly review (docs/assistant/weekly-review.md, #19125): a look back over the owner's last
// seven days, prepared on a weekly schedule or on request, kept as pages the clients present full screen. It works out
// every number itself from what the core's port gives it (modapi.WeeklyReviewPort) and keeps its reviews through that
// port; it reaches the core no other way.
//
//persona:layer application
package weeklyreview

import (
	_ "embed"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the weekly-review module.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("weekly-review: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

// Register adds the setting, the routes, the job that prepares the reviews and the meeting's clock.
func (Module) Register(h modapi.Host) error {
	if err := h.AddSetting(modapi.Setting{Key: settingKey, Value: settingValue, Check: settingCheck, Describe: settingDescribe(h.Prompts())}); err != nil {
		return err
	}
	svc := newService(h.WeeklyReview(), h.Logf)
	routes := []struct {
		pattern string
		handle  http.HandlerFunc
	}{
		{assistantwire.WeeklyReviewsRoute, svc.listRoute},
		{assistantwire.WeeklyReviewRoute, svc.getRoute},
		{assistantwire.WeeklyReviewStartRoute, svc.startRoute},
		{assistantwire.WeeklyReviewMeetingRoute, svc.meetingRoute},
		{assistantwire.WeeklyReviewSettingsRoute, svc.settingsRoute},
		{assistantwire.WeeklyReviewSettingsPutRoute, svc.putSettingsRoute},
	}
	for _, r := range routes {
		if err := h.AddHubRoute(r.pattern, r.handle); err != nil {
			return err
		}
	}
	if err := h.AddBackgroundJob(jobName, svc.run); err != nil {
		return err
	}
	return h.AddBackgroundJob(meetingJob, svc.meetingLoop)
}
