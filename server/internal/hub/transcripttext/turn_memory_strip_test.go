package transcripttext

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProjectAndItemsStripMemoryInjectionsForSSEAndHTTP(t *testing.T) {
	legacy := proto.TurnMemoryInjections{{Summary: "Old SSE summary", Source: proto.MemoryInjectionSourceLocalKB}}
	input := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello from user", MemoryInjections: legacy},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "assistant reply"},
	}

	// 1. Project (called by Hub.withInjected on machine push, HTTP items, sessionItemFull, RunBacklog).
	for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En} {
		projected := Project(input, lang, func(string) string { return "" })
		if len(projected[0].MemoryInjections) != 0 || projected[0].Text != "hello from user" {
			t.Fatalf("Project(%s) leaked capsule or altered text: %+v", lang, projected[0])
		}
		if len(input[0].MemoryInjections) != 1 {
			t.Fatalf("Project(%s) mutated caller slice", lang)
		}
	}

	// 2. Items (called directly by Hub.itemsToSubscribers before SSE/WS frame marshaling).
	for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En} {
		localized := Items(lang, input)
		if len(localized[0].MemoryInjections) != 0 || localized[0].Text != "hello from user" {
			t.Fatalf("Items(%s) leaked capsule or altered text: %+v", lang, localized[0])
		}
		if len(input[0].MemoryInjections) != 1 {
			t.Fatalf("Items(%s) mutated caller slice", lang)
		}
	}
}
