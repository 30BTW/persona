package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// *Service is every component's platform.Base: each method forwards to the Service method of the same name, so a
// component reaches the store, the hub and the log without *Service. A component's Host adapter embeds *Service and
// adds only what the component takes from elsewhere. Nothing here holds logic: a change of behaviour goes in the
// method it forwards to.
var _ platform.Base = (*Service)(nil)

func (s *Service) Store() Store                                  { return s.store() }
func (s *Service) Lang(ctx context.Context) i18n.Lang            { return s.lang(ctx) }
func (s *Service) Location(ctx context.Context) *time.Location   { return s.location(ctx) }
func (s *Service) Hello(ctx context.Context) assistantwire.Hello { return s.hello(ctx) }
func (s *Service) Call(ctx context.Context, device, method string, params, out any) error {
	return s.call(ctx, device, method, params, out)
}
func (s *Service) AppCall(ctx context.Context, app, method string, params, out any) error {
	return s.appCall(ctx, app, method, params, out)
}
func (s *Service) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return s.session(ctx, machine, id)
}
func (s *Service) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return s.sessions(ctx, machine)
}
func (s *Service) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return s.device(ctx, id)
}
func (s *Service) Devices(ctx context.Context) []assistantwire.Device     { return s.devices(ctx) }
func (s *Service) Publish(ctx context.Context)                            { s.publish(ctx) }
func (s *Service) Event(ctx context.Context, ev map[string]any)           { s.event(ctx, ev) }
func (s *Service) Push(ctx context.Context, n assistantwire.Notification) { s.push(ctx, n) }
func (s *Service) RunCtx() context.Context                                { return s.runCtx() }
func (s *Service) Logf(format string, args ...any)                        { s.logf(format, args...) }
func (s *Service) WebBase(ctx context.Context) string                     { return s.webBase(ctx) }
