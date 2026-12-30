package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/telegram-bot/internal/tgbot"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPublishedManifestMatchesRuntime(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != tgbot.ExtID || m.Version != program().Version || version != m.Version {
		t.Fatal("manifest/runtime identity mismatch")
	}
	if len(m.Contributes.Channel) != 1 || !m.Contributes.Channel[0].Capabilities.FilesOut || !tgbot.Channel().Capabilities.FilesOut {
		t.Fatal("files_out must be enabled in both manifest and runtime")
	}
	if !reflect.DeepEqual(m.Contributes.Connectors, []wire.ConnectorItem{tgbot.Item()}) ||
		!reflect.DeepEqual(m.Contributes.Channel, []wire.ChannelItem{tgbot.Channel()}) {
		t.Fatal("manifest/runtime contributions differ")
	}
	if !reflect.DeepEqual(m.Permissions.Network, tgbot.Network) {
		t.Fatal("manifest/runtime network permissions differ")
	}
	exttest.CheckConnectors(t, manifest, exttest.Serve(t, program()))
	exttest.CheckChannels(t, manifest, exttest.Serve(t, program()))
}
