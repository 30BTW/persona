package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"golang.org/x/sync/errgroup"
)

const assistantGateInvalidateTimeout = 3 * time.Second

// invalidateAssistantLark broadcasts explicit command-gate invalidation to every currently connected node. A node from
// before this optional method keeps its existing minute-based pull; other failures are reported to the extension manager.
func (s *Service) invalidateAssistantLark(ctx context.Context) (buswire.None, error) {
	if s.devs == nil {
		return buswire.None{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, assistantGateInvalidateTimeout)
	defer cancel()
	var group errgroup.Group
	group.SetLimit(8)
	for _, id := range s.devs.ConnectedNodeIDs() {
		group.Go(func() error {
			err := s.nodeCall(ctx, id, assistantwire.MethodAssistantLarkInvalidate, struct{}{}, nil)
			if err == nil || isUnknownAssistantGateMethod(err) {
				return nil
			}
			return fmt.Errorf("invalidate assistant gate cache on %s: %w", id, err)
		})
	}
	return buswire.None{}, group.Wait()
}

func isUnknownAssistantGateMethod(err error) bool {
	if err == nil {
		return false
	}
	unknownText := func(text string) bool {
		text = strings.TrimSpace(text)
		return text == "unknown method" || text == "unknown method "+assistantwire.MethodAssistantLarkInvalidate
	}
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == bus.CodeUnknownMethod || unknownText(re.Message)) {
		return true
	}
	return unknownText(err.Error())
}

// commandGateHost is the command gate component's Host (assistant/commandgate): the policy lives in manager.json
// (readCommandGatePolicy, ownconfig.go), and a change reaches the nodes as invalidateAssistantLark above.
type commandGateHost struct{ s *Service }

var _ commandgate.Host = commandGateHost{}

func (h commandGateHost) ConfigFile() string { return h.s.repositoryConfig }
func (h commandGateHost) ReadPolicy(file string) (proto.CommandGatePolicy, error) {
	return readCommandGatePolicy(file)
}
func (h commandGateHost) InvalidateLark(ctx context.Context) error {
	_, err := h.s.invalidateAssistantLark(ctx)
	return err
}
func (h commandGateHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
