package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

func (s *Service) runProgress(r *channel.Run) assistantwire.RunProgress {
	v := s.channels().Progress(*r, func(session string, messages []string) bool {
		waiting, _, _ := s.keptMessages().RunMessageStatus(context.Background(), session, messages)
		return waiting
	})
	v.Target = channelpace.BotTargetOf(r)
	return v
}
