package healthtell

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const trainingChatKey = "health.training_chat"

type healthTrainingChat struct {
	Day       string `json:"day"`
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
}

// TrainingChat is day's training chat in the Health space: the conversation the saved pointer names for day on the
// assistant's computer, while it is still there and still the Health space's.
func (c *Component) TrainingChat(ctx context.Context, day string) (assistantwire.SessionRef, bool) {
	var v healthTrainingChat
	st := c.host.Store()
	if st == nil {
		return assistantwire.SessionRef{}, false
	}
	ok, err := st.Setting(ctx, trainingChatKey, &v)
	if err != nil {
		c.host.Logf("health tell: read training chat: %v", err)
		return assistantwire.SessionRef{}, false
	}
	if !ok || v.Day != day || v.MachineID != c.host.MachineID(ctx) || v.SessionID == "" {
		return assistantwire.SessionRef{}, false
	}
	if !c.host.TrainingChatOpen(ctx, v.MachineID, v.SessionID, false) {
		return assistantwire.SessionRef{}, false
	}
	return assistantwire.SessionRef{MachineID: v.MachineID, SessionID: v.SessionID}, true
}

// KeepTrainingChat points day's training chat at ref, unless the pointer already names a later day; without replace,
// only when day has no training chat that is still open.
func (c *Component) KeepTrainingChat(ctx context.Context, day string, ref assistantwire.SessionRef, replace bool) {
	c.trainingChatMu.Lock()
	defer c.trainingChatMu.Unlock()
	st := c.host.Store()
	if st == nil {
		return
	}
	var old healthTrainingChat
	_, err := st.Setting(ctx, trainingChatKey, &old)
	if err != nil {
		c.host.Logf("health tell: read training chat: %v", err)
		return
	}
	if day < old.Day {
		return
	}
	if !replace {
		if _, ok := c.TrainingChat(ctx, day); ok {
			return
		}
	}
	if err := putHealthChatSetting(ctx, st, trainingChatKey, healthTrainingChat{Day: day, MachineID: ref.MachineID, SessionID: ref.SessionID}); err != nil {
		c.host.Logf("health tell: keep training chat: %v", err)
	}
}
