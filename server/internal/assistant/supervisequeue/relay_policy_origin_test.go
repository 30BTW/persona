package supervisequeue

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRelayMessageSourceMarksDaemonAlertOrigin(t *testing.T) {
	alert := RelayMessageSource(
		assistantwire.DaemonAlertTool, "daemon-a", "Disk Watcher", "warning", "", "",
		"supervise", "notice", "ask_answer", "extension_event", "external_quiet",
		nil, false, false, true, false,
	)
	if alert == nil || alert.Kind != proto.SourceExtension || alert.Origin != proto.MessageOriginAlert || alert.Title != "Disk Watcher" {
		t.Fatalf("daemon alert source = %+v, want Kind=%q Origin=%q Title=%q", alert, proto.SourceExtension, proto.MessageOriginAlert, "Disk Watcher")
	}

	extEvent := RelayMessageSource(
		"extension_event", "ext-a", "Calendar", "info", "", "",
		"supervise", "notice", "ask_answer", "extension_event", "external_quiet",
		nil, false, false, true, false,
	)
	if extEvent == nil || extEvent.Kind != proto.SourceExtension || extEvent.Origin != "" {
		t.Fatalf("extension event source = %+v, want Kind=%q Origin empty", extEvent, proto.SourceExtension)
	}
}
